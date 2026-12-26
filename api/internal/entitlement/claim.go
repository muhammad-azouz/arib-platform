package entitlement

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/google/uuid"
)

var (
	// ErrBranchLimit means the tenant has no branch left that it paid for.
	ErrBranchLimit = errors.New("every branch in the plan is already registered")
	// ErrBranchTaken means the branch id is registered under another tenant.
	ErrBranchTaken = errors.New("this branch is registered under another tenant")
	// ErrCompanyConflict means the PC's local company is not the tenant's.
	ErrCompanyConflict = errors.New("the tenant is registered with another company")
	// ErrInvalidRegistration means the company or branch details are incomplete.
	ErrInvalidRegistration = errors.New("company and branch need a GUID and a name")
)

// Registration is the company and branch a PC created locally. They keep their
// local ids, because the PC's own data already refers to them.
type Registration struct {
	Company model.Company
	Branch  model.Branch
}

// normalize checks the details and brings the ids to the stored form.
func (r *Registration) normalize() error {
	for _, id := range []*string{&r.Company.ID, &r.Branch.ID} {
		u, err := uuid.Parse(*id)
		if err != nil {
			return ErrInvalidRegistration
		}
		*id = u.String()
	}
	r.Company.Name, r.Branch.Name = strings.TrimSpace(r.Company.Name), strings.TrimSpace(r.Branch.Name)
	if r.Company.Name == "" || r.Branch.Name == "" {
		return ErrInvalidRegistration
	}
	return nil
}

// register stores a PC's company and branch under the tenant, if the tenant
// still waits for them. Afterwards it changes nothing: later edits are made in
// the console.
func (d *Devices) register(ctx context.Context, t *model.Tenant, r Registration) error {
	if err := r.normalize(); err != nil {
		return err
	}
	// Check the branch before the company is stored: a refusal must not leave
	// half a registration.
	b, err := d.store.BranchByID(ctx, r.Branch.ID)
	if err == nil && b.TenantID != t.ID {
		return ErrCompanyConflict
	}
	if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
		return err
	}
	company, err := d.registerCompany(ctx, t.ID, r.Company)
	if err != nil {
		return err
	}
	if t.NamePlaceholder {
		if err := d.store.NameTenantAfterCompany(ctx, t.ID, company.Name, now()); err != nil {
			return err
		}
	}
	if t.Entitlement.PendingBranch == nil {
		return nil
	}
	r.Branch.TenantID, r.Branch.CompanyID = t.ID, company.ID
	r.Branch.CreatedAt, r.Branch.UpdatedAt = now(), now()
	_, err = d.slots.ClaimBranch(ctx, r.Branch)
	switch {
	case errors.Is(err, ErrBranchLimit):
		return nil // another PC registered its branch first; this one joins it
	case errors.Is(err, ErrBranchTaken):
		return ErrCompanyConflict
	}
	return err
}

// registerCompany returns the tenant's company, storing c if it has none.
func (d *Devices) registerCompany(ctx context.Context, tenantID string, c model.Company) (*model.Company, error) {
	existing, err := d.store.CompanyByTenant(ctx, tenantID)
	if errors.Is(err, mongostore.ErrNotFound) {
		c.TenantID, c.CreatedAt, c.UpdatedAt = tenantID, now(), now()
		if err := d.store.InsertCompany(ctx, &c); err == nil {
			return &c, nil
		} else if !mongostore.IsDuplicateKey(err) {
			return nil, err
		}
		// Another PC was first, or the id belongs to another tenant.
		existing, err = d.store.CompanyByTenant(ctx, tenantID)
		if errors.Is(err, mongostore.ErrNotFound) {
			return nil, ErrCompanyConflict
		}
	}
	if err != nil {
		return nil, err
	}
	if existing.ID != c.ID {
		return nil, ErrCompanyConflict
	}
	return existing, nil
}

// ClaimBranch registers b as the tenant's first branch and gives it the
// tenant's pending slots. The slot counts in b are ignored. Repeating it with
// the same id returns the branch unchanged.
//
// It takes three writes and there are no transactions, so the branch is first
// stored on the pending slots themselves. From then on they belong to it, and
// anyone who finds a claim that stopped halfway finishes it (finishClaim).
func (s *Slots) ClaimBranch(ctx context.Context, b model.Branch) (*model.Branch, error) {
	existing, err := s.store.BranchByID(ctx, b.ID)
	switch {
	case err == nil && existing.TenantID != b.TenantID:
		return nil, ErrBranchTaken
	case err == nil:
		return existing, nil
	case !errors.Is(err, mongostore.ErrNotFound):
		return nil, err
	}

	err = s.store.ReservePendingBranch(ctx, b.TenantID, &b, now())
	if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
		return nil, fmt.Errorf("reserve the pending branch: %w", err)
	}
	// Whoever holds the reservation, finish it. Then see whether it was ours.
	t, err := s.store.TenantByID(ctx, b.TenantID)
	if err != nil {
		return nil, err
	}
	if err := s.finishClaim(ctx, t); err != nil {
		return nil, err
	}
	got, err := s.store.BranchByID(ctx, b.ID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return nil, ErrBranchLimit
	}
	return got, err
}

// FinishClaim completes a claim that stopped halfway, if the tenant has one.
func (s *Slots) FinishClaim(ctx context.Context, tenantID string) error {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return err
	}
	return s.finishClaim(ctx, t)
}

// finishClaim completes a reserved claim, if the tenant has one: it creates the
// branch, removes the pending slots, and places the PCs that were waiting.
// Every step is harmless when repeated. t no longer has the pending slots
// afterwards.
func (s *Slots) finishClaim(ctx context.Context, t *model.Tenant) error {
	if t.Entitlement == nil || t.Entitlement.PendingBranch == nil || t.Entitlement.PendingBranch.Claim == nil {
		return nil
	}
	pending := t.Entitlement.PendingBranch
	b := *pending.Claim
	b.Seats, b.AribLinkSlots = pending.PCSlots, pending.AribLinkSlots
	b.Status, b.FromPending = model.BranchActive, true
	if err := s.store.InsertBranchIfMissing(ctx, &b); err != nil {
		return fmt.Errorf("create the claimed branch: %w", err)
	}
	if err := s.store.ClearPendingBranch(ctx, t.ID, b.ID, now()); err != nil {
		return fmt.Errorf("clear the pending branch: %w", err)
	}
	t.Entitlement.PendingBranch = nil

	devices, err := s.store.ActiveBranchDevicesByTenant(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, d := range devices {
		if d.BranchID == "" {
			if err := s.place(ctx, d, b.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// place moves a waiting PC onto the branch. A PC that also has a slot in that
// branch keeps that one and gives up the other.
func (s *Slots) place(ctx context.Context, d model.BranchDevice, branchID string) error {
	err := s.store.PlaceBranchDevice(ctx, d.ID, branchID)
	if mongostore.IsDuplicateKey(err) {
		_, err = s.store.FreeBranchDevice(ctx, d.ID, model.ReleasedByMove, now())
	}
	if err != nil {
		return fmt.Errorf("place PC %s: %w", d.ID, err)
	}
	return nil
}
