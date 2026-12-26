// Package tenant implements the multi-tenant registry: tenant registration,
// company/branch management, per-branch device seats and sync-token issuance.
package tenant

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/membership"
	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/internal/perm"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Service errors surfaced to clients.
var (
	ErrForbidden           = errors.New("resource does not belong to this account")
	ErrTenantSuspended     = errors.New("tenant is suspended")
	ErrBranchInactive      = errors.New("branch is deactivated")
	ErrSeatLimit           = errors.New("branch seat limit reached")
	ErrNotBound            = errors.New("no such device binding")
	ErrNotSubscribed       = errors.New("tenant has no sync subscription (no central DB provisioned)")
	ErrSubscriptionExpired = errors.New("tenant's sync subscription has lapsed past its grace period")
	ErrCompanyExists       = errors.New("tenant already has a company (one company per tenant)")
	ErrNoCompany           = errors.New("tenant has no company yet")
	ErrNotFound            = mongostore.ErrNotFound
	// ErrMembersCannotCreateTenant guards Register: self-serve tenant
	// creation is an owner-signup path, not something an account that was
	// ever invited as a member (see model.Account.HasBeenMember) gets to do.
	ErrMembersCannotCreateTenant = entitlement.ErrMembersCannotCreateTenant
	// ErrTenantExists: an account owns one tenant. Accounts that owned several
	// before that rule keep them.
	ErrTenantExists = errors.New("this account already has a tenant")
	ErrBranchLimit  = entitlement.ErrBranchLimit
	// ErrForbiddenScope means a scoped member targeted a branch outside
	// their allowlist on a control-plane route (rename/bind/release — spec
	// D5d, T121). Mirrors hq.ErrForbiddenScope's contract and error code so
	// the console renders the same "not this branch" message regardless of
	// which package served the request.
	ErrForbiddenScope = errors.New("forbidden_scope")
	// ErrForbiddenUnscoped means a scoped member attempted an operation with
	// no branch identity of its own — company edit, branch creation (spec
	// D5c, T123). Mirrors hq.ErrForbiddenUnscoped's contract and error code.
	ErrForbiddenUnscoped = errors.New("forbidden_unscoped")
	// ErrReleaseInApp means the slot of a PC in use is freed in the app on that
	// PC, or by the admin (tasks/spec-license-redesign.md).
	ErrReleaseInApp = errors.New("a PC in use is released from the app on that PC")
)

// GatewayError marks a failure that came back from a shard gateway rather than
// from the registry, so the HTTP layer can answer 502 with the gateway's own
// message instead of a generic 500. The operator reaching for a repair lever is
// already debugging a broken tenant — the gateway's text ("db_name is required",
// a SQL error, an expired ops token) is the whole diagnostic.
type GatewayError struct{ Err error }

func (e *GatewayError) Error() string { return e.Err.Error() }
func (e *GatewayError) Unwrap() error { return e.Err }

// Mailer sends the transactional email InviteMember needs (T124) — a local
// interface, mirroring auth.Mailer's SendOTP, rather than importing
// *mail.Sender directly, so tests can substitute a fake that reports a send
// failure without spinning up SMTP.
type Mailer interface {
	SendInvite(ctx context.Context, to, tenantName string) error
}

// Service coordinates the registry store and the sync-token signer.
type Service struct {
	store   *mongostore.Store
	syncKey *rsa.PrivateKey
	syncTTL time.Duration
	http    *http.Client
	mailer  Mailer
	log     *slog.Logger

	slots *entitlement.Slots
	trial time.Duration // how long new tenants try the app; 0 = old license system
}

// New builds a tenant Service. syncKey signs sync tokens (RS256 — the gateway
// holds only the public key, so a compromised gateway cannot mint tokens);
// syncTTL is their lifetime. The gateway URL for each tenant is resolved at
// token-issuance time from the shard registry stored in Mongo. httpClient is
// used for gateway admin calls (e.g. dropping a tenant's central DB on
// deletion); a nil value gets a default with a generous timeout. mailer sends
// invite emails (T124); a nil mailer is only safe for callers that never
// invite a member (e.g. the sync-token-signer reuse in rollout's integration
// test). log defaults to slog.Default() when nil — InviteMember uses it to
// record a best-effort invite-email failure without failing the request.
func New(store *mongostore.Store, syncKey *rsa.PrivateKey, syncTTL time.Duration, httpClient *http.Client, mailer Mailer, log *slog.Logger) *Service {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 2 * time.Minute}
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return &Service{store: store, syncKey: syncKey, syncTTL: syncTTL, http: httpClient, mailer: mailer, log: log,
		slots: entitlement.NewSlots(store)}
}

// UseTrials puts tenants registered from now on on the new license system,
// starting with a trial this long (ENTITLEMENTS_FOR_NEW_TENANTS). Call it
// before serving requests.
func (s *Service) UseTrials(length time.Duration) { s.trial = length }

// Bundle is everything the app needs at activation/login: the tenant plus its
// cloud-authoritative company (exactly one per tenant, D15), branches, and
// the caller's own role/permissions/branch allowlist (Me — spec-console-rbac
// T108), so the console can render nav, routes, tiles, and buttons without a
// second request.
type Bundle struct {
	Tenant   model.Tenant
	Company  *model.Company // nil until the company is registered
	Branches []model.Branch
	Me       MeView `json:"me"`
}

// SyncClaims is the JWT a bound device presents to the DMS gateway.
type SyncClaims struct {
	TenantID string `json:"tenant_id"`
	BranchID string `json:"branch_id"`
	DeviceID string `json:"device_id"`
	DBName   string `json:"db_name"`
	ShardID  string `json:"shard_id,omitempty"` // defense-in-depth: gateway validates this matches its SHARD_ID
	jwt.RegisteredClaims
}

// --- tenants ---

// Register creates a tenant owned by an account.
func (s *Service) Register(ctx context.Context, accountID, name string) (*model.Tenant, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("tenant name required")
	}
	return s.register(ctx, accountID, name, false)
}

// PlaceholderName is what a tenant is called until its company is registered.
const PlaceholderName = "منشأة جديدة"

// StartTrial gives an account that owns nothing a tenant on trial. The first
// PC may be activated before the merchant has named anything, so the name is a
// placeholder. Safe to repeat: it returns the tenant the account already owns.
func (s *Service) StartTrial(ctx context.Context, accountID string) (*model.Tenant, error) {
	t, err := s.register(ctx, accountID, PlaceholderName, true)
	if !errors.Is(err, ErrTenantExists) {
		return t, err
	}
	owned, err := s.store.TenantsByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if len(owned) == 0 {
		return nil, ErrNotFound
	}
	// The call that created it may have stopped before adding the owner.
	return &owned[0], s.addOwner(ctx, &owned[0])
}

func (s *Service) register(ctx context.Context, accountID, name string, placeholder bool) (*model.Tenant, error) {
	acc, err := s.store.AccountByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if acc.HasBeenMember {
		return nil, ErrMembersCannotCreateTenant
	}
	now := time.Now().UTC()
	t := &model.Tenant{
		ID:        idgen.New("tnt"),
		AccountID: accountID,
		Name:      strings.TrimSpace(name),
		Status:    model.TenantActive,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if s.trial > 0 {
		if err := s.prepareTrial(ctx, t, placeholder); err != nil {
			return nil, err
		}
	}
	if err := s.store.InsertTenant(ctx, t); err != nil {
		if t.OnePerAccount && mongostore.IsDuplicateKey(err) {
			return nil, ErrTenantExists // registered twice at the same moment
		}
		return nil, err
	}
	if err := s.addOwner(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

// prepareTrial puts a tenant that is about to be created on the new license
// system. An account with a license from the old one is a customer waiting for
// migration: a trial would hide what it paid for, so its tenant stays old.
func (s *Service) prepareTrial(ctx context.Context, t *model.Tenant, placeholder bool) error {
	owned, err := s.store.TenantsByAccount(ctx, t.AccountID)
	if err != nil {
		return err
	}
	if len(owned) > 0 {
		return ErrTenantExists
	}
	licenses, err := s.store.LicensesByAccount(ctx, t.AccountID)
	if err != nil {
		return err
	}
	t.OnePerAccount = true
	t.NamePlaceholder = placeholder
	if len(licenses) == 0 {
		t.Entitlement = entitlement.NewTrial(t.CreatedAt.Add(s.trial))
	}
	return nil
}

func (s *Service) addOwner(ctx context.Context, t *model.Tenant) error {
	_, err := s.store.InsertMemberIfAbsent(ctx, &model.TenantMember{
		ID:        idgen.New("mem"),
		TenantID:  t.ID,
		AccountID: t.AccountID,
		Role:      model.RoleOwner,
		CreatedAt: t.CreatedAt,
	})
	return err
}

// BackfillOwnerMembers ensures every existing tenant's original AccountID has
// an owner TenantMember row (T13) — needed only for tenants registered
// before this model existed; Register now creates the row itself. Idempotent
// and safe to call on every startup: InsertMemberIfAbsent no-ops once a
// tenant's owner row exists. Returns how many rows it actually inserted.
func (s *Service) BackfillOwnerMembers(ctx context.Context) (int, error) {
	tenants, err := s.store.AllTenants(ctx)
	if err != nil {
		return 0, err
	}
	inserted := 0
	for _, t := range tenants {
		ok, err := s.store.InsertMemberIfAbsent(ctx, &model.TenantMember{
			ID:        idgen.New("mem"),
			TenantID:  t.ID,
			AccountID: t.AccountID,
			Role:      model.RoleOwner,
			CreatedAt: t.CreatedAt,
		})
		if err != nil {
			return inserted, err
		}
		if ok {
			inserted++
		}
	}
	return inserted, nil
}

// BackfillHasBeenMember marks HasBeenMember=true for every account that
// currently holds a member-role TenantMember row, closing the gap for
// members invited before that flag existed. It cannot help anyone already
// revoked before this shipped — TenantMember rows are hard-deleted on
// revoke, so there's no history left to recover for those — but every
// revocation from here on is covered, since InviteMember now sets the flag
// at invite time, before any future revoke. Idempotent, safe on every boot.
func (s *Service) BackfillHasBeenMember(ctx context.Context) (int, error) {
	ids, err := s.store.MemberAccountIDs(ctx)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := s.store.MarkHasBeenMember(ctx, id); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// Tenants lists every tenant the account can reach — owned or as an
// invited member (T14 fix: this used to be owner-only, which meant an
// active non-owner member saw an empty list here too, indistinguishable
// from a revoked one — see model.Account.HasBeenMember for how the
// create-tenant gate now tells the two apart).
func (s *Service) Tenants(ctx context.Context, accountID string) ([]model.Tenant, error) {
	return s.store.TenantsForAccount(ctx, accountID)
}

// GetBundle returns the tenant with its companies and branches, enforcing
// ownership, plus the caller's own Scope as `me` (T108). Resolves the
// membership row itself — via RequireScope, not owned()/memberRole() — so
// the full Scope (permissions, branch allowlist) that `me` needs is the same
// single read as a bare ownership check, never a second one on top of it.
func (s *Service) GetBundle(ctx context.Context, accountID, tenantID string) (*Bundle, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	scope, err := membership.RequireScope(ctx, s.store, t, accountID)
	if err != nil {
		if errors.Is(err, membership.ErrForbidden) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	company, err := s.store.CompanyByTenant(ctx, tenantID)
	if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
		return nil, err
	}
	branches, err := s.store.BranchesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if branches == nil {
		// Old desktops can meet a tenant before its first branch exists, and they
		// fail on null.
		branches = []model.Branch{}
	}
	// Enrich each branch with its live seat usage (active device count) so the
	// console can show used-of-limit without a separate devices endpoint.
	for i := range branches {
		n, err := s.store.CountActiveBranchDevices(ctx, branches[i].ID)
		if err != nil {
			return nil, err
		}
		branches[i].ActiveDevices = int(n)
	}
	return &Bundle{Tenant: *t, Company: company, Branches: branches, Me: meView(t, scope)}, nil
}

// --- company ---

// CompanyInput carries the client-editable company fields. ID is optional:
// empty mints a new GUID; a value adopts an existing local GUID (subscribe
// flow of a standalone install).
type CompanyInput struct {
	ID        string
	Name      string
	Phone     string
	Address   string
	TaxNumber string
}

// SetCompany creates or updates the tenant's single company (D15: one company
// per tenant). Updates always target the existing company; supplying a
// different GUID once one exists is rejected.
func (s *Service) SetCompany(ctx context.Context, accountID, tenantID string, in CompanyInput) (*model.Company, error) {
	t, err := s.ownedUnscoped(ctx, accountID, tenantID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Name) == "" {
		return nil, errors.New("company name required")
	}

	now := time.Now().UTC()
	c := &model.Company{
		TenantID: tenantID,
		Name:     strings.TrimSpace(in.Name), Phone: in.Phone, Address: in.Address, TaxNumber: in.TaxNumber,
		CreatedAt: now, UpdatedAt: now,
	}

	existing, err := s.store.CompanyByTenant(ctx, tenantID)
	switch {
	case err == nil:
		// Update in place; a different explicit GUID would be a second company.
		if in.ID != "" {
			id, gerr := normalizeGUID(in.ID)
			if gerr != nil {
				return nil, gerr
			}
			if id != existing.ID {
				return nil, ErrCompanyExists
			}
		}
		c.ID, c.CreatedAt = existing.ID, existing.CreatedAt
	case errors.Is(err, mongostore.ErrNotFound):
		// First registration: mint a GUID or adopt the supplied local one.
		if c.ID, err = normalizeGUID(in.ID); err != nil {
			return nil, err
		}
		if other, oerr := s.store.CompanyByID(ctx, c.ID); oerr == nil && other.TenantID != tenantID {
			return nil, ErrForbidden
		}
	default:
		return nil, err
	}

	if err := s.store.UpsertCompany(ctx, c); err != nil {
		if mongostore.IsDuplicateKey(err) {
			return nil, ErrCompanyExists
		}
		return nil, err
	}
	if t.NamePlaceholder {
		if err := s.store.NameTenantAfterCompany(ctx, tenantID, c.Name, now); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// --- branches ---

// BranchInput carries the fields for creating a branch. ID is optional (same
// mint-or-adopt rule as CompanyInput). CompanyID is optional — the tenant has
// exactly one company (D15); when supplied it must match. Seats defaults to 1.
type BranchInput struct {
	ID        string
	CompanyID string
	Name      string
	Phone1    string // required on the POS branch (printed on receipts); validated client-side
	Phone2    string
	Phone3    string
	Address   string // required on the POS branch (printed on receipts)
	Seats     int
}

// AddBranch creates a branch under the tenant's company (a licensing event).
// A tenant with an entitlement pays for branches, so here it can only register
// the first one, which its entitlement already includes. in.Seats is ignored
// for it.
func (s *Service) AddBranch(ctx context.Context, accountID, tenantID string, in BranchInput) (*model.Branch, error) {
	t, err := s.ownedUnscoped(ctx, accountID, tenantID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Name) == "" {
		return nil, errors.New("branch name required")
	}
	company, err := s.store.CompanyByTenant(ctx, tenantID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return nil, ErrNoCompany
	}
	if err != nil {
		return nil, err
	}
	if in.CompanyID != "" && in.CompanyID != company.ID {
		return nil, ErrForbidden
	}
	id, err := normalizeGUID(in.ID)
	if err != nil {
		return nil, err
	}
	existing, err := s.store.BranchByID(ctx, id)
	if err == nil && existing.TenantID != tenantID {
		return nil, ErrForbidden
	}
	if t.Entitlement != nil {
		if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
			return nil, err
		}
		return s.addPaidBranch(ctx, tenantID, company.ID, id, existing, in)
	}
	seats := in.Seats
	if seats <= 0 {
		seats = 1
	}
	now := time.Now().UTC()
	b := &model.Branch{
		ID: id, TenantID: tenantID, CompanyID: company.ID,
		Name:    strings.TrimSpace(in.Name),
		Phone1:  strings.TrimSpace(in.Phone1),
		Phone2:  strings.TrimSpace(in.Phone2),
		Phone3:  strings.TrimSpace(in.Phone3),
		Address: strings.TrimSpace(in.Address),
		Seats:   seats, Status: model.BranchActive,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertBranch(ctx, b); err != nil {
		return nil, err
	}
	return b, nil
}

// addPaidBranch registers the branch the tenant's entitlement includes. For a
// branch that exists it updates the name and contact details and nothing else:
// replacing it would undo paid slots.
func (s *Service) addPaidBranch(ctx context.Context, tenantID, companyID, id string, existing *model.Branch, in BranchInput) (*model.Branch, error) {
	now := time.Now().UTC()
	name := strings.TrimSpace(in.Name)
	contact := mongostore.BranchContact{
		Phone1:  strings.TrimSpace(in.Phone1),
		Phone2:  strings.TrimSpace(in.Phone2),
		Phone3:  strings.TrimSpace(in.Phone3),
		Address: strings.TrimSpace(in.Address),
	}
	if existing == nil {
		return s.slots.ClaimBranch(ctx, model.Branch{
			ID: id, TenantID: tenantID, CompanyID: companyID, Name: name,
			Phone1: contact.Phone1, Phone2: contact.Phone2, Phone3: contact.Phone3, Address: contact.Address,
			CreatedAt: now, UpdatedAt: now,
		})
	}
	if err := s.store.SetBranchName(ctx, id, name, now); err != nil {
		return nil, err
	}
	if err := s.store.SetBranchContact(ctx, id, contact, now); err != nil {
		return nil, err
	}
	return s.store.BranchByID(ctx, id)
}

// SetBranchContact updates a branch's contact fields (address/phones). Empty
// strings are treated as "leave unchanged" so a PATCH can touch just one field.
func (s *Service) SetBranchContact(ctx context.Context, accountID, tenantID, branchID string, in BranchInput) error {
	if _, err := s.ownedBranch(ctx, accountID, tenantID, branchID); err != nil {
		return err
	}
	return s.store.SetBranchContact(ctx, branchID, mongostore.BranchContact{
		Phone1:  strings.TrimSpace(in.Phone1),
		Phone2:  strings.TrimSpace(in.Phone2),
		Phone3:  strings.TrimSpace(in.Phone3),
		Address: strings.TrimSpace(in.Address),
	}, time.Now().UTC())
}

// RenameBranch changes a branch's display name.
func (s *Service) RenameBranch(ctx context.Context, accountID, tenantID, branchID, name string) error {
	if _, err := s.ownedBranch(ctx, accountID, tenantID, branchID); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("branch name required")
	}
	return s.store.SetBranchName(ctx, branchID, name, time.Now().UTC())
}

// SetBranchStatus activates/deactivates a branch (a licensing event).
func (s *Service) SetBranchStatus(ctx context.Context, accountID, tenantID, branchID string, status model.BranchStatus) error {
	if _, err := s.ownedBranch(ctx, accountID, tenantID, branchID); err != nil {
		return err
	}
	return s.store.SetBranchStatus(ctx, branchID, status, time.Now().UTC())
}

// SetBranchSeats changes a branch's seat limit (admin/billing operation; the
// HTTP layer restricts who may call it).
func (s *Service) SetBranchSeats(ctx context.Context, branchID string, seats int) error {
	if seats < 1 {
		return errors.New("seats must be >= 1")
	}
	b, err := s.store.BranchByID(ctx, branchID)
	if err != nil {
		return err
	}
	t, err := s.store.TenantByID(ctx, b.TenantID)
	if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
		return err
	}
	if err == nil && t.Entitlement != nil {
		return entitlement.ErrManaged // its slots change with a reason: entitlement.Admin
	}
	return s.store.SetBranchSeats(ctx, branchID, seats, time.Now().UTC())
}

// --- device seats ---

// BindDevice attaches a machine to a branch seat, enforcing the seat limit.
// Rebinding the same machine is idempotent and returns the existing binding.
func (s *Service) BindDevice(ctx context.Context, accountID, tenantID, branchID, machineID, machineName, osName string) (*model.BranchDevice, error) {
	if machineID == "" {
		return nil, errors.New("machine id required")
	}
	t, err := s.activeTenant(ctx, accountID, tenantID)
	if err != nil {
		return nil, err
	}
	b, err := s.ownedBranch(ctx, accountID, tenantID, branchID)
	if err != nil {
		return nil, err
	}
	if b.Status != model.BranchActive {
		return nil, ErrBranchInactive
	}

	if t.Entitlement != nil {
		return s.bindPaid(ctx, t, accountID, branchID, entitlement.PC{MachineID: machineID, MachineName: machineName, OS: osName})
	}

	// Idempotent activation.
	if d, err := s.store.ActiveBranchDeviceForMachine(ctx, branchID, machineID); err == nil {
		return d, nil
	}

	n, err := s.store.CountActiveBranchDevices(ctx, branchID)
	if err != nil {
		return nil, err
	}
	if int(n) >= b.Seats {
		return nil, ErrSeatLimit
	}

	now := time.Now().UTC()
	d := &model.BranchDevice{
		ID: idgen.New("bdv"), TenantID: tenantID, BranchID: branchID,
		MachineID: machineID, MachineName: machineName, OS: osName,
		Status: model.DeviceActive, BoundAt: now, LastSeenAt: now,
	}
	if err := s.store.InsertBranchDevice(ctx, d); err != nil {
		if mongostore.IsDuplicateKey(err) {
			// Same machine bound concurrently; return that binding.
			return s.store.ActiveBranchDeviceForMachine(ctx, branchID, machineID)
		}
		return nil, err
	}

	// The count-then-insert pair is racy under concurrent binds of different
	// machines; recount and roll back the overshoot.
	n, err = s.store.CountActiveBranchDevices(ctx, branchID)
	if err == nil && int(n) > b.Seats {
		_ = s.store.ReleaseBranchDevice(ctx, d.ID, time.Now().UTC())
		return nil, ErrSeatLimit
	}
	return d, nil
}

// bindPaid puts a PC in a branch of a tenant that has an entitlement. An old
// desktop calls this to link its branch for cloud after it was activated, so
// the PC usually has its slot already and keeps it. Only a PC that has none
// needs the permission to activate one.
func (s *Service) bindPaid(ctx context.Context, t *model.Tenant, accountID, branchID string, pc entitlement.PC) (*model.BranchDevice, error) {
	scope, err := membership.RequireScope(ctx, s.store, t, accountID)
	if err != nil {
		return nil, err
	}
	held, err := s.slots.Held(ctx, t.ID, pc.MachineID)
	if err != nil {
		return nil, err
	}
	if held == nil && !scope.Has(perm.DevicesActivate) {
		return nil, entitlement.ErrNotPermitted
	}
	if held != nil && held.BranchID != "" && !scope.AllowsBranch(held.BranchID) {
		return nil, ErrForbiddenScope // it would take the PC away from that branch
	}
	d, err := s.slots.Take(ctx, t.ID, branchID, pc)
	switch {
	case errors.Is(err, entitlement.ErrSlotLimit):
		return nil, ErrSeatLimit
	case errors.Is(err, entitlement.ErrBranchInactive):
		return nil, ErrBranchInactive
	}
	return d, err
}

// ReleaseDevice frees a branch seat. The URL carries only a device id, not a
// branch, so a scoped caller's allowlist is checked against the device's own
// BranchID (spec D5d, T121) — never a client-supplied one, which would let a
// scoped member release a device at a branch they cannot otherwise touch by
// simply omitting a branch from the request.
//
// On an entitlement a PC in use is refused (ErrReleaseInApp). Deployed desktops
// call this too, after moving to another branch, but by then the bind there has
// released the old binding, and that still answers nil.
func (s *Service) ReleaseDevice(ctx context.Context, accountID, tenantID, deviceID string) error {
	d, err := s.store.BranchDeviceByID(ctx, deviceID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return ErrNotBound
	}
	if err != nil {
		return err
	}
	if d.TenantID != tenantID {
		return ErrForbidden
	}
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return err
	}
	scope, err := membership.RequireScope(ctx, s.store, t, accountID)
	if err != nil {
		if errors.Is(err, membership.ErrForbidden) {
			return ErrForbidden
		}
		return err
	}
	if !scope.AllowsBranch(d.BranchID) {
		return ErrForbiddenScope
	}
	if d.Status != model.DeviceActive {
		return nil // already released; idempotent
	}
	if t.Entitlement != nil {
		return ErrReleaseInApp
	}
	return s.store.ReleaseBranchDevice(ctx, d.ID, time.Now().UTC())
}

// --- sync tokens ---

// IssuedSyncToken is the result of IssueSyncToken: the signed JWT, its
// claims, the gateway the device must sync against, and the tenant's
// subscription summary as of issuance (additive info for the desktop client).
type IssuedSyncToken struct {
	Token        string
	Claims       *SyncClaims
	GatewayURL   string
	Subscription billing.Summary
}

// IssueSyncToken mints the JWT a bound device presents to the DMS gateway
// (RS256; the gateway verifies with the public key only). Requires an active
// tenant with a provisioned central DB and paid coverage (active, expiring, or
// within the post-expiry grace week — see billing.Summarize), an
// active branch, and an active device binding owned by the caller.
//
// Deliberately NOT branch-scoped (spec-console-rbac OQ4, T121): the caller
// is the desktop app on an account session, not the console, and OQ4's
// proposed interim rule (any member, but the device's branch must be in
// their allowlist) has not been confirmed against the desktop activation
// flow — gating it on a guess risks breaking activation for every member
// account. Revisit once OQ4 has an answer.
func (s *Service) IssueSyncToken(ctx context.Context, accountID, tenantID, deviceID string) (*IssuedSyncToken, error) {
	t, err := s.activeTenant(ctx, accountID, tenantID)
	if err != nil {
		return nil, err
	}
	if t.DBName == "" {
		return nil, ErrNotSubscribed
	}
	bills, err := s.store.BillsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	summary := billing.Summarize(t, bills, time.Now().UTC())
	if !billing.SyncAllowed(summary) {
		return nil, ErrSubscriptionExpired
	}
	d, err := s.store.BranchDeviceByID(ctx, deviceID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return nil, ErrNotBound
	}
	if err != nil {
		return nil, err
	}
	if d.TenantID != tenantID {
		return nil, ErrForbidden
	}
	if d.Status != model.DeviceActive {
		return nil, ErrNotBound
	}
	b, err := s.store.BranchByID(ctx, d.BranchID)
	if err != nil {
		return nil, err
	}
	if b.Status != model.BranchActive {
		return nil, ErrBranchInactive
	}

	// Resolve the tenant's shard. For legacy tenants provisioned before sharding,
	// assign one now (same least-loaded path as ProvisionSync).
	shard, err := s.resolveShard(ctx, t)
	if err != nil {
		return nil, fmt.Errorf("resolve shard: %w", err)
	}

	now := time.Now().UTC()
	claims := &SyncClaims{
		TenantID: tenantID,
		BranchID: d.BranchID,
		DeviceID: d.ID,
		DBName:   t.DBName,
		ShardID:  shard.ID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   d.ID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(s.syncTTL)),
		},
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(s.syncKey)
	if err != nil {
		return nil, err
	}
	_ = s.store.TouchBranchDeviceSeen(ctx, d.ID, now)
	return &IssuedSyncToken{Token: tok, Claims: claims, GatewayURL: shard.GatewayURL, Subscription: summary}, nil
}

// Subscription returns a tenant's bills (newest period first) and its
// derived subscription Summary. Uses owned, not activeTenant — a suspended
// tenant must still be able to read its own billing state in the console.
func (s *Service) Subscription(ctx context.Context, accountID, tenantID string) ([]model.Bill, billing.Summary, error) {
	t, err := s.owned(ctx, accountID, tenantID)
	if err != nil {
		return nil, billing.Summary{}, err
	}
	bills, err := s.store.BillsByTenant(ctx, tenantID)
	if err != nil {
		return nil, billing.Summary{}, err
	}
	return bills, billing.Summarize(t, bills, time.Now().UTC()), nil
}

// OpsClaims is the JWT the fleet-rollout orchestrator presents to the gateway's
// /admin endpoints (roadmap E3). It carries no tenant/branch binding
// — only an "ops" scope — and is signed/verified with the same RS256 key as
// sync tokens, so only the license server can mint one.
type OpsClaims struct {
	Scope string `json:"scope"`
	jwt.RegisteredClaims
}

// IssueOpsToken mints a short-lived ops token authorising the gateway's
// migrate/schema endpoints during a fleet schema rollout.
func (s *Service) IssueOpsToken() (string, error) {
	now := time.Now().UTC()
	claims := &OpsClaims{
		Scope: "ops",
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(s.syncKey)
}

// HQClaims is the JWT this server presents to the gateway's /hq read
// endpoints when serving console requests. Signed with the same RS256 key as
// sync tokens, but with different required claims (scope "hq" + db_name), so
// it is never accepted where a sync or ops token is expected — and vice versa.
// Minted per outbound call, server-side only: it must never reach the browser.
type HQClaims struct {
	Scope  string `json:"scope"`
	DBName string `json:"db_name"`
	jwt.RegisteredClaims
}

// IssueHQToken mints a short-lived HQ token scoped to one tenant central DB.
func (s *Service) IssueHQToken(dbName string) (string, error) {
	if dbName == "" {
		return "", errors.New("db name required")
	}
	now := time.Now().UTC()
	claims := &HQClaims{
		Scope:  "hq",
		DBName: dbName,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(s.syncKey)
}

// VerifySyncToken parses and verifies a sync token this server minted
// (IssueSyncToken, RS256). The gateway forwards the client's own sync token to
// the internal registry endpoint as proof it is serving that tenant; we trust
// our own signature and return the claims. (E5/D18)
func (s *Service) VerifySyncToken(tokenStr string) (*SyncClaims, error) {
	claims := &SyncClaims{}
	if _, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return &s.syncKey.PublicKey, nil
	}); err != nil {
		return nil, err
	}
	if claims.TenantID == "" {
		return nil, errors.New("sync token missing tenant")
	}
	return claims, nil
}

// RecordSyncCompleted stamps a branch's last completed sync round, called by
// the gateway's fire-and-forget callback after each successful /sync round.
// Authorised by a valid sync token (the caller passes its verified claims'
// tenant/branch), so the branch must belong to that tenant. Returns the
// recorded time. (The SSE bus for live console updates hooks in here later.)
func (s *Service) RecordSyncCompleted(ctx context.Context, tenantID, branchID string) (time.Time, error) {
	b, err := s.store.BranchByID(ctx, branchID)
	if err != nil {
		return time.Time{}, err
	}
	if b.TenantID != tenantID {
		return time.Time{}, ErrForbidden
	}
	now := time.Now().UTC()
	if err := s.store.SetBranchLastSync(ctx, branchID, now); err != nil {
		return time.Time{}, err
	}
	return now, nil
}

// TenantRegistry returns a tenant's company (may be nil) and branches so the
// gateway can materialise them as FK anchors in the central DB (E5/D18).
// Authorised by a valid sync token, not account ownership.
func (s *Service) TenantRegistry(ctx context.Context, tenantID string) (*model.Company, []model.Branch, error) {
	company, err := s.store.CompanyByTenant(ctx, tenantID)
	if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
		return nil, nil, err
	}
	branches, err := s.store.BranchesByTenant(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	return company, branches, nil
}

// SyncPublicKeyPEM returns the PKIX PEM of the sync-token verification key —
// what the gateway needs to validate tokens offline.
func (s *Service) SyncPublicKeyPEM() (string, error) {
	der, err := x509.MarshalPKIXPublicKey(&s.syncKey.PublicKey)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), nil
}

// ParseSyncToken validates a sync token (used in tests; gateways verify with
// the public key on their side).
func (s *Service) ParseSyncToken(token string) (*SyncClaims, error) {
	var claims SyncClaims
	_, err := jwt.ParseWithClaims(token, &claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return &s.syncKey.PublicKey, nil
	})
	if err != nil {
		return nil, err
	}
	return &claims, nil
}

// --- sync provisioning (admin/billing; HTTP layer restricts callers) ---

// ProvisionSync subscribes a tenant to sync by assigning its central DB and a
// shard. The DB name is derived deterministically from the tenant id; calling it
// again is idempotent (same derived name, same shard if already assigned). The
// gateway lazily creates and migrates the DB on the tenant's first sync.
func (s *Service) ProvisionSync(ctx context.Context, tenantID string) (*model.Tenant, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()

	// Assign shard before setting db_name so the tenant never appears in
	// TenantsWithSync (which filters on db_name != "") without a shard. A
	// rollout running between the two writes would otherwise see the tenant
	// with an empty ShardID and silently skip it.
	if t.ShardID == "" {
		shard, err := s.store.LeastLoadedShard(ctx)
		if err != nil {
			return nil, fmt.Errorf("assign shard: %w", err)
		}
		// Two calls at once (a double click) must not end on different shards.
		if _, err := s.store.AssignShardIfEmpty(ctx, tenantID, shard.ID, now); err != nil {
			return nil, err
		}
		if t, err = s.store.TenantByID(ctx, tenantID); err != nil {
			return nil, err
		}
	}

	dbName := "arib_" + strings.ToLower(strings.TrimPrefix(tenantID, "tnt_"))
	if err := s.store.SetTenantDBName(ctx, tenantID, dbName, now); err != nil {
		return nil, err
	}
	t.DBName = dbName
	return t, nil
}

// DeletionResult summarizes what DeleteTenant tore down, for the admin response.
type DeletionResult struct {
	TenantID        string `json:"tenant_id"`
	BranchesDeleted int64  `json:"branches_deleted"`
	DevicesDeleted  int64  `json:"devices_deleted"`
	CompanyDeleted  bool   `json:"company_deleted"`
	DBDropped       bool   `json:"db_dropped"`
}

// DeleteTenant permanently removes a tenant and everything under it: its
// central DB on the gateway (if sync-provisioned), branch-device seat
// bindings, branches, company and the tenant record itself. Admin/billing
// operation; the HTTP layer restricts who may call it.
//
// The central DB is dropped first — if the gateway call fails, nothing else
// is deleted, so a retry after the gateway recovers is safe. A tenant whose
// shard has since been decommissioned has its DB drop skipped (unreachable
// via the registry); the operator must clean it up out of band.
func (s *Service) DeleteTenant(ctx context.Context, actor, tenantID string) (*DeletionResult, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	res := &DeletionResult{TenantID: tenantID}

	if t.DBName != "" && t.ShardID != "" {
		shard, err := s.store.ShardByID(ctx, t.ShardID)
		if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			if err := s.dropCentralDB(ctx, shard.GatewayURL, t.DBName); err != nil {
				return nil, fmt.Errorf("drop central db: %w", err)
			}
			res.DBDropped = true
		}
	}

	devCount, err := s.store.DeleteBranchDevicesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	res.DevicesDeleted = devCount

	branchCount, err := s.store.DeleteBranchesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	res.BranchesDeleted = branchCount

	companyDeleted, err := s.store.DeleteCompanyByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	res.CompanyDeleted = companyDeleted

	if err := s.store.DeleteTenant(ctx, tenantID); err != nil {
		return nil, err
	}

	_ = s.store.InsertAudit(ctx, &model.AuditLog{
		ID:     idgen.New("aud"),
		Actor:  actor,
		Action: "delete_tenant",
		Target: tenantID,
		Meta: map[string]any{
			// The tenant is gone, so the record says whose it was.
			"account_id":       t.AccountID,
			"name":             t.Name,
			"db_name":          t.DBName,
			"shard_id":         t.ShardID,
			"db_dropped":       res.DBDropped,
			"branches_deleted": res.BranchesDeleted,
			"devices_deleted":  res.DevicesDeleted,
			"company_deleted":  res.CompanyDeleted,
		},
		CreatedAt: time.Now().UTC(),
	})
	return res, nil
}

// DBDropResult summarizes what DropCentralDB tore down, for the admin response.
type DBDropResult struct {
	TenantID string `json:"tenant_id"`
	DBName   string `json:"db_name"`
	Dropped  bool   `json:"dropped"`
}

// DropCentralDB deletes a tenant's central sync DB while leaving the tenant,
// its company, branches and device seats untouched — the repair counterpart of
// DeleteTenant. Used when a tenant's central DB is beyond fixing in place (a
// scope that no longer matches the schema, a half-applied migration) and the
// cheapest route is to let the gateway rebuild it from scratch.
//
// The tenant KEEPS its DBName: the gateway recreates the DB lazily on the next
// /sync (or on the next /admin/migrate), provisioning the current SyncScope
// from scratch, so existing sync tokens stay valid and nothing needs
// re-provisioning in the registry. The schema-version registry is reset to 0 so
// the next fleet rollout treats the tenant as behind and migrates it explicitly
// rather than skipping it on a stale "already at target" record.
//
// Central data is NOT restored automatically. A branch's local scope still
// holds its own watermark, so its next ordinary sync uploads nothing to the
// fresh DB; each branch must be told to re-send (Force full resync + Mark
// untracked rows on the branch's sync settings). The caller's UI is expected to
// say so before confirming.
func (s *Service) DropCentralDB(ctx context.Context, actor, tenantID string) (*DBDropResult, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if t.DBName == "" || t.ShardID == "" {
		return nil, fmt.Errorf("%w: %w", billing.ErrDropNotStarted, ErrNotSubscribed)
	}
	shard, err := s.store.ShardByID(ctx, t.ShardID)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve shard: %w", billing.ErrDropNotStarted, err)
	}
	if err := s.dropCentralDB(ctx, shard.GatewayURL, t.DBName); err != nil {
		err = &GatewayError{fmt.Errorf("drop central db: %w", err)}
		if op := new(net.OpError); errors.As(err, &op) && op.Op == "dial" {
			err = fmt.Errorf("%w: %w", billing.ErrDropNotStarted, err) // no connection
		}
		return nil, err
	}

	now := time.Now().UTC()
	// Best effort: the DB is already gone, and a stale registry version only
	// costs one skipped tenant on the next rollout — not worth failing on.
	_ = s.store.UpdateTenantSchema(ctx, tenantID, 0, model.RolloutIdle, "", 0, now)

	_ = s.store.InsertAudit(ctx, &model.AuditLog{
		ID:     idgen.New("aud"),
		Actor:  actor,
		Action: "drop_tenant_db",
		Target: tenantID,
		Meta: map[string]any{
			"db_name":  t.DBName,
			"shard_id": t.ShardID,
		},
		CreatedAt: now,
	})

	return &DBDropResult{TenantID: tenantID, DBName: t.DBName, Dropped: true}, nil
}

// dropCentralDB asks the gateway to drop a tenant's central DB (the teardown
// counterpart of rollout.Service's migrate call).
func (s *Service) dropCentralDB(ctx context.Context, gateway, dbName string) error {
	tok, err := s.IssueOpsToken()
	if err != nil {
		return fmt.Errorf("mint ops token: %w", err)
	}
	payload, _ := json.Marshal(map[string]string{"db_name": dbName})
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, gateway+"/admin/db", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var body struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusOK || !body.OK {
		if body.Error != "" {
			return fmt.Errorf("%s", body.Error)
		}
		return fmt.Errorf("gateway status %d", resp.StatusCode)
	}
	return nil
}

// resolveShard returns the tenant's assigned shard, assigning a least-loaded one
// on the fly for legacy tenants that predate sharding or tenants whose shard has
// been decommissioned/deleted.
func (s *Service) resolveShard(ctx context.Context, t *model.Tenant) (*model.Shard, error) {
	if t.ShardID != "" {
		shard, err := s.store.ShardByID(ctx, t.ShardID)
		if err == nil {
			return shard, nil
		}
		if !errors.Is(err, mongostore.ErrNotFound) {
			return nil, err
		}
		// Shard was decommissioned; force-assign to a live shard (ops-time event,
		// not steady-state, so an unconditional write is acceptable here).
		shard, err = s.store.LeastLoadedShard(ctx)
		if err != nil {
			return nil, err
		}
		if err := s.store.SetTenantShard(ctx, t.ID, shard.ID, time.Now().UTC()); err != nil {
			return nil, err
		}
		t.ShardID = shard.ID
		return shard, nil
	}
	// Legacy tenant (no shard assigned yet). Use a DB-level CAS so that two
	// concurrent IssueSyncToken calls for the same tenant both end up with the
	// same shard_id — the loser re-reads and returns the winner's choice.
	shard, err := s.store.LeastLoadedShard(ctx)
	if err != nil {
		return nil, err
	}
	assigned, err := s.store.AssignShardIfEmpty(ctx, t.ID, shard.ID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if assigned {
		t.ShardID = shard.ID
		return shard, nil
	}
	// Lost the CAS race — another concurrent call already wrote a shard.
	// Re-fetch to get the actual assignment and return that shard.
	fresh, err := s.store.TenantByID(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	t.ShardID = fresh.ShardID
	return s.store.ShardByID(ctx, fresh.ShardID)
}

// --- helpers ---

func (s *Service) owned(ctx context.Context, accountID, tenantID string) (*model.Tenant, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if _, err := s.memberRole(ctx, tenantID, accountID); err != nil {
		return nil, err
	}
	return t, nil
}

// memberRole is the membership call every tenant-scoped method goes
// through — owned() uses it for a bare access check; InviteMember/RevokeMember
// (T14) also need the actual role to enforce their owner-only gate.
// RequireRole (T105) prefers the perm.Scope httpapi's requirePerm
// middleware already resolved for this request over a second
// MemberByAccount read; a non-HTTP caller (or a test using
// context.Background()) falls back to the same store read as before.
func (s *Service) memberRole(ctx context.Context, tenantID, accountID string) (model.MemberRole, error) {
	role, err := membership.RequireRole(ctx, s.store, tenantID, accountID)
	if err != nil {
		if errors.Is(err, membership.ErrForbidden) {
			return "", ErrForbidden
		}
		return "", err
	}
	return role, nil
}

func (s *Service) activeTenant(ctx context.Context, accountID, tenantID string) (*model.Tenant, error) {
	t, err := s.owned(ctx, accountID, tenantID)
	if err != nil {
		return nil, err
	}
	if t.Status != model.TenantActive {
		return nil, ErrTenantSuspended
	}
	return t, nil
}

// ownedBranch is the choke point for every control-plane branch route
// (rename, contact, status, device bind — spec D5d, T121): it checks
// membership the same way owned() does, and additionally refuses a branch
// outside a scoped caller's allowlist with ErrForbiddenScope. Built on
// membership.RequireScope directly (not owned()+RequireScope) so an HTTP
// request that already ran through requirePerm pays for the membership
// read once, matching hq.resolveGateway's T105 pattern.
func (s *Service) ownedBranch(ctx context.Context, accountID, tenantID, branchID string) (*model.Branch, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	scope, err := membership.RequireScope(ctx, s.store, t, accountID)
	if err != nil {
		if errors.Is(err, membership.ErrForbidden) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	b, err := s.store.BranchByID(ctx, branchID)
	if err != nil {
		return nil, err
	}
	if b.TenantID != tenantID {
		return nil, ErrForbidden
	}
	if !scope.AllowsBranch(b.ID) {
		return nil, ErrForbiddenScope
	}
	return b, nil
}

// ownedUnscoped is owned() narrowed by spec D5c: an operation with no branch
// identity of its own (company edit, branch creation — the branch could not
// then be seen by whoever created it, per D4) cannot be authorized by a
// branch allowlist, so it requires an unscoped member. Mirrors
// hq.requireUnscoped's reasoning and error code, and ownedBranch's shape:
// built on membership.RequireScope directly so an HTTP request that already
// ran through requirePerm pays for the membership read once.
func (s *Service) ownedUnscoped(ctx context.Context, accountID, tenantID string) (*model.Tenant, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	scope, err := membership.RequireScope(ctx, s.store, t, accountID)
	if err != nil {
		if errors.Is(err, membership.ErrForbidden) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	if !scope.IsUnscoped() {
		return nil, ErrForbiddenUnscoped
	}
	return t, nil
}

// normalizeGUID lowercases and validates a client-supplied GUID, or mints a
// new GUIDv7 when empty (matching the POS app's Guid.CreateVersion7 ids).
func normalizeGUID(id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		u, err := uuid.NewV7()
		if err != nil {
			return "", err
		}
		return u.String(), nil
	}
	u, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return "", fmt.Errorf("invalid guid: %w", err)
	}
	return u.String(), nil
}
