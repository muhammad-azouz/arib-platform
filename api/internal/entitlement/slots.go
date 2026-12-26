package entitlement

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

var (
	// ErrSlotLimit means every PC slot of the branch is in use.
	ErrSlotLimit = errors.New("every PC slot of this branch is in use")
	// ErrBranchInactive means the branch is switched off.
	ErrBranchInactive = errors.New("branch is deactivated")
	// ErrUnknownBranch means the tenant has no such branch.
	ErrUnknownBranch = errors.New("no such branch")
	// ErrTrialUsed means the PC already had a free trial somewhere else.
	ErrTrialUsed = errors.New("this device has already used a free trial")
)

// ReleaseLimitError means the slot was released too often lately.
type ReleaseLimitError struct {
	RetryAt time.Time // when the PC may release it again
}

func (e *ReleaseLimitError) Error() string {
	return fmt.Sprintf("this slot was already released %d times in 30 days", releaseLimit)
}

// SlotStore is the storage Slots needs. Each write is one atomic update.
type SlotStore interface {
	TenantByID(ctx context.Context, id string) (*model.Tenant, error)
	BranchByID(ctx context.Context, id string) (*model.Branch, error)
	BranchFromPending(ctx context.Context, tenantID string) (*model.Branch, error)

	ReservePendingBranch(ctx context.Context, tenantID string, b *model.Branch, at time.Time) error
	InsertBranchIfMissing(ctx context.Context, b *model.Branch) error
	ClearPendingBranch(ctx context.Context, tenantID, branchID string, at time.Time) error

	ActiveBranchDevicesByTenant(ctx context.Context, tenantID string) ([]model.BranchDevice, error)
	InsertBranchDevice(ctx context.Context, d *model.BranchDevice) error
	SetBranchDeviceSlot(ctx context.Context, id, old, slotKey string) (bool, error)
	ConfirmSlot(ctx context.Context, tenantID, branchID string, slot int) (bool, error)
	PlaceBranchDevice(ctx context.Context, id, branchID string) error
	FreeBranchDevice(ctx context.Context, id string, by model.ReleasedBy, at time.Time) (bool, error)
	AppReleasesOfSlot(ctx context.Context, slotKey string, since time.Time) ([]time.Time, error)

	TrialOf(ctx context.Context, machineID string) (*model.TrialLedger, error)
	RecordTrial(ctx context.Context, l *model.TrialLedger) error
}

// Slots decides which PCs hold a tenant's paid slots.
//
// The slots of a branch are numbered, and each active PC holds one number
// under a unique index. So when two PCs reach for the last slot the database
// lets exactly one have it. Counting first and inserting after cannot do that:
// both may pass the count, and if both then back off, both lose.
//
// PCs that wait for the tenant's pending branch hold numbers from the same
// series as the branch that will take those slots. Placing them is then only a
// change of branch id: no slot is freed or taken on the way.
//
// The slot count is in another document than the PCs, so an admin lowering it
// and a PC taking a slot could miss each other. Therefore a PC confirms its slot
// on the document with the count (confirm), and the count is only lowered if
// nobody did so since the PCs were counted (Admin.SetSlots). Whichever write
// comes first wins, and the other side sees it.
type Slots struct {
	store SlotStore
}

// NewSlots builds a Slots.
func NewSlots(store SlotStore) *Slots { return &Slots{store: store} }

// PC is the desktop asking for a slot.
type PC struct {
	MachineID   string
	MachineName string
	OS          string
}

// errRaced means someone else changed the slots in between; look again.
var errRaced = errors.New("slots changed meanwhile")

// takeAttempts is far more than needed: every retry means another PC got
// through.
const takeAttempts = 100

// Take gives pc a slot in a branch, or among the PCs waiting for the pending
// branch when branchID is empty. A PC has one slot per tenant: it gets back the
// one it holds, and a slot it holds in another branch is given up once it has
// the new one.
func (s *Slots) Take(ctx context.Context, tenantID, branchID string, pc PC) (*model.BranchDevice, error) {
	for range takeAttempts {
		d, err := s.take(ctx, tenantID, branchID, pc)
		if !errors.Is(err, errRaced) {
			return d, err
		}
	}
	return nil, fmt.Errorf("slots of tenant %s keep changing", tenantID)
}

func (s *Slots) take(ctx context.Context, tenantID, branchID string, pc PC) (*model.BranchDevice, error) {
	t, p, err := s.pool(ctx, tenantID, branchID)
	if err != nil {
		return nil, err
	}
	active, err := s.store.ActiveBranchDevicesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}

	for _, d := range active {
		if d.MachineID != pc.MachineID || !p.has(d) {
			continue
		}
		if d.BranchID != p.branchID { // it was waiting for this branch
			if err := s.place(ctx, d, p.branchID); err != nil {
				return nil, err
			}
			return nil, errRaced
		}
		if _, err := s.recordTrial(ctx, t, pc.MachineID); err != nil {
			return nil, err // a call that stopped after taking the slot skipped it
		}
		return &d, s.dropOlder(ctx, d, active)
	}

	if p.inactive {
		return nil, ErrBranchInactive
	}
	// Refuse a used trial before it can hold a slot, even for a moment.
	if ok, err := s.trialAllowed(ctx, t, pc.MachineID); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrTrialUsed
	}
	free, err := s.freeSlot(ctx, p, active)
	if err != nil {
		return nil, err
	}
	d, err := s.insert(ctx, tenantID, p, free, pc)
	if err != nil {
		return nil, err
	}
	// Before anything else is given up for it: is the slot still there?
	if ok, err := s.confirm(ctx, p, *d, free); err != nil {
		return nil, err
	} else if !ok {
		if _, err := s.store.FreeBranchDevice(ctx, d.ID, model.ReleasedByMove, now()); err != nil {
			return nil, err
		}
		return nil, errRaced
	}
	ok, err := s.recordTrial(ctx, t, pc.MachineID)
	if err != nil {
		return nil, err
	}
	if !ok { // the same PC started another tenant's trial at this very moment
		if _, err := s.store.FreeBranchDevice(ctx, d.ID, model.ReleasedByMove, now()); err != nil {
			return nil, err
		}
		return nil, ErrTrialUsed
	}
	if active, err = s.store.ActiveBranchDevicesByTenant(ctx, tenantID); err != nil {
		return nil, err
	}
	if err := s.dropOlder(ctx, *d, active); err != nil {
		return nil, err
	}
	return s.settle(ctx, *d)
}

// Held returns the slot a PC has in the tenant, or nil.
func (s *Slots) Held(ctx context.Context, tenantID, machineID string) (*model.BranchDevice, error) {
	active, err := s.store.ActiveBranchDevicesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	for i := len(active) - 1; i >= 0; i-- { // the newest, if it is just moving
		if active[i].MachineID == machineID {
			return &active[i], nil
		}
	}
	return nil, nil
}

func (s *Slots) insert(ctx context.Context, tenantID string, p pool, slot int, pc PC) (*model.BranchDevice, error) {
	at := now().Truncate(time.Millisecond) // what Mongo stores
	d := &model.BranchDevice{
		ID: idgen.New("bdv"), TenantID: tenantID, BranchID: p.branchID, SlotKey: p.key(slot),
		MachineID: pc.MachineID, MachineName: pc.MachineName, OS: pc.OS,
		Status: model.DeviceActive, BoundAt: at, LastSeenAt: at,
	}
	err := s.store.InsertBranchDevice(ctx, d)
	if mongostore.IsDuplicateKey(err) {
		return nil, errRaced // the slot was taken, or this PC was bound twice at once
	}
	return d, err
}

// confirm reports whether the slot number d was just given still exists. If an
// admin is lowering the count at this moment, it also makes them count again.
func (s *Slots) confirm(ctx context.Context, p pool, d model.BranchDevice, slot int) (bool, error) {
	ok, err := s.store.ConfirmSlot(ctx, d.TenantID, p.branchID, slot)
	if ok || err != nil || p.branchID != "" {
		return ok, err
	}
	// The pending slots may have become a branch meanwhile.
	if _, p, err = s.pool(ctx, d.TenantID, ""); err != nil || p.branchID == "" {
		return false, err
	}
	return s.store.ConfirmSlot(ctx, d.TenantID, p.branchID, slot)
}

// settle places a waiting PC whose branch was claimed while it was being
// bound. Every other binding is returned as it is.
func (s *Slots) settle(ctx context.Context, d model.BranchDevice) (*model.BranchDevice, error) {
	if d.BranchID != "" {
		return &d, nil
	}
	_, p, err := s.pool(ctx, d.TenantID, "")
	if err != nil {
		return nil, err
	}
	if p.branchID == "" {
		return &d, nil // still waiting
	}
	if err := s.place(ctx, d, p.branchID); err != nil {
		return nil, err
	}
	d.BranchID = p.branchID
	return &d, nil
}

// dropOlder gives up the slots the same PC took before it took d. It leaves
// newer ones: if one PC asks for two branches at once, each call only drops
// what came before it, so they cannot drop each other's.
func (s *Slots) dropOlder(ctx context.Context, d model.BranchDevice, active []model.BranchDevice) error {
	for _, o := range active {
		older := o.BoundAt.Before(d.BoundAt) || (o.BoundAt.Equal(d.BoundAt) && o.ID < d.ID)
		if o.MachineID == d.MachineID && o.ID != d.ID && older {
			if _, err := s.store.FreeBranchDevice(ctx, o.ID, model.ReleasedByMove, now()); err != nil {
				return err
			}
		}
	}
	return nil
}

// trialAllowed reports whether the PC may use this tenant's free trial: it has
// not used one yet, or it used this one. Tenants that paid are not asked.
func (s *Slots) trialAllowed(ctx context.Context, t *model.Tenant, machineID string) (bool, error) {
	if Trial(*t.Entitlement, now()) == TrialNone {
		return true, nil
	}
	used, err := s.store.TrialOf(ctx, machineID)
	if errors.Is(err, mongostore.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	// Records of the old system name no tenant. There, an account had one
	// trial, so the same account means the same trial.
	return used.TenantID == t.ID || (used.TenantID == "" && used.AccountID == t.AccountID), nil
}

// recordTrial writes down that the PC uses this tenant's trial, and reports
// whether that record stands. The first tenant to record a PC keeps it. It runs
// after the slot is taken, so a PC that got no slot keeps its trial.
func (s *Slots) recordTrial(ctx context.Context, t *model.Tenant, machineID string) (bool, error) {
	if Trial(*t.Entitlement, now()) == TrialNone {
		return true, nil
	}
	if err := s.store.RecordTrial(ctx, &model.TrialLedger{
		MachineID: machineID, AccountID: t.AccountID, TenantID: t.ID, UsedAt: now(),
	}); err != nil {
		return false, err
	}
	return s.trialAllowed(ctx, t, machineID)
}

// Release frees the slot d holds. A PC may do that a few times per slot and
// month; an admin always may. Releasing twice is harmless.
func (s *Slots) Release(ctx context.Context, d model.BranchDevice, by model.ReleasedBy) error {
	if d.Status != model.DeviceActive {
		return nil
	}
	if by == model.ReleasedByApp && d.SlotKey != "" {
		at := now()
		releases, err := s.store.AppReleasesOfSlot(ctx, d.SlotKey, at.Add(-releaseWindow))
		if err != nil {
			return err
		}
		if !CanRelease(releases, at) {
			return &ReleaseLimitError{RetryAt: releases[len(releases)-releaseLimit].Add(releaseWindow)}
		}
	}
	_, err := s.store.FreeBranchDevice(ctx, d.ID, by, now())
	return err
}

// --- pools ---

// pool is one series of numbered slots: a branch's, or the pending ones.
type pool struct {
	prefix   string
	branchID string // empty while the slots are pending
	slots    int
	first    bool // the pending slots, or the branch that took them
	inactive bool
	rev      int64 // see model.Branch.SlotRev
}

func (p pool) key(slot int) string { return p.prefix + strconv.Itoa(slot) }

// has reports whether d uses one of the pool's slots.
func (p pool) has(d model.BranchDevice) bool {
	return d.BranchID == p.branchID || (p.first && d.BranchID == "")
}

// number returns the slot d holds, or 0 if it has no usable number: it was
// bound before migration, or an admin lowered the count below it.
func (p pool) number(d model.BranchDevice) int {
	n, err := strconv.Atoi(strings.TrimPrefix(d.SlotKey, p.prefix))
	if err != nil || n > p.slots {
		return 0
	}
	return n
}

func (s *Slots) pool(ctx context.Context, tenantID, branchID string) (*model.Tenant, pool, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, pool{}, err
	}
	if t.Entitlement == nil {
		return nil, pool{}, ErrNotMigrated
	}
	if err := s.finishClaim(ctx, t); err != nil {
		return nil, pool{}, err
	}
	firstPrefix := tenantID + "/first/"
	if pending := t.Entitlement.PendingBranch; branchID == "" && pending != nil {
		return t, pool{prefix: firstPrefix, slots: pending.PCSlots, first: true, rev: pending.SlotRev}, nil
	}

	var b *model.Branch
	if branchID == "" {
		b, err = s.store.BranchFromPending(ctx, tenantID) // claimed by now
	} else {
		b, err = s.store.BranchByID(ctx, branchID)
	}
	if errors.Is(err, mongostore.ErrNotFound) || (err == nil && b.TenantID != tenantID) {
		return nil, pool{}, ErrUnknownBranch
	}
	if err != nil {
		return nil, pool{}, err
	}
	p := pool{prefix: b.ID + "/", branchID: b.ID, slots: b.Seats, first: b.FromPending, inactive: b.Status != model.BranchActive, rev: b.SlotRev}
	if b.FromPending {
		p.prefix = firstPrefix
	}
	return t, p, nil
}

// freeSlot returns the lowest free slot number. PCs without a usable number get
// one first: otherwise a number could look free while the pool is full.
func (s *Slots) freeSlot(ctx context.Context, p pool, active []model.BranchDevice) (int, error) {
	taken := make([]bool, p.slots+1)
	var unnumbered []model.BranchDevice
	used := 0
	for _, d := range active {
		if !p.has(d) {
			continue
		}
		used++
		if n := p.number(d); n > 0 {
			taken[n] = true
		} else {
			unnumbered = append(unnumbered, d)
		}
	}
	next := func() int {
		n := 1 + slices.Index(taken[1:], false)
		if n > 0 {
			taken[n] = true
		}
		return n
	}
	for _, d := range unnumbered {
		n := next()
		if n == 0 {
			break // more PCs than slots
		}
		ok, err := s.store.SetBranchDeviceSlot(ctx, d.ID, d.SlotKey, p.key(n))
		if mongostore.IsDuplicateKey(err) || (err == nil && !ok) {
			return 0, errRaced
		}
		if err != nil {
			return 0, err
		}
	}
	if used >= p.slots {
		return 0, ErrSlotLimit
	}
	return next(), nil
}
