package entitlement

import (
	"context"
	"errors"
	"fmt"

	"github.com/aribpos/license-api/internal/membership"
	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/internal/perm"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/aribpos/license-api/pkg/licensetoken"
)

var (
	// ErrForbidden means the account has no access to the tenant.
	ErrForbidden = errors.New("tenant does not belong to this account")
	// ErrNotPermitted means the member's role lacks devices.activate.
	ErrNotPermitted = errors.New("activating a PC needs the devices.activate permission")
	// ErrBranchNotAllowed means the branch is outside the member's branch list.
	ErrBranchNotAllowed = errors.New("branch is outside this member's branches")
	// ErrSuspended means the tenant is suspended.
	ErrSuspended = errors.New("tenant is suspended")

	// ErrInvalidLease means the lease was not signed by us.
	ErrInvalidLease = errors.New("invalid lease")
	// ErrMachineMismatch means the lease belongs to another PC.
	ErrMachineMismatch = errors.New("lease belongs to another PC")
	// ErrReleased means the PC gave up its slot or an admin took it.
	ErrReleased = errors.New("this PC was released")
	// ErrUnknownBinding means the PC's slot no longer exists at all.
	ErrUnknownBinding = errors.New("this PC is not registered")

	// ErrMembersCannotCreateTenant means an account that was invited to a tenant
	// tried to start one of its own.
	ErrMembersCannotCreateTenant = errors.New("accounts invited as a member cannot create their own tenant")
)

// BranchChoice is one place a PC could be activated in.
type BranchChoice struct {
	TenantID   string `json:"tenant_id"`
	TenantName string `json:"tenant_name"`
	BranchID   string `json:"branch_id"` // empty: the branch is not registered yet
	BranchName string `json:"branch_name"`
}

// BranchRequiredError means several branches are possible and the user has to
// pick one.
type BranchRequiredError struct{ Choices []BranchChoice }

func (e *BranchRequiredError) Error() string { return "choose a branch to activate" }

// Registrar creates the tenant and trial of a new merchant. tenant.Service
// implements it; this package cannot import it.
type Registrar interface {
	StartTrial(ctx context.Context, accountID string) (*model.Tenant, error)
}

// Devices activates PCs and keeps their leases current. Both the /v2 routes
// and the /v1 routes that serve old desktops go through it.
type Devices struct {
	store     *mongostore.Store
	slots     *Slots
	signer    *licensetoken.Signer
	registrar Registrar
}

// NewDevices builds a Devices. A nil registrar means accounts without a tenant
// are left to the old license system (ENTITLEMENTS_FOR_NEW_TENANTS off).
func NewDevices(store *mongostore.Store, signer *licensetoken.Signer, registrar Registrar) *Devices {
	return &Devices{store: store, slots: NewSlots(store), signer: signer, registrar: registrar}
}

// Binding is an activated PC with what it belongs to.
type Binding struct {
	Tenant *model.Tenant
	Branch *model.Branch // nil while the PC waits for its branch
	Device *model.BranchDevice
}

// AribLinkSlots returns how many AribLink terminals may connect to the PC's
// branch.
func (b Binding) AribLinkSlots() int {
	switch {
	case b.Branch != nil:
		return AribLinkSlots(*b.Branch)
	case b.Tenant.Entitlement.PendingBranch != nil:
		return b.Tenant.Entitlement.PendingBranch.AribLinkSlots
	default:
		return defaultAribLinkSlots
	}
}

// BindRequest asks for a slot for a PC. Without a tenant or branch the account
// decides where it goes.
type BindRequest struct {
	PC       PC
	TenantID string
	BranchID string
	// AnyBranch takes the first branch with a free slot instead of asking which
	// one. Old desktops have no way to choose.
	AnyBranch bool
}

// Bind gives a PC a slot in a tenant of the signed-in account. ErrNotMigrated
// means the account still belongs to the old license system.
func (d *Devices) Bind(ctx context.Context, accountID string, in BindRequest) (*Binding, error) {
	reach, err := d.reachable(ctx, accountID, in)
	if err != nil {
		return nil, err
	}
	reach = keep(reach, func(a access) bool { return a.scope.Has(perm.DevicesActivate) })
	if len(reach) == 0 {
		return nil, ErrNotPermitted
	}
	if in.AnyBranch {
		// Prefer tenants the PC can actually work in.
		if good := keep(reach, func(a access) bool {
			return a.tenant.Status == model.TenantActive && Trial(*a.tenant.Entitlement, now()) != TrialEnded
		}); len(good) > 0 {
			reach = good
		}
	}
	if reach = keep(reach, func(a access) bool { return a.tenant.Status == model.TenantActive }); len(reach) == 0 {
		return nil, ErrSuspended
	}

	choices, err := d.choices(ctx, reach, in)
	if err != nil {
		return nil, err
	}
	if len(choices) > 1 && !in.AnyBranch {
		return nil, &BranchRequiredError{Choices: choices}
	}
	for _, c := range choices {
		var dev *model.BranchDevice
		dev, err = d.slots.Take(ctx, c.TenantID, c.BranchID, in.PC)
		if err == nil {
			return d.load(ctx, dev)
		}
		if !errors.Is(err, ErrSlotLimit) && !errors.Is(err, ErrBranchInactive) {
			return nil, err
		}
	}
	return nil, err
}

// access is a tenant the account can reach, with what it may do there.
type access struct {
	tenant *model.Tenant
	scope  *perm.Scope
}

func keep(all []access, ok func(access) bool) []access {
	var out []access
	for _, a := range all {
		if ok(a) {
			out = append(out, a)
		}
	}
	return out
}

// reachable lists the tenants the request may activate into, oldest first:
//
//  1. the one named in the request;
//  2. otherwise those the account owns;
//  3. otherwise, unless the account is a customer of the old system waiting for
//     migration, those it was invited to;
//  4. otherwise a new one on trial, if the account has nothing at all.
func (d *Devices) reachable(ctx context.Context, accountID string, in BindRequest) ([]access, error) {
	if in.TenantID != "" || in.BranchID != "" {
		a, err := d.named(ctx, accountID, in)
		if err != nil {
			return nil, err
		}
		return []access{*a}, nil
	}

	tenants, err := d.store.TenantsForAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	var owned, invited []access
	oldTenant := false
	for i := range tenants {
		t := &tenants[i]
		if t.Entitlement == nil {
			oldTenant = oldTenant || t.AccountID == accountID
			continue
		}
		scope, err := membership.RequireScope(ctx, d.store, t, accountID)
		if err != nil {
			return nil, err
		}
		if t.AccountID == accountID {
			owned = append(owned, access{t, scope})
		} else {
			invited = append(invited, access{t, scope})
		}
	}
	if len(owned) > 0 {
		return owned, nil
	}
	licenses, err := d.store.LicensesByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	for _, l := range licenses {
		// A signup trial that ran out is no reason to hold back a member.
		running := l.Status == model.LicenseActive && (l.ExpiresAt == nil || now().Before(*l.ExpiresAt))
		if l.Type == model.LicensePaid || running {
			return nil, ErrNotMigrated
		}
	}
	if oldTenant {
		return nil, ErrNotMigrated
	}
	if len(invited) > 0 {
		return invited, nil
	}
	if d.registrar == nil || len(tenants) > 0 || len(licenses) > 0 {
		return nil, ErrNotMigrated
	}
	return d.startTrial(ctx, accountID, in.PC.MachineID)
}

func (d *Devices) named(ctx context.Context, accountID string, in BindRequest) (*access, error) {
	tenantID := in.TenantID
	missing := ErrForbidden
	if in.BranchID != "" {
		missing = ErrUnknownBranch
		b, err := d.store.BranchByID(ctx, in.BranchID)
		if errors.Is(err, mongostore.ErrNotFound) || (err == nil && tenantID != "" && b.TenantID != tenantID) {
			return nil, ErrUnknownBranch
		}
		if err != nil {
			return nil, err
		}
		tenantID = b.TenantID
	}
	t, err := d.store.TenantByID(ctx, tenantID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	scope, err := membership.RequireScope(ctx, d.store, t, accountID)
	if errors.Is(err, membership.ErrForbidden) {
		return nil, missing
	}
	if err != nil {
		return nil, err
	}
	if t.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	return &access{t, scope}, nil
}

// startTrial creates the account's tenant. A PC that already had its trial is
// refused first, so it leaves no empty tenant behind.
func (d *Devices) startTrial(ctx context.Context, accountID, machineID string) ([]access, error) {
	used, err := d.store.TrialOf(ctx, machineID)
	if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
		return nil, err
	}
	if err == nil && used.AccountID != accountID {
		return nil, ErrTrialUsed
	}
	t, err := d.registrar.StartTrial(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if t.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	scope, err := membership.RequireScope(ctx, d.store, t, accountID)
	if err != nil {
		return nil, err
	}
	return []access{{t, scope}}, nil
}

// choices lists where the PC may go. If it already has a slot in one of the
// tenants and the request names no branch, that is the only choice.
func (d *Devices) choices(ctx context.Context, reach []access, in BindRequest) ([]BranchChoice, error) {
	var out []BranchChoice
	limited := false
	for _, a := range reach {
		choice := BranchChoice{TenantID: a.tenant.ID, TenantName: a.tenant.Name}
		current, err := d.slots.Held(ctx, a.tenant.ID, in.PC.MachineID)
		if err != nil {
			return nil, err
		}
		if current != nil {
			// Moving a PC takes it away from its branch, so the member needs
			// access to that one too.
			if !mayUse(a.scope, current.BranchID) {
				return nil, ErrBranchNotAllowed
			}
			if in.BranchID == "" {
				choice.BranchID = current.BranchID
				return []BranchChoice{choice}, nil
			}
		}
		if in.BranchID != "" {
			if !mayUse(a.scope, in.BranchID) {
				return nil, ErrBranchNotAllowed
			}
			choice.BranchID = in.BranchID
			return []BranchChoice{choice}, nil
		}

		if err := d.slots.finishClaim(ctx, a.tenant); err != nil {
			return nil, err
		}
		if a.tenant.Entitlement.PendingBranch != nil {
			if mayUse(a.scope, "") {
				out = append(out, choice)
			} else {
				limited = true
			}
		}
		branches, err := d.store.BranchesByTenant(ctx, a.tenant.ID)
		if err != nil {
			return nil, err
		}
		for _, b := range branches {
			if b.Status != model.BranchActive {
				continue
			}
			if !mayUse(a.scope, b.ID) {
				limited = true
				continue
			}
			choice.BranchID, choice.BranchName = b.ID, b.Name
			out = append(out, choice)
		}
	}
	if len(out) == 0 {
		if limited {
			return nil, ErrBranchNotAllowed
		}
		return nil, ErrBranchInactive
	}
	return out, nil
}

// mayUse reports whether the member may use a branch. An empty id is the
// pending branch: a list of branches cannot name it, so it takes a member
// without one.
func mayUse(scope *perm.Scope, branchID string) bool {
	if branchID == "" {
		return scope.IsUnscoped()
	}
	return scope.AllowsBranch(branchID)
}

// load reads the tenant and branch of a PC.
func (d *Devices) load(ctx context.Context, dev *model.BranchDevice) (*Binding, error) {
	t, err := d.store.TenantByID(ctx, dev.TenantID)
	if err != nil {
		return nil, err
	}
	if t.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	b := &Binding{Tenant: t, Device: dev}
	if dev.BranchID == "" {
		return b, nil
	}
	if b.Branch, err = d.store.BranchByID(ctx, dev.BranchID); err != nil {
		return nil, err
	}
	return b, nil
}

// Refresh returns the current state of the PC that holds a lease. The lease and
// a matching machine id are the proof: no user is signed in.
//
// reg is the company and branch the PC created locally, or nil. When they are
// refused (ErrCompanyConflict, ErrInvalidRegistration) the PC keeps working, so
// the binding is returned together with the error.
func (d *Devices) Refresh(ctx context.Context, lease, machineID string, reg *Registration) (*Binding, error) {
	dev, err := d.holder(ctx, lease, machineID)
	if err != nil {
		return nil, err
	}
	if dev.Status != model.DeviceActive {
		// It may hold a newer slot: it moved, or was activated again, and the
		// answer with the new lease got lost.
		if dev, err = d.slots.Held(ctx, dev.TenantID, machineID); err != nil {
			return nil, err
		}
		if dev == nil {
			return nil, ErrReleased
		}
	}
	return d.refresh(ctx, dev, reg)
}

// refresh reloads an active PC, places it if its branch is known by now, and
// notes that it was seen.
func (d *Devices) refresh(ctx context.Context, dev *model.BranchDevice, reg *Registration) (*Binding, error) {
	t, err := d.store.TenantByID(ctx, dev.TenantID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return nil, ErrUnknownBinding
	}
	if err != nil {
		return nil, err
	}
	if t.Status != model.TenantActive {
		return nil, ErrSuspended
	}
	if t.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	var refused error
	if reg != nil {
		refused = d.register(ctx, t, *reg)
		if refused != nil && !errors.Is(refused, ErrCompanyConflict) && !errors.Is(refused, ErrInvalidRegistration) {
			return nil, refused
		}
	}
	if dev, err = d.slots.settle(ctx, *dev); err != nil {
		return nil, err
	}
	if err := d.store.TouchBranchDeviceSeen(ctx, dev.ID, now()); err != nil {
		return nil, err
	}
	b, err := d.load(ctx, dev)
	if err != nil {
		return nil, err
	}
	return b, refused
}

// Find returns the PC's slot in one of the account's tenants, for an old desktop
// that has a session but no lease. An account that was only invited may have a
// license of its own in the old system, so there a missing PC is
// ErrNotMigrated; an owner has nothing else, and gets ErrUnknownBinding.
func (d *Devices) Find(ctx context.Context, accountID, machineID string) (*Binding, error) {
	tenants, err := d.store.TenantsForAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	var found *model.BranchDevice
	missing, works := ErrNotMigrated, false
	for _, t := range tenants {
		if t.Entitlement == nil {
			continue
		}
		if t.AccountID == accountID {
			missing = ErrUnknownBinding
		}
		dev, err := d.slots.Held(ctx, t.ID, machineID)
		if err != nil {
			return nil, err
		}
		usable := t.Status == model.TenantActive && Trial(*t.Entitlement, now()) != TrialEnded
		if dev != nil && (found == nil || (usable && !works)) {
			found, works = dev, usable
		}
	}
	if found == nil {
		return nil, missing
	}
	return d.refresh(ctx, found, nil)
}

// ReleaseByID frees a slot for a signed-in user, for old desktops. It needs the
// same rights as activating a PC there.
func (d *Devices) ReleaseByID(ctx context.Context, accountID, deviceID string) error {
	dev, err := d.store.BranchDeviceByID(ctx, deviceID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return ErrNotMigrated // an id of the old system, or none at all
	}
	if err != nil {
		return err
	}
	a, err := d.named(ctx, accountID, BindRequest{TenantID: dev.TenantID})
	if err != nil {
		return err
	}
	if !a.scope.Has(perm.DevicesActivate) {
		return ErrNotPermitted
	}
	if !mayUse(a.scope, dev.BranchID) {
		return ErrBranchNotAllowed
	}
	return d.slots.Release(ctx, *dev, model.ReleasedByApp)
}

// TenantDevices is a tenant with the PCs an account may manage there.
type TenantDevices struct {
	Tenant        *model.Tenant
	Devices       []model.BranchDevice // oldest first
	AribLinkSlots int
}

// Tenants lists the tenants with an entitlement in which the account may
// activate PCs.
func (d *Devices) Tenants(ctx context.Context, accountID string) ([]TenantDevices, error) {
	tenants, err := d.store.TenantsForAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	var out []TenantDevices
	for i := range tenants {
		t := &tenants[i]
		if t.Entitlement == nil {
			continue
		}
		scope, err := membership.RequireScope(ctx, d.store, t, accountID)
		if err != nil {
			return nil, err
		}
		if !scope.Has(perm.DevicesActivate) {
			continue
		}
		active, err := d.store.ActiveBranchDevicesByTenant(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		item := TenantDevices{Tenant: t, AribLinkSlots: Binding{Tenant: t}.AribLinkSlots()}
		for _, dev := range active {
			if mayUse(scope, dev.BranchID) {
				item.Devices = append(item.Devices, dev)
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// Release frees the slot of the PC that holds a lease. Repeating it is
// harmless. It works for a suspended tenant too.
func (d *Devices) Release(ctx context.Context, lease, machineID string) error {
	dev, err := d.holder(ctx, lease, machineID)
	if err != nil {
		return err
	}
	if dev.Status != model.DeviceActive {
		if dev.ReleasedBy != model.ReleasedByMove {
			return nil
		}
		if dev, err = d.slots.Held(ctx, dev.TenantID, machineID); err != nil || dev == nil {
			return err
		}
	}
	return d.slots.Release(ctx, *dev, model.ReleasedByApp)
}

// holder checks a lease and returns the slot it was issued for, released or
// not.
func (d *Devices) holder(ctx context.Context, lease, machineID string) (*model.BranchDevice, error) {
	l, err := d.signer.VerifyLease(lease)
	if err != nil {
		return nil, ErrInvalidLease
	}
	if l.Fingerprint != machineID {
		return nil, ErrMachineMismatch
	}
	dev, err := d.store.BranchDeviceByID(ctx, l.BindingID)
	if errors.Is(err, mongostore.ErrNotFound) || (err == nil && dev.TenantID != l.TenantID) {
		return nil, ErrUnknownBinding
	}
	return dev, err
}

// Lease signs what the PC's tenant owns right now.
func (d *Devices) Lease(b Binding) (string, error) {
	e := b.Tenant.Entitlement
	l := licensetoken.Lease{
		TenantID:      b.Tenant.ID,
		BranchID:      b.Device.BranchID,
		BindingID:     b.Device.ID,
		Fingerprint:   b.Device.MachineID,
		Kind:          licensetoken.LeaseKindPC,
		Modules:       e.Modules,
		AribLinkSlots: b.AribLinkSlots(),
		UpdatesUntil:  e.UpdatesUntil,
		TrialEndsAt:   e.TrialEndsAt,
		IssuedAt:      now(),
	}
	if e.GrantedVersion != "" {
		l.GrantedVersion = &e.GrantedVersion
	}
	if e.Cloud != nil {
		l.CloudPaidUntil = &e.Cloud.PaidUntil
	}
	tok, err := d.signer.SignLease(l)
	if err != nil {
		return "", fmt.Errorf("sign lease: %w", err)
	}
	return tok, nil
}
