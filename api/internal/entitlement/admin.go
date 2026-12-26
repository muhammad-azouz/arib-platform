package entitlement

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"golang.org/x/mod/semver"
)

var (
	// ErrManaged refuses an action of the old license system for a client that
	// is no longer on it: it would change nothing, or go around the entitlement.
	ErrManaged = errors.New("this client is on the new license system; change its entitlement instead")

	// ErrReasonRequired means an admin gave no reason for a change.
	ErrReasonRequired = errors.New("a reason is required")
	// ErrInvalidSlots means the requested number of slots makes no sense.
	ErrInvalidSlots = errors.New("invalid slot change")
	// ErrSlotsChanged means the slot count is not what the admin saw.
	ErrSlotsChanged = errors.New("the slots changed meanwhile; look at the new numbers and try again")
	// ErrBranchPending means the first branch is not registered yet.
	ErrBranchPending = errors.New("the first branch is not registered yet; change its slots instead of moving one")
	// ErrInvalidModule means the module list has a code that cannot be granted.
	ErrInvalidModule = errors.New("invalid module")
	// ErrInvalidTrialEnd means the new end date is not usable.
	ErrInvalidTrialEnd = errors.New("the trial must end later than it does now, in the future, and within a year")
	// ErrTrialPaid means the tenant has paid, so it has no trial to change.
	ErrTrialPaid = errors.New("this tenant has paid; it has no trial")
	// ErrInvoiceNotApplied means the base package is paid but did not take
	// effect yet, so the tenant only looks as if it were on trial.
	ErrInvoiceNotApplied = errors.New("the base package is paid but not applied yet; retry that invoice first")
	// ErrNoTrialRecord means no PC with that machine id has used a trial.
	ErrNoTrialRecord = errors.New("no PC with this machine id has used a trial")
	// ErrUnknownVersion means no changelog has the version.
	ErrUnknownVersion = errors.New("this version is not in the changelog")
	// ErrLowerGrant means the tenant already has a newer version granted.
	ErrLowerGrant = errors.New("a newer version is already granted; PCs that run it would stop working")
)

// SlotsInUseError means more PCs hold a slot than would be left.
type SlotsInUseError struct{ InUse int }

func (e *SlotsInUseError) Error() string {
	return fmt.Sprintf("%d PCs are using slots of this branch; release one first", e.InUse)
}

const (
	maxSlots       = 1000 // per branch, against typing mistakes
	maxTrialLength = 366 * 24 * time.Hour
)

// SlotKind is what a slot is for.
type SlotKind string

const (
	SlotPC       SlotKind = "pc"
	SlotAribLink SlotKind = "ariblink"
)

// By is the admin making a change, and why.
type By struct{ Actor, Reason string }

// AdminStore is the storage Admin needs. Each write is one atomic update.
type AdminStore interface {
	SlotStore
	BranchesByTenant(ctx context.Context, tenantID string) ([]model.Branch, error)
	BranchDeviceByID(ctx context.Context, id string) (*model.BranchDevice, error)
	BranchDevicesSince(ctx context.Context, tenantID string, since time.Time) ([]model.BranchDevice, error)
	InvoicesByTenant(ctx context.Context, tenantID string) ([]model.Invoice, error)

	ChangeBranchSlots(ctx context.Context, tenantID, branchID string, e mongostore.SlotEdit) (bool, error)
	ChangePendingSlots(ctx context.Context, tenantID string, e mongostore.SlotEdit) (bool, error)
	ApplyBranchSlots(ctx context.Context, tenantID, branchID, marker string, add mongostore.BranchSlots, at time.Time) error
	ClearSlotMove(ctx context.Context, branchID, moveID string, at time.Time) error

	SetEntitlementModules(ctx context.Context, tenantID string, modules []string, at time.Time) (*model.Tenant, error)
	SetGrantedVersion(ctx context.Context, tenantID, old, version string, at time.Time) (*model.Tenant, error)
	MoveTrialEnd(ctx context.Context, tenantID string, until time.Time, mustBeLater bool, at time.Time) (*model.Tenant, error)
	ReassignTrial(ctx context.Context, machineID, tenantID, accountID string) (*model.TrialLedger, error)
	InsertAudit(ctx context.Context, a *model.AuditLog) error
}

// Admin changes what a tenant owns outside of invoices. Every change needs a
// reason and leaves an audit record with the old and new values. A tenant
// without an entitlement is refused with ErrNotMigrated.
type Admin struct {
	store    AdminStore
	slots    *Slots
	trial    time.Duration
	released func(version string) bool
}

// NewAdmin builds an Admin. trial is the length of a new trial; released reports
// whether a changelog has a version.
func NewAdmin(store AdminStore, trial time.Duration, released func(version string) bool) *Admin {
	return &Admin{store: store, slots: NewSlots(store), trial: trial, released: released}
}

// --- reading ---

// BranchView is a branch with its slots, or the first branch while it is not
// registered yet: then Pending is set and ID is empty.
type BranchView struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Status        model.BranchStatus `json:"status"`
	Pending       bool               `json:"pending"`
	PCSlots       int                `json:"pc_slots"`
	PCsInUse      int                `json:"pcs_in_use"`
	AribLinkSlots int                `json:"ariblink_slots"`
}

// TenantView is all an admin sees of a tenant's entitlement.
type TenantView struct {
	Tenant   *model.Tenant
	Branches []BranchView         // the pending one first
	Devices  []model.BranchDevice // active, and released in the last 30 days
}

// View reads a tenant's entitlement, slots and PCs. It first finishes a claim or
// a slot move that stopped halfway, so the numbers add up.
func (a *Admin) View(ctx context.Context, tenantID string) (*TenantView, error) {
	t, err := a.tenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if err := a.slots.finishClaim(ctx, t); err != nil {
		return nil, err
	}
	if _, err := a.finishMoves(ctx, tenantID); err != nil {
		return nil, err
	}
	branches, err := a.store.BranchesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	v := &TenantView{Tenant: t}
	if v.Devices, err = a.store.BranchDevicesSince(ctx, tenantID, now().Add(-releaseWindow)); err != nil {
		return nil, err
	}
	if p := t.Entitlement.PendingBranch; p != nil {
		v.Branches = append(v.Branches, BranchView{
			Pending: true, Status: model.BranchActive, PCSlots: p.PCSlots, AribLinkSlots: p.AribLinkSlots,
		})
	}
	for _, b := range branches {
		v.Branches = append(v.Branches, BranchView{
			ID: b.ID, Name: b.Name, Status: b.Status, PCSlots: b.Seats, AribLinkSlots: AribLinkSlots(b),
		})
	}
	for _, d := range v.Devices {
		if i := slices.IndexFunc(v.Branches, func(b BranchView) bool { return b.ID == d.BranchID }); i >= 0 && d.Status == model.DeviceActive {
			v.Branches[i].PCsInUse++
		}
	}
	return v, nil
}

func (a *Admin) tenant(ctx context.Context, id string) (*model.Tenant, error) {
	t, err := a.store.TenantByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	return t, nil
}

// --- slots ---

// SlotChange sets a branch's slot count. An empty BranchID is the first branch,
// registered or not. From is the count the admin saw.
type SlotChange struct {
	BranchID string
	Kind     SlotKind
	From, To int
}

// SetSlots changes how many PCs or AribLink terminals a branch may have. It
// never goes below the PCs in use, also when one is activated at this moment.
func (a *Admin) SetSlots(ctx context.Context, by By, tenantID string, c SlotChange) error {
	if err := by.check(); err != nil {
		return err
	}
	if c.From == c.To {
		return fmt.Errorf("%w: the number is the same", ErrInvalidSlots)
	}
	branchID, err := a.changeSlots(ctx, tenantID, c, nil)
	if err != nil {
		return err
	}
	a.audit(ctx, by, "entitlement.set_slots", tenantID, map[string]any{
		"branch_id": branchID, "kind": c.Kind, "old": c.From, "new": c.To,
	})
	return nil
}

// changeSlots applies c and returns the branch it applied to, which is a real
// one if the pending slots were claimed meanwhile.
func (a *Admin) changeSlots(ctx context.Context, tenantID string, c SlotChange, move *model.SlotMove) (string, error) {
	if c.Kind != SlotPC && c.Kind != SlotAribLink {
		return "", fmt.Errorf("%w: unknown kind %q", ErrInvalidSlots, c.Kind)
	}
	if c.To < 1 || c.To > maxSlots {
		return "", fmt.Errorf("%w: a branch has 1 to %d slots", ErrInvalidSlots, maxSlots)
	}
	for range takeAttempts {
		t, p, err := a.slots.pool(ctx, tenantID, c.BranchID)
		if err != nil {
			return "", err
		}
		have := p.slots
		if c.Kind == SlotAribLink {
			if have, err = a.aribLinks(ctx, t, p); err != nil {
				return "", err
			}
		}
		if have != c.From {
			return "", ErrSlotsChanged
		}
		if c.Kind == SlotPC && c.To < c.From {
			err := a.makeRoom(ctx, tenantID, p, c.To)
			if errors.Is(err, errRaced) {
				continue
			}
			if err != nil {
				return "", err
			}
		}
		edit := mongostore.SlotEdit{
			AribLink: c.Kind == SlotAribLink, DefaultAribLink: defaultAribLinkSlots,
			From: c.From, To: c.To, Rev: p.rev, Move: move, At: now(),
		}
		var ok bool
		if p.branchID == "" {
			ok, err = a.store.ChangePendingSlots(ctx, tenantID, edit)
		} else {
			ok, err = a.store.ChangeBranchSlots(ctx, tenantID, p.branchID, edit)
		}
		if ok || err != nil {
			return p.branchID, err
		}
		// A PC took a slot, an invoice added one, or the branch was claimed.
	}
	return "", fmt.Errorf("slots of tenant %s keep changing", tenantID)
}

func (a *Admin) aribLinks(ctx context.Context, t *model.Tenant, p pool) (int, error) {
	if p.branchID == "" {
		return t.Entitlement.PendingBranch.AribLinkSlots, nil
	}
	b, err := a.store.BranchByID(ctx, p.branchID)
	if err != nil {
		return 0, err
	}
	return AribLinkSlots(*b), nil
}

// makeRoom checks that the PCs of p fit in the given number of slots, and gives
// those with a higher number one that will still exist.
func (a *Admin) makeRoom(ctx context.Context, tenantID string, p pool, slots int) error {
	active, err := a.store.ActiveBranchDevicesByTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	used := 0
	for _, d := range active {
		if p.has(d) {
			used++
		}
	}
	if used > slots {
		return &SlotsInUseError{InUse: used}
	}
	p.slots = slots
	if _, err := a.slots.freeSlot(ctx, p, active); !errors.Is(err, ErrSlotLimit) { // full is fine
		return err
	}
	return nil
}

// SlotMove takes one slot from a branch and gives it to another. FromSlots is
// the count the admin saw in the branch that loses it.
type SlotMove struct {
	Kind                 SlotKind
	FromBranch, ToBranch string
	FromSlots            int
}

// MoveSlot moves a slot between two registered branches.
//
// That takes two writes, on two documents. The first one also stores the move on
// the branch the slot leaves, so when it stops there the slot is not lost:
// repeating the request, reading the tenant (View) or any later move finishes
// it. Adding it to the other branch is guarded by a marker, so it cannot arrive
// twice.
func (a *Admin) MoveSlot(ctx context.Context, by By, tenantID string, m SlotMove) error {
	if err := by.check(); err != nil {
		return err
	}
	if m.FromBranch == "" || m.ToBranch == "" {
		return ErrBranchPending
	}
	if m.FromBranch == m.ToBranch {
		return fmt.Errorf("%w: choose another branch", ErrInvalidSlots)
	}
	if _, err := a.tenant(ctx, tenantID); err != nil {
		return err
	}
	finished, err := a.finishMoves(ctx, tenantID)
	if err != nil {
		return err
	}
	if slices.Contains(finished, m) {
		return nil // this was the request that stopped halfway
	}
	_, to, err := a.slots.pool(ctx, tenantID, m.ToBranch)
	if err != nil {
		return err
	}
	if to.inactive {
		return ErrBranchInactive
	}
	move := &model.SlotMove{
		ID: idgen.New("mov"), Kind: string(m.Kind), ToBranch: m.ToBranch, OldFrom: m.FromSlots,
		Actor: by.Actor, Reason: strings.TrimSpace(by.Reason),
	}
	if _, err := a.changeSlots(ctx, tenantID, SlotChange{BranchID: m.FromBranch, Kind: m.Kind, From: m.FromSlots, To: m.FromSlots - 1}, move); err != nil {
		return err
	}
	return a.finishMove(ctx, tenantID, m.FromBranch, *move)
}

// finishMoves completes the moves that stopped halfway and returns them.
func (a *Admin) finishMoves(ctx context.Context, tenantID string) ([]SlotMove, error) {
	branches, err := a.store.BranchesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var done []SlotMove
	for _, b := range branches {
		if m := b.SlotMove; m != nil {
			if err := a.finishMove(ctx, tenantID, b.ID, *m); err != nil {
				return nil, err
			}
			done = append(done, SlotMove{SlotKind(m.Kind), b.ID, m.ToBranch, m.OldFrom})
		}
	}
	return done, nil
}

// finishMove brings a slot that left its branch to the new one. Every step is
// harmless when repeated, also by two callers at once.
func (a *Admin) finishMove(ctx context.Context, tenantID, from string, m model.SlotMove) error {
	add := mongostore.BranchSlots{PC: 1}
	if SlotKind(m.Kind) == SlotAribLink {
		add = mongostore.BranchSlots{AribLink: 1, DefaultAribLink: defaultAribLinkSlots}
	}
	if err := a.store.ApplyBranchSlots(ctx, tenantID, m.ToBranch, "move:"+m.ID, add, now()); err != nil {
		return fmt.Errorf("add the moved slot: %w", err)
	}
	log := auditLog(By{m.Actor, m.Reason}, "entitlement.move_slot", tenantID, map[string]any{
		"kind": m.Kind, "from_branch": from, "to_branch": m.ToBranch, "old_from": m.OldFrom, "new_from": m.OldFrom - 1,
	})
	log.ID = "aud_" + m.ID // one record, whoever finishes it
	if err := a.store.InsertAudit(ctx, log); err != nil && !mongostore.IsDuplicateKey(err) {
		return err
	}
	return a.store.ClearSlotMove(ctx, from, m.ID, now())
}

// --- modules ---

// SetModules replaces the tenant's modules. The core modules and the parent of a
// submodule are added. AribLink is refused: it is sold as slots.
func (a *Admin) SetModules(ctx context.Context, by By, tenantID string, modules []string) error {
	if err := by.check(); err != nil {
		return err
	}
	list, err := model.NormalizeModules(modules)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidModule, err)
	}
	if slices.Contains(list, model.ModuleAribLink) {
		return fmt.Errorf("%w: AribLink terminals are slots of a branch", ErrInvalidModule)
	}
	before, err := a.store.SetEntitlementModules(ctx, tenantID, list, now())
	if err != nil {
		return a.why(ctx, tenantID, err)
	}
	a.audit(ctx, by, "entitlement.set_modules", tenantID, map[string]any{"old": before.Entitlement.Modules, "new": list})
	return nil
}

// --- trial ---

// ExtendTrial moves the end of the trial to a later date, also when it has
// ended already. Free cloud and the trial's updates last as long.
func (a *Admin) ExtendTrial(ctx context.Context, by By, tenantID string, until time.Time) error {
	if err := by.check(); err != nil {
		return err
	}
	until = until.UTC().Truncate(time.Millisecond)
	if at := now(); !until.After(at) || until.After(at.Add(maxTrialLength)) {
		return ErrInvalidTrialEnd
	}
	if _, err := a.onTrial(ctx, tenantID); err != nil {
		return err
	}
	return a.moveTrialEnd(ctx, by, tenantID, "trial.extend", until, true, nil)
}

// ResetTrial starts the trial again from now, at its full length. It never makes
// it shorter.
//
// A PC gets one free trial ever, and the record of it names a tenant. The reset
// makes this the tenant for the PCs it has, and for machineID if given: a PC
// that is refused here because it used its trial somewhere else.
func (a *Admin) ResetTrial(ctx context.Context, by By, tenantID, machineID string) error {
	if err := by.check(); err != nil {
		return err
	}
	t, err := a.onTrial(ctx, tenantID)
	if err != nil {
		return err
	}
	active, err := a.store.ActiveBranchDevicesByTenant(ctx, tenantID)
	if err != nil {
		return err
	}
	meta := map[string]any{}
	if machineID = strings.TrimSpace(machineID); machineID != "" {
		old, err := a.store.ReassignTrial(ctx, machineID, t.ID, t.AccountID)
		if errors.Is(err, mongostore.ErrNotFound) {
			return ErrNoTrialRecord
		}
		if err != nil {
			return err
		}
		meta["machine_id"], meta["old_trial_tenant"], meta["old_trial_account"] = machineID, old.TenantID, old.AccountID
	}
	for _, d := range active {
		if _, err := a.store.ReassignTrial(ctx, d.MachineID, t.ID, t.AccountID); err != nil && !errors.Is(err, mongostore.ErrNotFound) {
			return err
		}
	}
	return a.moveTrialEnd(ctx, by, tenantID, "trial.reset", now().Add(a.trial).Truncate(time.Millisecond), false, meta)
}

// onTrial returns the tenant if it has not paid.
func (a *Admin) onTrial(ctx context.Context, tenantID string) (*model.Tenant, error) {
	t, err := a.tenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if t.Entitlement.TrialEndsAt == nil {
		return nil, ErrTrialPaid
	}
	invoices, err := a.store.InvoicesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for _, inv := range invoices {
		if inv.Status == model.InvoicePaid && inv.AppliedAt == nil &&
			slices.ContainsFunc(inv.Lines, func(l model.InvoiceLine) bool { return l.Code == model.ItemBasePackage }) {
			return nil, ErrInvoiceNotApplied
		}
	}
	return t, nil
}

func (a *Admin) moveTrialEnd(ctx context.Context, by By, tenantID, action string, until time.Time, mustBeLater bool, extra map[string]any) error {
	before, err := a.store.MoveTrialEnd(ctx, tenantID, until, mustBeLater, now())
	if errors.Is(err, mongostore.ErrNotFound) {
		t, err := a.tenant(ctx, tenantID)
		if err != nil {
			return err
		}
		if t.Entitlement.TrialEndsAt == nil {
			return ErrTrialPaid // paid at this very moment
		}
		return ErrInvalidTrialEnd
	}
	if err != nil {
		return err
	}
	e := before.Entitlement
	ends := latest(*e.TrialEndsAt, until)
	meta := map[string]any{
		"old_trial_ends_at": *e.TrialEndsAt, "new_trial_ends_at": ends,
		"old_updates_until": e.UpdatesUntil, "new_updates_until": latest(e.UpdatesUntil, until),
	}
	if OnTrialCloud(*e) {
		meta["old_cloud_until"], meta["new_cloud_until"] = e.Cloud.PaidUntil, ends
	}
	maps.Copy(meta, extra)
	a.audit(ctx, by, action, tenantID, meta)
	return nil
}

func latest(x, y time.Time) time.Time {
	if x.After(y) {
		return x
	}
	return y
}

// --- version grant ---

// GrantVersion lets every PC of the tenant run a version, and all older ones,
// for free. The updates date does not move. A grant is never lowered: PCs that
// updated already would refuse to start.
func (a *Admin) GrantVersion(ctx context.Context, by By, tenantID, version string) error {
	if err := by.check(); err != nil {
		return err
	}
	if version = strings.TrimSpace(version); !semver.IsValid("v"+version) || !a.released(version) {
		return ErrUnknownVersion
	}
	for range takeAttempts {
		t, err := a.tenant(ctx, tenantID)
		if err != nil {
			return err
		}
		old := t.Entitlement.GrantedVersion
		if old != "" && semver.Compare("v"+version, "v"+old) < 0 {
			return ErrLowerGrant
		}
		_, err = a.store.SetGrantedVersion(ctx, tenantID, old, version, now())
		if errors.Is(err, mongostore.ErrNotFound) {
			continue // another admin granted one meanwhile
		}
		if err != nil {
			return err
		}
		a.audit(ctx, by, "entitlement.grant_version", tenantID, map[string]any{"old": old, "new": version})
		return nil
	}
	return fmt.Errorf("the grant of tenant %s keeps changing", tenantID)
}

// --- PCs ---

// ReleaseDevice frees the slot of any PC of the tenant. The monthly limit does
// not apply, and does not count it. Releasing twice is harmless.
func (a *Admin) ReleaseDevice(ctx context.Context, by By, tenantID, deviceID string) error {
	if err := by.check(); err != nil {
		return err
	}
	if _, err := a.tenant(ctx, tenantID); err != nil {
		return err
	}
	d, err := a.store.BranchDeviceByID(ctx, deviceID)
	if errors.Is(err, mongostore.ErrNotFound) || (err == nil && d.TenantID != tenantID) {
		return ErrUnknownBinding
	}
	if err != nil {
		return err
	}
	freed, err := a.store.FreeBranchDevice(ctx, d.ID, model.ReleasedByAdmin, now())
	if err != nil || !freed {
		return err
	}
	a.audit(ctx, by, "entitlement.release_device", tenantID, map[string]any{
		"device_id": d.ID, "machine_id": d.MachineID, "machine_name": d.MachineName, "branch_id": d.BranchID,
		"old": model.DeviceActive, "new": model.DeviceReleased,
	})
	return nil
}

// --- helpers ---

func (b By) check() error {
	if strings.TrimSpace(b.Reason) == "" {
		return ErrReasonRequired
	}
	return nil
}

// why turns "nothing matched" into the reason: no such tenant, or an old one.
func (a *Admin) why(ctx context.Context, tenantID string, err error) error {
	if errors.Is(err, mongostore.ErrNotFound) {
		if _, terr := a.tenant(ctx, tenantID); terr != nil {
			return terr
		}
	}
	return err
}

func (a *Admin) audit(ctx context.Context, by By, action, tenantID string, meta map[string]any) {
	_ = a.store.InsertAudit(ctx, auditLog(by, action, tenantID, meta))
}

func auditLog(by By, action, tenantID string, meta map[string]any) *model.AuditLog {
	meta["tenant_id"], meta["reason"] = tenantID, strings.TrimSpace(by.Reason)
	return &model.AuditLog{ID: idgen.New("aud"), Actor: by.Actor, Action: action, Target: tenantID, Meta: meta, CreatedAt: now()}
}
