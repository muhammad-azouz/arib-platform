package migrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/aribpos/license-api/internal/tenant"
)

var (
	// ErrChanged means the client would get something else than the dry run said.
	ErrChanged = errors.New("the plan changed since the dry run; make a new one")
	// ErrBlocked means somebody has to decide first.
	ErrBlocked = errors.New("needs a decision; see the dry run")
	// ErrAlready means there is nothing to do.
	ErrAlready = errors.New("already on the new system")
	// ErrNotMigrated means the tenant did not come from the old system, or went
	// back to it.
	ErrNotMigrated = errors.New("not migrated, so there is nothing to roll back")
	// ErrBusy means the tenant changed at this very moment.
	ErrBusy = errors.New("the tenant is changing right now; try again")
)

// LossError lists what a rollback would take from the client.
type LossError struct{ Losses []string }

func (e *LossError) Error() string { return "a rollback loses what happened since the migration" }

// Migrator carries plans out.
//
// Production Mongo is a single node without transactions, and desktops keep
// calling while this runs. So a tenant changes systems in one single write
// (Entitlement, or the whole tenant if it had none), and:
//   - everything before it means nothing to the old system. A stop there leaves
//     the tenant on the old system;
//   - everything after it is only tidying up. A stop there leaves the tenant on
//     the new system with at least the slots it needs.
//
// Running it again continues from either place.
type Migrator struct {
	Store *mongostore.Store
	By    string // who runs it, for the audit log
	// Settle is how long to wait after the switch for requests that began before
	// it, before looking for what they wrote.
	Settle time.Duration

	// OnWrite runs after every write, and before the switch. Tests stop there, or
	// let a desktop call.
	OnWrite func(what string) error
}

// state is how far a migration got.
type state string

const (
	stateStarted     state = "started" // or switched: Tenant.Entitlement tells
	stateDone        state = "done"
	stateRollingBack state = "rolling_back"
	stateRolledBack  state = "rolled_back"
)

// record is what a migration did, to finish it or to take it back.
type record struct {
	TenantID    string             `bson:"_id"`
	AccountID   string             `bson:"account_id"`
	State       state              `bson:"state"`
	By          string             `bson:"by"`
	StartedAt   time.Time          `bson:"started_at"`
	UpdatedAt   time.Time          `bson:"updated_at"`
	Created     bool               `bson:"created"` // the tenant did not exist
	Branches    []recordBranch     `bson:"branches"`
	Machines    []string           `bson:"machines"`
	Bills       []string           `bson:"bills"`
	Entitlement *model.Entitlement `bson:"entitlement"` // as it was given
}

type recordBranch struct {
	ID string `bson:"id"`
	// Before are the seats of the old system. Neutral are Before plus the PCs
	// that got a binding, so that for the old system nothing is fuller than it was.
	Before  int `bson:"before"`
	Neutral int `bson:"neutral"`
	Slots   int `bson:"slots"` // what the plan gives
	// New marks a branch from after the migration, found by a rollback.
	New bool `bson:"new,omitempty"`
}

func (r *record) branch(id string) *recordBranch {
	for i := range r.Branches {
		if r.Branches[i].ID == id {
			return &r.Branches[i]
		}
	}
	return nil
}

func (m *Migrator) wrote(what string) error {
	if m.OnWrite == nil {
		return nil
	}
	return m.OnWrite(what)
}

// write runs one write and then the test hook.
func (m *Migrator) write(what string, do func() error) error {
	if err := do(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return m.wrote(what)
}

// now has the precision Mongo stores.
func (m *Migrator) now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

// Migrate moves one client that the dry run planned. The warnings are things to
// look at by hand; the client is migrated all the same.
func (m *Migrator) Migrate(ctx context.Context, planned PlannedClient, decisions Decisions) (warnings []string, err error) {
	rec, err := m.record(ctx, planned.TenantID)
	if err != nil {
		return nil, err
	}
	snap, err := ReadAccount(ctx, m.Store, planned.AccountID)
	if err != nil {
		return nil, err
	}
	for _, t := range snap.Tenants {
		if t.Entitlement == nil {
			continue
		}
		if t.ID != planned.TenantID || rec == nil || rec.State != stateStarted {
			return nil, ErrAlready
		}
		return m.finish(ctx, rec, decisions)
	}
	plan, err := BuildAccount(snap, decisions, m.now())
	if err != nil {
		return nil, err
	}
	if plan.Fingerprint() != planned.Fingerprint || plan.TenantID != planned.TenantID {
		return nil, ErrChanged
	}
	if plan.Blocked() {
		return nil, ErrBlocked
	}
	if rec, err = m.prepare(ctx, snap, plan, rec); err != nil {
		return nil, err
	}

	// The old system went on working meanwhile. Look once more before the switch.
	if snap, err = ReadAccount(ctx, m.Store, planned.AccountID); err != nil {
		return nil, err
	}
	again, err := BuildAccount(snap, decisions, m.now())
	if err != nil {
		return nil, err
	}
	if again.Fingerprint() != planned.Fingerprint {
		return nil, ErrChanged
	}
	if err := m.wrote("checked again"); err != nil {
		return nil, err
	}
	if err := m.switchOver(ctx, plan, rec.Entitlement); err != nil {
		return nil, err
	}
	return m.finish(ctx, rec, decisions)
}

func (m *Migrator) record(ctx context.Context, tenantID string) (*record, error) {
	var rec record
	err := m.Store.LoadMigration(ctx, tenantID, &rec)
	if errors.Is(err, mongostore.ErrNotFound) {
		return nil, nil
	}
	return &rec, err
}

func (m *Migrator) save(ctx context.Context, rec *record, s state) error {
	return m.write("record "+string(s), func() error {
		rec.State, rec.UpdatedAt = s, m.now()
		return m.Store.SaveMigration(ctx, rec.TenantID, rec)
	})
}

// prepare writes everything the new system needs and the old one ignores.
func (m *Migrator) prepare(ctx context.Context, snap *Snapshot, p *Plan, old *record) (*record, error) {
	at := m.now()
	rec := &record{TenantID: p.TenantID, AccountID: p.AccountID, By: m.By, StartedAt: at,
		Created: p.NewTenant || (old != nil && old.Created), Machines: p.machines(), Entitlement: p.Entitlement(at)}
	for _, b := range p.Bills {
		rec.Bills = append(rec.Bills, b.ID)
	}
	isCopy := map[string]bool{}
	for _, d := range snap.BranchDevices {
		isCopy[d.ID] = d.FromLicense
	}
	for _, b := range p.Branches {
		rb := recordBranch{ID: b.ID, Before: b.SeatsBefore, Slots: b.Slots}
		if old != nil {
			// The seats may still be the ones an earlier run set.
			if o := old.branch(b.ID); o != nil && o.Neutral == b.SeatsBefore {
				rb.Before = o.Before
			}
		}
		rb.Neutral = rb.Before
		for _, pc := range p.PCs {
			if pc.BranchID == b.ID && (pc.BindingID == "" || isCopy[pc.BindingID]) {
				rb.Neutral++
			}
		}
		rec.Branches = append(rec.Branches, rb)
	}
	if err := m.save(ctx, rec, stateStarted); err != nil {
		return nil, err
	}
	for _, b := range p.Branches {
		to := rec.branch(b.ID).Neutral
		if to == b.SeatsBefore {
			continue
		}
		if err := m.write("seats of "+b.ID, func() error {
			ok, err := m.Store.SwapBranchSeats(ctx, b.ID, b.SeatsBefore, to, m.now())
			if err == nil && !ok {
				return ErrBusy
			}
			return err
		}); err != nil {
			return nil, err
		}
	}
	for _, pc := range p.PCs {
		if pc.BindingID != "" {
			continue
		}
		if err := m.addPC(ctx, p.TenantID, pc); err != nil {
			return nil, err
		}
	}
	// Copies from an earlier run that are wrong by now: the PC was released on
	// the old system, or placed in another branch.
	for _, d := range snap.BranchDevices {
		if !d.FromLicense || d.Status != model.DeviceActive || slices.ContainsFunc(p.PCs, func(pc PC) bool { return pc.BindingID == d.ID }) {
			continue
		}
		if err := m.write("free old copy "+d.ID, func() error {
			_, err := m.Store.FreeBranchDevice(ctx, d.ID, model.ReleasedByMove, m.now())
			return err
		}); err != nil {
			return nil, err
		}
	}
	for _, b := range p.Bills {
		if err := m.copyBill(ctx, b); err != nil {
			return nil, err
		}
	}
	if p.NewTenant {
		if err := m.write("owner", func() error {
			_, err := m.Store.InsertMemberIfAbsent(ctx, &model.TenantMember{
				ID: idgen.New("mem"), TenantID: p.TenantID, AccountID: p.AccountID, Role: model.RoleOwner, CreatedAt: at,
			})
			return err
		}); err != nil {
			return nil, err
		}
	}
	return rec, nil
}

// addPC gives a PC that has only a license a binding too.
func (m *Migrator) addPC(ctx context.Context, tenantID string, pc PC) error {
	return m.write("PC "+pc.MachineID, func() error {
		err := m.Store.InsertBranchDevice(ctx, &model.BranchDevice{
			ID: idgen.New("bdv"), TenantID: tenantID, BranchID: pc.BranchID, MachineID: pc.MachineID, MachineName: pc.MachineName, OS: pc.OS,
			Status: model.DeviceActive, BoundAt: pc.BoundAt, LastSeenAt: pc.LastSeenAt, FromLicense: true,
		})
		if mongostore.IsDuplicateKey(err) {
			return nil // it linked its branch at this moment, or a second run did this
		}
		return err
	})
}

// copyBill shows a bill as an invoice. Its effect is in the entitlement, so the
// invoice counts as applied from the start.
func (m *Migrator) copyBill(ctx context.Context, b model.Bill) error {
	id := "inv_" + strings.TrimPrefix(b.ID, "bil_")
	status, notes, paidAt := model.InvoicePaid, b.Notes, &b.CreatedAt
	if b.Status == model.BillVoid {
		status, paidAt = model.InvoiceCancelled, nil
		notes = strings.TrimSpace("Voided: " + b.VoidReason + "\n" + b.Notes)
	}
	have, err := m.Store.InvoiceByID(ctx, id)
	if err != nil && !errors.Is(err, mongostore.ErrNotFound) {
		return err
	}
	if err == nil {
		if have.Status == status {
			return nil
		}
		return m.write("invoice of "+b.ID, func() error { return m.Store.SetOldBillStatus(ctx, id, status, notes, m.now()) })
	}
	at := m.now()
	inv := &model.Invoice{
		ID: id, TenantID: b.TenantID, Total: b.Amount, Currency: b.Currency, Status: status, Notes: notes,
		Lines:     []model.InvoiceLine{{Code: model.ItemOldBill, Qty: 1, UnitAmount: b.Amount, PeriodStart: &b.StartsAt, PeriodEnd: &b.EndsAt}},
		CreatedBy: b.CreatedBy, Source: model.InvoiceFromBill, ExternalRef: b.ID,
		PaidAt: paidAt, AppliedAt: &at, CreatedAt: b.CreatedAt, UpdatedAt: at,
	}
	return m.write("invoice of "+b.ID, func() error {
		err := m.Store.InsertInvoice(ctx, inv)
		if mongostore.IsDuplicateKey(err) {
			return nil
		}
		return err
	})
}

// switchOver is the one write that changes systems.
func (m *Migrator) switchOver(ctx context.Context, p *Plan, e *model.Entitlement) error {
	return m.write("SWITCH", func() error {
		at := m.now()
		if !p.NewTenant {
			ok, err := m.Store.GiveEntitlement(ctx, p.TenantID, e, at)
			if err == nil && !ok {
				return ErrBusy
			}
			return err
		}
		err := m.Store.InsertTenant(ctx, &model.Tenant{
			ID: p.TenantID, AccountID: p.AccountID, Name: tenant.PlaceholderName, NamePlaceholder: true, OnePerAccount: true,
			Status: model.TenantActive, Entitlement: e, CreatedAt: at, UpdatedAt: at,
		})
		if mongostore.IsDuplicateKey(err) {
			return ErrBusy
		}
		return err
	})
}

// finish takes over what the old system wrote at the last moment, and sets the
// slots of the plan.
func (m *Migrator) finish(ctx context.Context, rec *record, decisions Decisions) (warnings []string, err error) {
	if m.Settle > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(m.Settle):
		}
	}
	if warnings, err = m.takeLate(ctx, rec, decisions); err != nil {
		return nil, err
	}
	for i := range rec.Branches {
		if err := m.settleSeats(ctx, rec, &rec.Branches[i]); err != nil {
			return nil, err
		}
	}
	if err := m.save(ctx, rec, stateDone); err != nil {
		return nil, err
	}
	m.audit(ctx, "tenant.migrate", rec, map[string]any{"account_id": rec.AccountID, "pcs": len(rec.Machines), "bills": len(rec.Bills), "warnings": warnings})
	return warnings, nil
}

// takeLate looks for what a request that began before the switch wrote to the
// old system after the last check.
func (m *Migrator) takeLate(ctx context.Context, rec *record, decisions Decisions) (warnings []string, err error) {
	snap, err := ReadAccount(ctx, m.Store, rec.AccountID)
	if err != nil {
		return nil, err
	}
	warn := func(format string, a ...any) { warnings = append(warnings, fmt.Sprintf(format, a...)) }
	p, err := BuildAccount(snap, decisions, rec.Entitlement.MigratedAt.Add(-time.Millisecond))
	if err != nil {
		return nil, err
	}
	if len(snap.Tenants) > 1 && rec.Created {
		warn("the client created a second tenant at the moment of the switch; roll back and make a new dry run")
	}

	// PCs. The client may already have released one on the new system, so only
	// machines the plan did not know are new.
	released := map[string]bool{}
	for _, d := range snap.Devices {
		if d.ReleasedAt != nil && !d.ReleasedAt.Before(rec.StartedAt) {
			released[d.MachineID] = true
		}
	}
	for _, d := range snap.BranchDevices {
		_, still := slices.BinarySearch(p.machines(), d.MachineID)
		if d.FromLicense && d.Status == model.DeviceActive && released[d.MachineID] && !still {
			if err := m.write("free "+d.ID, func() error {
				_, err := m.Store.FreeBranchDevice(ctx, d.ID, model.ReleasedByApp, m.now())
				return err
			}); err != nil {
				return nil, err
			}
		}
	}
	for _, pc := range p.PCs {
		if pc.BindingID != "" || slices.Contains(rec.Machines, pc.MachineID) {
			continue
		}
		if pc.BranchID == "" && len(p.Branches) > 0 {
			pc.BranchID = p.Branches[0].ID // as the server does for an old desktop
			warn("PC %s signed in at the moment of the switch; it was put in branch %q", pcName(pc.MachineName, pc.MachineID), p.Branches[0].Name)
		}
		if err := m.addPC(ctx, rec.TenantID, pc); err != nil {
			return nil, err
		}
	}
	if err := m.coverPending(ctx, rec.TenantID); err != nil {
		return nil, err
	}

	// Bills and updates.
	for _, b := range p.Bills {
		if err := m.copyBill(ctx, b); err != nil {
			return nil, err
		}
	}
	if !sameCloud(p.Cloud, rec.Entitlement.Cloud) {
		if err := m.write("cloud", func() error {
			ok, err := m.Store.ReplaceCloud(ctx, rec.TenantID, rec.Entitlement.Cloud, p.Cloud, m.now())
			if err == nil && !ok {
				t, err := m.Store.TenantByID(ctx, rec.TenantID)
				if err == nil && !sameCloud(t.Entitlement.Cloud, p.Cloud) {
					warn("a bill was changed at the moment of the switch, and cloud was changed after it; check the end date by hand")
				}
				return err
			}
			return err
		}); err != nil {
			return nil, err
		}
	}
	if p.LatestUpdates.After(rec.Entitlement.UpdatesUntil) {
		if err := m.write("updates", func() error {
			return m.Store.ApplyUpdates(ctx, rec.TenantID, marker(rec), p.LatestUpdates, m.now())
		}); err != nil {
			return nil, err
		}
	}
	for _, i := range p.Blockers {
		warn("changed at the moment of the switch: %s", i.Text)
	}
	return warnings, nil
}

func sameCloud(a, b *model.CloudSubscription) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Interval == b.Interval && a.PaidUntil.Equal(b.PaidUntil)
}

// marker names this migration among the changes applied to a document.
func marker(rec *record) string {
	return fmt.Sprintf("migrated:%d", rec.Entitlement.MigratedAt.UnixMilli())
}

// coverPending makes sure there are as many pending slots as PCs waiting.
func (m *Migrator) coverPending(ctx context.Context, tenantID string) error {
	for range 20 {
		t, err := m.Store.TenantByID(ctx, tenantID)
		if err != nil || t.Entitlement.PendingBranch == nil {
			return err
		}
		waiting, err := m.active(ctx, tenantID, "")
		if err != nil {
			return err
		}
		pending := t.Entitlement.PendingBranch
		if waiting <= pending.PCSlots {
			return nil
		}
		ok, err := m.Store.ChangePendingSlots(ctx, tenantID, mongostore.SlotEdit{From: pending.PCSlots, To: waiting, Rev: pending.SlotRev, At: m.now()})
		if err != nil {
			return err
		}
		if ok {
			return m.wrote("pending slots")
		}
	}
	return ErrBusy
}

// settleSeats changes a branch from the neutral seats to the slots of the plan,
// and never below the PCs it has. What was bought meanwhile comes on top.
func (m *Migrator) settleSeats(ctx context.Context, rec *record, rb *recordBranch) error {
	for range 20 {
		b, err := m.Store.BranchByID(ctx, rb.ID)
		if err != nil {
			return err
		}
		if slices.Contains(b.AppliedLines, marker(rec)) {
			return nil
		}
		active, err := m.active(ctx, rec.TenantID, rb.ID)
		if err != nil {
			return err
		}
		take := min(rb.Neutral-rb.Slots, b.Seats-active)
		err = m.Store.TakeSeatsOnce(ctx, b, marker(rec), take, m.now())
		if err == nil {
			rb.Slots = rb.Neutral - take
			return m.wrote("slots of " + rb.ID)
		}
		if !errors.Is(err, mongostore.ErrNotFound) {
			return err
		}
	}
	return ErrBusy
}

func (m *Migrator) active(ctx context.Context, tenantID, branchID string) (int, error) {
	all, err := m.Store.ActiveBranchDevicesByTenant(ctx, tenantID)
	n := 0
	for _, d := range all {
		if d.BranchID == branchID {
			n++
		}
	}
	return n, err
}

// Rollback puts a tenant back on the old system. Its License, Device and Bill
// documents were never changed, so the old system goes on from where it was;
// what happened since is lost, and with acceptLoss false that is an error that
// lists it.
func (m *Migrator) Rollback(ctx context.Context, tenantID string, acceptLoss bool) (losses []string, err error) {
	rec, err := m.record(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, ErrNotMigrated
	}
	if err := entitlement.NewSlots(m.Store).FinishClaim(ctx, tenantID); err != nil {
		return nil, err
	}
	t, err := m.Store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if t.Entitlement == nil {
		if rec.State != stateRollingBack {
			return nil, ErrNotMigrated
		}
		return nil, m.endRollback(ctx, rec)
	}
	if losses, err = m.losses(ctx, rec, t); err != nil {
		return nil, err
	}
	if len(losses) > 0 && !acceptLoss {
		return losses, &LossError{losses}
	}

	// The old system counts every binding against the seats, also those that are
	// not its own. Give it as much room as it had.
	branches, err := m.Store.BranchesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	bound, err := m.Store.ActiveBranchDevicesByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	next := *rec
	next.Branches = nil
	for _, b := range branches {
		rb := recordBranch{ID: b.ID, Before: b.Seats, Slots: b.Seats}
		added := 0
		for _, d := range bound {
			if d.BranchID == b.ID && (d.FromLicense || !d.BoundAt.Before(*t.Entitlement.MigratedAt)) {
				added++
			}
		}
		if o := rec.branch(b.ID); o != nil && !o.New {
			rb.Before, rb.Slots = o.Before, o.Slots
		} else {
			rb.New, added = true, 0 // newer than the migration
		}
		rb.Neutral = rb.Before + added
		next.Branches = append(next.Branches, rb)
	}
	if err := m.save(ctx, &next, stateRollingBack); err != nil {
		return nil, err
	}
	for _, b := range branches {
		if to := next.branch(b.ID).Neutral; to > b.Seats {
			if err := m.write("seats of "+b.ID, func() error { return m.Store.SetBranchSeats(ctx, b.ID, to, m.now()) }); err != nil {
				return nil, err
			}
		}
	}
	if err := m.write("SWITCH BACK", func() error {
		ok, err := m.Store.TakeEntitlement(ctx, t, m.now())
		if err == nil && !ok {
			return ErrBusy
		}
		return err
	}); err != nil {
		return nil, err
	}
	return losses, m.endRollback(ctx, &next)
}

func (m *Migrator) endRollback(ctx context.Context, rec *record) error {
	for _, rb := range rec.Branches {
		b, err := m.Store.BranchByID(ctx, rb.ID)
		if err != nil {
			return err
		}
		if b.Seats == rb.Neutral {
			continue
		}
		if err := m.write("seats of "+rb.ID, func() error { return m.Store.SetBranchSeats(ctx, rb.ID, rb.Neutral, m.now()) }); err != nil {
			return err
		}
	}
	if err := m.save(ctx, rec, stateRolledBack); err != nil {
		return err
	}
	m.audit(ctx, "tenant.migrate_rollback", rec, nil)
	return nil
}

// losses says in words what the client has now and will not have on the old
// system.
func (m *Migrator) losses(ctx context.Context, rec *record, t *model.Tenant) (out []string, err error) {
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	invoices, err := m.Store.InvoicesByTenant(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	for _, inv := range slices.Backward(invoices) {
		if inv.Source == model.InvoiceFromBill || inv.Status == model.InvoiceCancelled {
			continue
		}
		var what []string
		for _, l := range inv.Lines {
			what = append(what, fmt.Sprintf("%d x %s", l.Qty, l.Code))
		}
		text := fmt.Sprintf("invoice %d (%s, %d.%02d %s)", inv.Number, strings.Join(what, ", "), inv.Total/100, inv.Total%100, inv.Currency)
		if inv.Status == model.InvoicePaid {
			add("%s was paid; the old system does not know it, so the client loses what it bought", text)
		} else {
			add("%s is waiting and cannot be paid while the client is on the old system", text)
		}
	}

	bound, err := m.Store.ActiveBranchDevicesByTenant(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	devices, err := m.Store.DevicesByAccount(ctx, rec.AccountID)
	if err != nil {
		return nil, err
	}
	now := map[string]bool{}
	for _, d := range bound {
		now[d.MachineID] = true
		if !slices.Contains(rec.Machines, d.MachineID) && !slices.ContainsFunc(devices, func(o model.Device) bool {
			return o.MachineID == d.MachineID && o.Status == model.DeviceActive
		}) {
			add("PC %s was activated after the migration; it has no license on the old system and stops at its next check, unless a license is free", pcName(d.MachineName, d.MachineID))
		}
	}
	for _, d := range devices {
		if d.Status == model.DeviceActive && slices.Contains(rec.Machines, d.MachineID) && !now[d.MachineID] {
			now[d.MachineID] = true // once
			add("PC %s was released after the migration; the old system still counts it, so its license is not free for another PC", pcName(d.MachineName, d.MachineID))
		}
	}

	branches, err := m.Store.BranchesByTenant(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	for _, b := range branches {
		o := rec.branch(b.ID)
		if o == nil || o.New {
			continue // it stays as it is
		}
		// A migration that stopped before its end, and a rollback that did, leave
		// the neutral number. Nobody gave the client those.
		settled := rec.State != stateStarted || slices.Contains(b.AppliedLines, marker(rec))
		if b.Seats != o.Slots && settled && !(rec.State == stateRollingBack && b.Seats == o.Neutral) {
			add("branch %q went from %d to %d PC slots; it goes back to the old number", b.Name, o.Slots, b.Seats)
		}
		if n := entitlement.AribLinkSlots(b); n != 1 {
			add("branch %q went from 1 to %d AribLink slots; the old system counts them by license", b.Name, n)
		}
	}
	if a, b := rec.Entitlement.PendingBranch, t.Entitlement.PendingBranch; a != nil && b != nil {
		if a.PCSlots != b.PCSlots {
			add("the first branch went from %d to %d PC slots; the old system has one per license", a.PCSlots, b.PCSlots)
		}
		if a.AribLinkSlots != b.AribLinkSlots {
			add("the first branch went from %d to %d AribLink slots; the old system counts them by license", a.AribLinkSlots, b.AribLinkSlots)
		}
	}

	was, is := rec.Entitlement, t.Entitlement
	if !slices.Equal(was.Modules, is.Modules) {
		add("the modules changed from %s to %s", strings.Join(was.Modules, ", "), strings.Join(is.Modules, ", "))
	}
	if !was.UpdatesUntil.Equal(is.UpdatesUntil) {
		add("updates were moved from %s to %s", day(was.UpdatesUntil), day(is.UpdatesUntil))
	}
	switch {
	case was.TrialEndsAt == nil:
	case is.TrialEndsAt == nil:
		add("the client paid and left the trial; on the old system it is a trial again, until %s", day(*was.TrialEndsAt))
	case !was.TrialEndsAt.Equal(*is.TrialEndsAt):
		add("the trial was moved from %s to %s", day(*was.TrialEndsAt), day(*is.TrialEndsAt))
	}
	if is.GrantedVersion != "" {
		add("version %s was granted; the old system has no such grant", is.GrantedVersion)
	}
	if !sameCloud(was.Cloud, is.Cloud) {
		add("cloud changed; it goes back to %s", cloudText(was.Cloud))
	}
	if d := t.CloudData; d != nil && d.DeletingAt != nil && is.MigratedAt != nil && d.DeletingAt.After(*is.MigratedAt) {
		add("the central data was deleted on %s; a rollback does not bring it back", day(*d.DeletingAt))
	}
	return out, nil
}

func cloudText(c *model.CloudSubscription) string {
	if c == nil {
		return "no cloud"
	}
	return "ending on " + day(c.PaidUntil)
}

func (m *Migrator) audit(ctx context.Context, action string, rec *record, meta map[string]any) {
	_ = m.Store.InsertAudit(ctx, &model.AuditLog{ID: idgen.New("aud"), Actor: m.By, Action: action, Target: rec.TenantID, Meta: meta, CreatedAt: m.now()})
}
