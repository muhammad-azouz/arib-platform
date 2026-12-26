package entitlement

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const trialLength = 7 * 24 * time.Hour

var by = By{Actor: "admin@arib.test", Reason: "asked by phone"}

func testAdmin(s AdminStore) *Admin {
	return NewAdmin(s, trialLength, func(v string) bool {
		return slices.Contains([]string{"2.9.0", "2.10.0", "2.11.0", "nightly"}, v)
	})
}

// freshAdmin leaves the trial tenant without audit records or invoices.
func freshAdmin(t *testing.T, s *mongostore.Store, ctx context.Context, pendingSlots int) {
	t.Helper()
	resetTrial(t, s, ctx, pendingSlots)
	for _, err := range []error{s.Audit.Drop(ctx), s.Invoices.Drop(ctx)} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// audits returns the audit records, oldest first, and checks that each one
// says who, why and for which tenant.
func audits(t *testing.T, s *mongostore.Store, ctx context.Context) []model.AuditLog {
	t.Helper()
	cur, err := s.Audit.Find(ctx, bson.D{})
	if err != nil {
		t.Fatal(err)
	}
	var out []model.AuditLog
	if err := cur.All(ctx, &out); err != nil {
		t.Fatal(err)
	}
	for _, a := range out {
		if a.Actor != by.Actor || a.Meta["reason"] != by.Reason || a.Meta["tenant_id"] != trialTenant {
			t.Errorf("audit = %+v", a)
		}
	}
	return out
}

func oneAudit(t *testing.T, s *mongostore.Store, ctx context.Context, action string, meta map[string]any) {
	t.Helper()
	all := audits(t, s, ctx)
	if len(all) != 1 || all[0].Action != action {
		t.Fatalf("audits = %+v, want one %s", all, action)
	}
	for k, want := range meta {
		if got := all[0].Meta[k]; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: %s = %v, want %v", action, k, got, want)
		}
	}
}

func pcSlots(t *testing.T, s *mongostore.Store, ctx context.Context, branchID string) int {
	t.Helper()
	if branchID == "" {
		return tenantNow(t, s, ctx).Entitlement.PendingBranch.PCSlots
	}
	b, err := s.BranchByID(ctx, branchID)
	if err != nil {
		t.Fatal(err)
	}
	return b.Seats
}

func tenantNow(t *testing.T, s *mongostore.Store, ctx context.Context) *model.Tenant {
	t.Helper()
	tn, err := s.TenantByID(ctx, trialTenant)
	if err != nil {
		t.Fatal(err)
	}
	return tn
}

func TestSetSlots(t *testing.T) {
	s, ctx := testStore(t)
	a := testAdmin(s)
	for _, branch := range []string{"", firstBranch} {
		t.Run("branch "+branch, func(t *testing.T) {
			freshAdmin(t, s, ctx, 2)
			if branch != "" {
				addBranch(t, s, ctx, branch, 2)
			}
			set := func(kind SlotKind, from, to int) error {
				return a.SetSlots(ctx, by, trialTenant, SlotChange{BranchID: branch, Kind: kind, From: from, To: to})
			}
			if err := set(SlotPC, 2, 4); err != nil {
				t.Fatal(err)
			}
			if n := pcSlots(t, s, ctx, branch); n != 4 {
				t.Fatalf("slots = %d, want 4", n)
			}
			oneAudit(t, s, ctx, "entitlement.set_slots", map[string]any{"branch_id": branch, "kind": "pc", "old": 4 - 2, "new": 4})

			// The admin looked at an old number: a paid slot arrived since.
			if err := set(SlotPC, 2, 3); !errors.Is(err, ErrSlotsChanged) {
				t.Errorf("stale number: %v", err)
			}
			for _, to := range []int{0, -1, maxSlots + 1, 4} {
				if err := set(SlotPC, 4, to); !errors.Is(err, ErrInvalidSlots) {
					t.Errorf("to %d: %v", to, err)
				}
			}
			for _, m := range []string{"m1", "m2"} {
				if _, err := NewSlots(s).Take(ctx, trialTenant, branch, pc(m)); err != nil {
					t.Fatal(err)
				}
			}
			var inUse *SlotsInUseError
			if err := set(SlotPC, 4, 1); !errors.As(err, &inUse) || inUse.InUse != 2 {
				t.Errorf("below the PCs in use: %v", err)
			}
			if err := set(SlotPC, 4, 2); err != nil {
				t.Errorf("down to the PCs in use: %v", err)
			}
			if n := pcSlots(t, s, ctx, branch); n != 2 {
				t.Errorf("slots = %d, want 2", n)
			}

			// A branch saved before AribLink was counted has the default of one.
			if err := set(SlotAribLink, 1, 3); err != nil {
				t.Fatal(err)
			}
			if err := set(SlotAribLink, 1, 2); !errors.Is(err, ErrSlotsChanged) {
				t.Errorf("stale AribLink number: %v", err)
			}
			if err := set(SlotAribLink, 3, 1); err != nil {
				t.Error(err)
			}
			if n := len(audits(t, s, ctx)); n != 4 {
				t.Errorf("%d audit records, want one per change", n)
			}
		})
	}
}

func TestSetSlots_Refused(t *testing.T) {
	s, ctx := testStore(t)
	a := testAdmin(s)
	freshAdmin(t, s, ctx, 1)
	addBranch(t, s, ctx, firstBranch, 1)
	if err := s.UpsertBranch(ctx, &model.Branch{ID: otherBranch, TenantID: "tnt_other", Seats: 1, Status: model.BranchActive}); err != nil {
		t.Fatal(err)
	}
	up := SlotChange{BranchID: firstBranch, Kind: SlotPC, From: 1, To: 2}
	if err := a.SetSlots(ctx, By{Actor: "x", Reason: "  "}, trialTenant, up); !errors.Is(err, ErrReasonRequired) {
		t.Errorf("no reason: %v", err)
	}
	if err := a.SetSlots(ctx, by, "tnt_missing", up); !errors.Is(err, mongostore.ErrNotFound) {
		t.Errorf("missing tenant: %v", err)
	}
	up.BranchID = otherBranch
	if err := a.SetSlots(ctx, by, trialTenant, up); !errors.Is(err, ErrUnknownBranch) {
		t.Errorf("another tenant's branch: %v", err)
	}
	up.BranchID, up.Kind = firstBranch, "tablet"
	if err := a.SetSlots(ctx, by, trialTenant, up); !errors.Is(err, ErrInvalidSlots) {
		t.Errorf("unknown kind: %v", err)
	}
	up.Kind = SlotPC
	if _, err := s.Tenants.UpdateByID(ctx, trialTenant, bson.D{{Key: "$unset", Value: bson.D{{Key: "entitlement", Value: ""}}}}); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSlots(ctx, by, trialTenant, up); !errors.Is(err, ErrNotMigrated) {
		t.Errorf("old system: %v", err)
	}
	if n := pcSlots(t, s, ctx, firstBranch); n != 1 || len(audits(t, s, ctx)) != 0 {
		t.Errorf("a refusal changed something: %d slots", n)
	}
}

// A PC in a high number keeps its slot when the count goes down: it gets a
// number that still exists, so the next PC cannot take one too many.
func TestSetSlots_LoweringRenumbersPCs(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	freshAdmin(t, s, ctx, 1)
	addBranch(t, s, ctx, firstBranch, 3)
	var held []*model.BranchDevice
	for _, m := range []string{"m1", "m2", "m3"} {
		d, err := slots.Take(ctx, trialTenant, firstBranch, pc(m))
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, d)
	}
	for _, d := range held[:2] {
		if err := slots.Release(ctx, *d, model.ReleasedByAdmin); err != nil {
			t.Fatal(err)
		}
	}
	if err := testAdmin(s).SetSlots(ctx, by, trialTenant, SlotChange{BranchID: firstBranch, Kind: SlotPC, From: 3, To: 1}); err != nil {
		t.Fatal(err)
	}
	active := activeIn(t, s, ctx)
	if len(active) != 1 || active[0].ID != held[2].ID || active[0].SlotKey != firstBranch+"/1" {
		t.Fatalf("active = %+v, want m3 on slot 1", active)
	}
	if _, err := slots.Take(ctx, trialTenant, firstBranch, pc("m4")); !errors.Is(err, ErrSlotLimit) {
		t.Fatalf("second PC on one slot: %v", err)
	}
	if again, err := slots.Take(ctx, trialTenant, firstBranch, pc("m3")); err != nil || again.ID != held[2].ID {
		t.Fatalf("m3 lost its slot: %+v, %v", again, err)
	}
}

// hookStore runs something just before or after a PC is written.
type hookStore struct {
	*mongostore.Store
	before, after func()
}

func (s *hookStore) InsertBranchDevice(ctx context.Context, d *model.BranchDevice) error {
	if f := s.before; f != nil {
		s.before = nil
		f()
	}
	err := s.Store.InsertBranchDevice(ctx, d)
	if f := s.after; f != nil {
		s.after = nil
		f()
	}
	return err
}

// The slot is taken away between the moment a PC chose it and the moment it is
// written, and just after. In both cases one side wins and the other is told.
func TestSetSlots_WhileAPCIsBeingWritten(t *testing.T) {
	s, ctx := testStore(t)
	for _, branch := range []string{"", firstBranch} {
		for _, when := range []string{"before", "after"} {
			t.Run(when+" "+branch, func(t *testing.T) {
				freshAdmin(t, s, ctx, 2)
				if branch != "" {
					addBranch(t, s, ctx, branch, 2)
				}
				if _, err := NewSlots(s).Take(ctx, trialTenant, branch, pc("m1")); err != nil {
					t.Fatal(err)
				}
				var lowered error
				lower := func() {
					lowered = testAdmin(s).SetSlots(ctx, by, trialTenant, SlotChange{BranchID: branch, Kind: SlotPC, From: 2, To: 1})
				}
				h := &hookStore{Store: s}
				if when == "before" {
					h.before = lower
				} else {
					h.after = lower
				}
				_, taken := NewSlots(h).Take(ctx, trialTenant, branch, pc("m2"))
				if when == "before" && (lowered != nil || !errors.Is(taken, ErrSlotLimit)) {
					t.Errorf("lowered = %v, taken = %v; want the admin to win", lowered, taken)
				}
				if when == "after" && (!errors.As(lowered, new(*SlotsInUseError)) || taken != nil) {
					t.Errorf("lowered = %v, taken = %v; want the PC to win", lowered, taken)
				}
				if n, used := pcSlots(t, s, ctx, branch), len(activeIn(t, s, ctx)); used > n {
					t.Errorf("%d PCs on %d slots", used, n)
				}
			})
		}
	}
}

// lateStore runs something between the admin's count and the admin's write.
type lateStore struct {
	*mongostore.Store
	late func()
}

func (s *lateStore) run() {
	if f := s.late; f != nil {
		s.late = nil
		f()
	}
}
func (s *lateStore) ChangeBranchSlots(ctx context.Context, tenantID, branchID string, e mongostore.SlotEdit) (bool, error) {
	s.run()
	return s.Store.ChangeBranchSlots(ctx, tenantID, branchID, e)
}
func (s *lateStore) ChangePendingSlots(ctx context.Context, tenantID string, e mongostore.SlotEdit) (bool, error) {
	s.run()
	return s.Store.ChangePendingSlots(ctx, tenantID, e)
}

func TestSetSlots_PCActivatesAfterTheCount(t *testing.T) {
	s, ctx := testStore(t)
	for _, branch := range []string{"", firstBranch} {
		freshAdmin(t, s, ctx, 2)
		if branch != "" {
			addBranch(t, s, ctx, branch, 2)
		}
		if _, err := NewSlots(s).Take(ctx, trialTenant, branch, pc("m1")); err != nil {
			t.Fatal(err)
		}
		late := &lateStore{s, func() {
			if _, err := NewSlots(s).Take(ctx, trialTenant, branch, pc("m2")); err != nil {
				t.Error(err)
			}
		}}
		err := testAdmin(late).SetSlots(ctx, by, trialTenant, SlotChange{BranchID: branch, Kind: SlotPC, From: 2, To: 1})
		if !errors.As(err, new(*SlotsInUseError)) || pcSlots(t, s, ctx, branch) != 2 {
			t.Errorf("branch %q: %v, %d slots for 2 PCs", branch, err, pcSlots(t, s, ctx, branch))
		}
	}
}

func TestSetSlots_RacingPCs(t *testing.T) {
	s, ctx := testStore(t)
	for _, branch := range []string{"", firstBranch} {
		for round := range 40 {
			freshAdmin(t, s, ctx, 3)
			if branch != "" {
				addBranch(t, s, ctx, branch, 3)
			}
			if _, err := NewSlots(s).Take(ctx, trialTenant, branch, pc("m0")); err != nil {
				t.Fatal(err)
			}
			var lowered error
			taken := make([]error, 2)
			var wg sync.WaitGroup
			wg.Go(func() {
				lowered = testAdmin(s).SetSlots(ctx, by, trialTenant, SlotChange{BranchID: branch, Kind: SlotPC, From: 3, To: 2})
			})
			for i := range taken {
				wg.Go(func() { _, taken[i] = NewSlots(s).Take(ctx, trialTenant, branch, pc(fmt.Sprintf("n%d", i))) })
			}
			wg.Wait()
			got := 0
			for _, err := range taken {
				if err == nil {
					got++
				} else if !errors.Is(err, ErrSlotLimit) {
					t.Fatal(err)
				}
			}
			n, used := pcSlots(t, s, ctx, branch), len(activeIn(t, s, ctx))
			switch {
			case lowered == nil:
				if n != 2 || got != 1 || used != 2 {
					t.Fatalf("branch %q round %d: lowered, but %d slots, %d new PCs, %d in use", branch, round, n, got, used)
				}
			case errors.As(lowered, new(*SlotsInUseError)):
				if n != 3 || got != 2 || used != 3 {
					t.Fatalf("branch %q round %d: refused, but %d slots, %d new PCs, %d in use", branch, round, n, got, used)
				}
			default:
				t.Fatal(lowered)
			}
		}
	}
}

// Changing the pending slots while the first branch is being registered: the
// change lands on the slots or on the branch that took them, never nowhere.
func TestSetSlots_WhileTheBranchIsClaimed(t *testing.T) {
	s, ctx := testStore(t)
	for round := range 30 {
		freshAdmin(t, s, ctx, 2)
		var set error
		var wg sync.WaitGroup
		wg.Go(func() {
			set = testAdmin(s).SetSlots(ctx, by, trialTenant, SlotChange{Kind: SlotPC, From: 2, To: 5})
		})
		wg.Go(func() {
			if _, err := NewSlots(s).ClaimBranch(ctx, claimed(firstBranch)); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if n := pcSlots(t, s, ctx, firstBranch); set != nil || n != 5 {
			t.Fatalf("round %d: %v, branch has %d slots, want 5", round, set, n)
		}
	}
}

// A claim that stopped halfway owns the slots: the admin's change first
// finishes it and then changes the branch.
func TestSetSlots_FinishesAStoppedClaim(t *testing.T) {
	s, ctx := testStore(t)
	freshAdmin(t, s, ctx, 2)
	if _, err := NewSlots(&claimStopStore{s, 1}).ClaimBranch(ctx, claimed(firstBranch)); !errors.Is(err, errStopped) {
		t.Fatal(err)
	}
	if err := testAdmin(s).SetSlots(ctx, by, trialTenant, SlotChange{Kind: SlotPC, From: 2, To: 3}); err != nil {
		t.Fatal(err)
	}
	if n := pcSlots(t, s, ctx, firstBranch); n != 3 {
		t.Errorf("branch has %d slots, want 3", n)
	}
}

// An invoice adding slots at the same moment is never undone.
func TestSetSlots_RacingAnInvoice(t *testing.T) {
	s, ctx := testStore(t)
	for round := range 30 {
		freshAdmin(t, s, ctx, 1)
		addBranch(t, s, ctx, firstBranch, 2)
		var set error
		var wg sync.WaitGroup
		wg.Go(func() {
			set = testAdmin(s).SetSlots(ctx, by, trialTenant, SlotChange{BranchID: firstBranch, Kind: SlotPC, From: 2, To: 1})
		})
		wg.Go(func() {
			if err := s.ApplyBranchSlots(ctx, trialTenant, firstBranch, "inv:0", mongostore.BranchSlots{PC: 3}, time.Now()); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		want := 4 // lowered first, then three added
		if errors.Is(set, ErrSlotsChanged) {
			want = 5
		} else if set != nil {
			t.Fatal(set)
		}
		if n := pcSlots(t, s, ctx, firstBranch); n != want {
			t.Fatalf("round %d: %v, %d slots, want %d", round, set, n, want)
		}
	}
}

// --- moving a slot ---

// moveStopStore fails every write of a move after the first `writes`.
type moveStopStore struct {
	*mongostore.Store
	writes int
}

func (s *moveStopStore) write(f func() error) error {
	if s.writes == 0 {
		return errStopped
	}
	s.writes--
	return f()
}

func (s *moveStopStore) ChangeBranchSlots(ctx context.Context, tenantID, branchID string, e mongostore.SlotEdit) (ok bool, err error) {
	err = s.write(func() error { ok, err = s.Store.ChangeBranchSlots(ctx, tenantID, branchID, e); return err })
	return ok, err
}
func (s *moveStopStore) ApplyBranchSlots(ctx context.Context, tenantID, branchID, marker string, add mongostore.BranchSlots, at time.Time) error {
	return s.write(func() error { return s.Store.ApplyBranchSlots(ctx, tenantID, branchID, marker, add, at) })
}
func (s *moveStopStore) InsertAudit(ctx context.Context, l *model.AuditLog) error {
	return s.write(func() error { return s.Store.InsertAudit(ctx, l) })
}
func (s *moveStopStore) ClearSlotMove(ctx context.Context, branchID, moveID string, at time.Time) error {
	return s.write(func() error { return s.Store.ClearSlotMove(ctx, branchID, moveID, at) })
}

func aribLinks(t *testing.T, s *mongostore.Store, ctx context.Context, branchID string) int {
	t.Helper()
	b, err := s.BranchByID(ctx, branchID)
	if err != nil {
		t.Fatal(err)
	}
	return AribLinkSlots(*b)
}

func TestMoveSlot_FinishedAfterAStopAtEveryWrite(t *testing.T) {
	s, ctx := testStore(t)
	for _, kind := range []SlotKind{SlotPC, SlotAribLink} {
		count := pcSlots
		if kind == SlotAribLink {
			count = aribLinks
		}
		for _, finisher := range []string{"the same request", "someone reading the page", "another change"} {
			for stop := 0; ; stop++ {
				freshAdmin(t, s, ctx, 1)
				addBranch(t, s, ctx, firstBranch, 3)
				addBranch(t, s, ctx, otherBranch, 1)
				setBranch(t, s, ctx, firstBranch, bson.D{{Key: "ariblink_slots", Value: 3}})
				move := SlotMove{Kind: kind, FromBranch: firstBranch, ToBranch: otherBranch, FromSlots: 3}

				err := testAdmin(&moveStopStore{s, stop}).MoveSlot(ctx, by, trialTenant, move)
				if err == nil {
					if stop != 4 {
						t.Fatalf("a move took %d writes, want 4", stop)
					}
					break
				}
				if !errors.Is(err, errStopped) {
					t.Fatal(err)
				}
				a := testAdmin(s)
				moved := stop > 0
				switch finisher {
				case "the same request":
					err, moved = a.MoveSlot(ctx, by, trialTenant, move), true
				case "someone reading the page":
					_, err = a.View(ctx, trialTenant)
				case "another change":
					err = a.SetModules(ctx, by, trialTenant, []string{"inventory"})
				}
				if err != nil {
					t.Fatalf("%s, stop %d, %s: %v", kind, stop, finisher, err)
				}
				if finisher == "another change" {
					// Changes that have nothing to do with slots leave it alone.
					if err := a.MoveSlot(ctx, by, trialTenant, move); err != nil {
						t.Fatal(err)
					}
					moved = true
				}
				want := []int{3, 1}
				if moved {
					want = []int{2, 2}
				}
				if got := []int{count(t, s, ctx, firstBranch), count(t, s, ctx, otherBranch)}; !slices.Equal(got, want) {
					t.Fatalf("%s, stop %d, %s: slots = %v, want %v", kind, stop, finisher, got, want)
				}
				logged := 0
				for _, l := range audits(t, s, ctx) {
					if l.Action == "entitlement.move_slot" {
						logged++
					}
				}
				if (logged == 1) != moved {
					t.Fatalf("%s, stop %d, %s: %d audit records of the move", kind, stop, finisher, logged)
				}
			}
		}
	}
}

func TestMoveSlot_AuditAndRepeat(t *testing.T) {
	s, ctx := testStore(t)
	freshAdmin(t, s, ctx, 1)
	addBranch(t, s, ctx, firstBranch, 3)
	addBranch(t, s, ctx, otherBranch, 1)
	a := testAdmin(s)
	move := SlotMove{Kind: SlotPC, FromBranch: firstBranch, ToBranch: otherBranch, FromSlots: 3}
	if err := a.MoveSlot(ctx, by, trialTenant, move); err != nil {
		t.Fatal(err)
	}
	oneAudit(t, s, ctx, "entitlement.move_slot", map[string]any{
		"kind": "pc", "from_branch": firstBranch, "to_branch": otherBranch, "old_from": 3, "new_from": 2,
	})
	// The answer got lost and the same request comes again: one slot moved.
	if err := a.MoveSlot(ctx, by, trialTenant, move); !errors.Is(err, ErrSlotsChanged) {
		t.Errorf("repeated: %v", err)
	}
	if pcSlots(t, s, ctx, firstBranch) != 2 || pcSlots(t, s, ctx, otherBranch) != 2 {
		t.Error("the repeat moved a second slot")
	}
}

func TestMoveSlot_Refused(t *testing.T) {
	s, ctx := testStore(t)
	freshAdmin(t, s, ctx, 2)
	addBranch(t, s, ctx, firstBranch, 2)
	addBranch(t, s, ctx, otherBranch, 1)
	a := testAdmin(s)
	for _, m := range []string{"m1", "m2"} {
		if _, err := NewSlots(s).Take(ctx, trialTenant, firstBranch, pc(m)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		m    SlotMove
		want error
	}{
		{"onto itself", SlotMove{SlotPC, firstBranch, firstBranch, 2}, ErrInvalidSlots},
		{"unknown kind", SlotMove{"x", firstBranch, otherBranch, 2}, ErrInvalidSlots},
		{"the last slot", SlotMove{SlotPC, otherBranch, firstBranch, 1}, ErrInvalidSlots},
		{"the last AribLink", SlotMove{SlotAribLink, otherBranch, firstBranch, 1}, ErrInvalidSlots},
		{"from the pending branch", SlotMove{SlotPC, "", firstBranch, 2}, ErrBranchPending},
		{"to the pending branch", SlotMove{SlotPC, firstBranch, "", 2}, ErrBranchPending},
		{"to nowhere", SlotMove{SlotPC, firstBranch, "nope", 2}, ErrUnknownBranch},
		{"stale number", SlotMove{SlotPC, firstBranch, otherBranch, 5}, ErrSlotsChanged},
	} {
		if err := a.MoveSlot(ctx, by, trialTenant, tc.m); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if err := a.MoveSlot(ctx, by, trialTenant, SlotMove{SlotPC, firstBranch, otherBranch, 2}); !errors.As(err, new(*SlotsInUseError)) {
		t.Errorf("a slot in use: %v", err)
	}
	setBranch(t, s, ctx, otherBranch, bson.D{{Key: "status", Value: model.BranchDeactivated}})
	if err := a.MoveSlot(ctx, by, trialTenant, SlotMove{SlotPC, firstBranch, otherBranch, 2}); !errors.Is(err, ErrBranchInactive) {
		t.Errorf("to a closed branch: %v", err)
	}
	if pcSlots(t, s, ctx, firstBranch) != 2 || pcSlots(t, s, ctx, otherBranch) != 1 || len(audits(t, s, ctx)) != 0 {
		t.Error("a refusal changed something")
	}
}

// Moves, PCs and invoices at once: the total is always what was paid for.
func TestMoveSlot_Racing(t *testing.T) {
	s, ctx := testStore(t)
	for round := range 25 {
		freshAdmin(t, s, ctx, 1)
		addBranch(t, s, ctx, firstBranch, 3)
		addBranch(t, s, ctx, otherBranch, 1)
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				err := testAdmin(s).MoveSlot(ctx, by, trialTenant, SlotMove{SlotPC, firstBranch, otherBranch, 3})
				if err != nil && !errors.Is(err, ErrSlotsChanged) && !errors.As(err, new(*SlotsInUseError)) {
					t.Error(err)
				}
			})
		}
		for i := range 3 {
			wg.Go(func() {
				if _, err := NewSlots(s).Take(ctx, trialTenant, firstBranch, pc(fmt.Sprintf("m%d", i))); err != nil && !errors.Is(err, ErrSlotLimit) {
					t.Error(err)
				}
			})
		}
		wg.Go(func() {
			if err := s.ApplyBranchSlots(ctx, trialTenant, otherBranch, "inv:0", mongostore.BranchSlots{PC: 1}, time.Now()); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if _, err := testAdmin(s).View(ctx, trialTenant); err != nil {
			t.Fatal(err)
		}
		from, to, used := pcSlots(t, s, ctx, firstBranch), pcSlots(t, s, ctx, otherBranch), len(activeIn(t, s, ctx))
		if from+to != 5 || from < 2 || used > from {
			t.Fatalf("round %d: %d + %d slots, %d PCs in the first", round, from, to, used)
		}
	}
}

// --- modules, trial, grant, release ---

func TestSetModules(t *testing.T) {
	s, ctx := testStore(t)
	freshAdmin(t, s, ctx, 1)
	a := testAdmin(s)
	before := tenantNow(t, s, ctx)
	if err := a.SetModules(ctx, by, trialTenant, []string{"accounting.banks"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"bills", "accounting", "accounting.banks", "users"}
	after := tenantNow(t, s, ctx)
	if !slices.Equal(after.Entitlement.Modules, want) {
		t.Errorf("modules = %v, want %v", after.Entitlement.Modules, want)
	}
	oneAudit(t, s, ctx, "entitlement.set_modules", map[string]any{"old": before.Entitlement.Modules, "new": want})
	after.Entitlement.Modules, after.UpdatedAt = before.Entitlement.Modules, before.UpdatedAt
	if !reflect.DeepEqual(before, after) {
		t.Errorf("something else changed:\n%+v\n%+v", before, after)
	}
	for _, bad := range []string{"nope", "ariblink"} {
		if err := a.SetModules(ctx, by, trialTenant, []string{bad}); !errors.Is(err, ErrInvalidModule) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if err := a.SetModules(ctx, By{Actor: "x"}, trialTenant, nil); !errors.Is(err, ErrReasonRequired) {
		t.Errorf("no reason: %v", err)
	}
}

func setTrial(t *testing.T, s *mongostore.Store, ctx context.Context, ends time.Time, cloud *model.CloudSubscription) {
	t.Helper()
	set := bson.D{{Key: "entitlement.trial_ends_at", Value: ends}, {Key: "entitlement.updates_until", Value: ends}}
	if cloud != nil {
		set = append(set, bson.E{Key: "entitlement.cloud", Value: cloud})
	}
	setTenant(t, s, ctx, set)
}

func near(got, want time.Time) bool { return got.Sub(want).Abs() < 5*time.Second }

func TestTrial_ExtendAndReset(t *testing.T) {
	s, ctx := testStore(t)
	a := testAdmin(s)
	day := 24 * time.Hour
	now := time.Now().UTC().Truncate(time.Millisecond)
	extend := func(d time.Duration) func() error {
		return func() error { return a.ExtendTrial(ctx, by, trialTenant, now.Add(d)) }
	}
	reset := func() error { return a.ResetTrial(ctx, by, trialTenant, "") }
	free := func(d time.Duration) *model.CloudSubscription {
		return &model.CloudSubscription{Interval: model.CloudTrial, PaidUntil: now.Add(d)}
	}
	paid := &model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: now.Add(20 * day)}
	for _, tc := range []struct {
		name      string
		ends      time.Duration
		cloud     *model.CloudSubscription
		do        func() error
		wantEnd   time.Duration
		wantCloud *model.CloudSubscription
	}{
		{"extend, no cloud", 2 * day, nil, extend(9 * day), 9 * day, nil},
		{"extend, free cloud", 2 * day, free(2 * day), extend(9 * day), 9 * day, free(9 * day)},
		{"extend, paid cloud", 2 * day, paid, extend(9 * day), 9 * day, paid},
		{"extend an ended trial", -5 * day, free(-5 * day), extend(3 * day), 3 * day, free(3 * day)},
		{"reset an ended trial", -5 * day, free(-5 * day), reset, trialLength, free(trialLength)},
		{"reset, no cloud", -5 * day, nil, reset, trialLength, nil},
		{"reset, paid cloud", -5 * day, paid, reset, trialLength, paid},
		{"reset never shortens", 30 * day, free(30 * day), reset, 30 * day, free(30 * day)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			freshAdmin(t, s, ctx, 1)
			setTrial(t, s, ctx, now.Add(tc.ends), tc.cloud)
			if err := tc.do(); err != nil {
				t.Fatal(err)
			}
			e := tenantNow(t, s, ctx).Entitlement
			end := now.Add(tc.wantEnd)
			if e.TrialEndsAt == nil || !near(*e.TrialEndsAt, end) {
				t.Errorf("trial ends %v, want %v", e.TrialEndsAt, end)
			}
			if !e.UpdatesUntil.Equal(*e.TrialEndsAt) {
				t.Errorf("updates until %v, trial until %v", e.UpdatesUntil, e.TrialEndsAt)
			}
			switch {
			case tc.wantCloud == nil:
				if e.Cloud != nil {
					t.Errorf("cloud = %+v, want none", e.Cloud)
				}
			case e.Cloud == nil || e.Cloud.Interval != tc.wantCloud.Interval || !near(e.Cloud.PaidUntil, tc.wantCloud.PaidUntil):
				t.Errorf("cloud = %+v, want %+v", e.Cloud, tc.wantCloud)
			}
			if e.PendingBranch == nil || len(e.Modules) == 0 {
				t.Errorf("something else changed: %+v", e)
			}
			logs := audits(t, s, ctx)
			if len(logs) != 1 || logs[0].Meta["old_trial_ends_at"] == nil || logs[0].Meta["new_trial_ends_at"] == nil {
				t.Errorf("audits = %+v", logs)
			}
		})
	}
	t.Run("updates never move backwards", func(t *testing.T) {
		freshAdmin(t, s, ctx, 1)
		setTrial(t, s, ctx, now.Add(day), nil)
		setTenant(t, s, ctx, bson.D{{Key: "entitlement.updates_until", Value: now.Add(300 * day)}}) // a migrated trial
		if err := extend(5 * day)(); err != nil {
			t.Fatal(err)
		}
		if e := tenantNow(t, s, ctx).Entitlement; !e.UpdatesUntil.Equal(now.Add(300 * day)) {
			t.Errorf("updates until %v", e.UpdatesUntil)
		}
	})
}

func TestTrial_Refused(t *testing.T) {
	s, ctx := testStore(t)
	a := testAdmin(s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	freshAdmin(t, s, ctx, 1)
	setTrial(t, s, ctx, now.Add(48*time.Hour), nil)
	for name, until := range map[string]time.Time{
		"earlier": now.Add(24 * time.Hour), "the same": now.Add(48 * time.Hour), "a typing mistake": now.AddDate(45, 0, 0),
	} {
		if err := a.ExtendTrial(ctx, by, trialTenant, until); !errors.Is(err, ErrInvalidTrialEnd) {
			t.Errorf("%s: %v", name, err)
		}
	}
	setTrial(t, s, ctx, now.Add(-48*time.Hour), nil)
	if err := a.ExtendTrial(ctx, by, trialTenant, now.Add(-24*time.Hour)); !errors.Is(err, ErrInvalidTrialEnd) {
		t.Errorf("later, but still in the past: %v", err)
	}
	both := func(name string, want error) {
		t.Helper()
		before := tenantNow(t, s, ctx)
		if err := a.ExtendTrial(ctx, by, trialTenant, now.Add(99*time.Hour)); !errors.Is(err, want) {
			t.Errorf("extend, %s: %v", name, err)
		}
		if err := a.ResetTrial(ctx, by, trialTenant, ""); !errors.Is(err, want) {
			t.Errorf("reset, %s: %v", name, err)
		}
		if !reflect.DeepEqual(before, tenantNow(t, s, ctx)) {
			t.Errorf("%s: the refusal changed the tenant", name)
		}
	}
	// Paid, but applying the invoice failed so far.
	inv := &model.Invoice{ID: "inv_base", TenantID: trialTenant, Lines: []model.InvoiceLine{line(model.ItemBasePackage, 1)}, Status: model.InvoicePending}
	if err := s.InsertInvoice(ctx, inv); err != nil {
		t.Fatal(err)
	}
	paid, err := s.MarkInvoicePaid(ctx, inv.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	both("paid but not applied", ErrInvoiceNotApplied)
	setTenant(t, s, ctx, bson.D{{Key: "entitlement.cloud", Value: model.CloudSubscription{Interval: model.CloudTrial, PaidUntil: now.Add(time.Hour)}}})
	if err := New(s).ApplyInvoice(ctx, *paid); err != nil {
		t.Fatal(err)
	}
	both("paid", ErrTrialPaid)
}

// Whichever comes first, a tenant that pays ends up without a trial.
func TestTrial_RacingAPayment(t *testing.T) {
	s, ctx := testStore(t)
	for range 30 {
		freshAdmin(t, s, ctx, 1)
		var wg sync.WaitGroup
		wg.Go(func() { _ = testAdmin(s).ExtendTrial(ctx, by, trialTenant, time.Now().Add(300*time.Hour)) })
		wg.Go(func() { _ = testAdmin(s).ResetTrial(ctx, by, trialTenant, "") })
		wg.Go(func() {
			if err := s.ApplyBasePackage(ctx, trialTenant, "inv:0", time.Now().AddDate(1, 0, 0), time.Now()); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if e := tenantNow(t, s, ctx).Entitlement; e.TrialEndsAt != nil || len(e.AppliedLines) != 1 {
			t.Fatalf("entitlement = %+v", e)
		}
	}
}

func TestResetTrial_Ledger(t *testing.T) {
	s, ctx := testStore(t)
	a := testAdmin(s)
	freshAdmin(t, s, ctx, 1)
	for _, l := range []model.TrialLedger{
		{MachineID: "m1", AccountID: "acc_other", TenantID: "tnt_other"},
		{MachineID: "m2", AccountID: "acc_third", TenantID: "tnt_third"},
	} {
		if err := s.RecordTrial(ctx, &l); err != nil {
			t.Fatal(err)
		}
	}
	take := func() error { _, err := NewSlots(s).Take(ctx, trialTenant, "", pc("m1")); return err }
	if err := take(); !errors.Is(err, ErrTrialUsed) {
		t.Fatal(err)
	}
	if err := a.ResetTrial(ctx, by, trialTenant, "typo"); !errors.Is(err, ErrNoTrialRecord) {
		t.Errorf("unknown machine: %v", err)
	}
	if len(audits(t, s, ctx)) != 0 {
		t.Error("a refused reset was recorded")
	}
	if err := a.ResetTrial(ctx, by, trialTenant, " m1 "); err != nil {
		t.Fatal(err)
	}
	if logs := audits(t, s, ctx); len(logs) != 1 || logs[0].Meta["machine_id"] != "m1" || logs[0].Meta["old_trial_tenant"] != "tnt_other" {
		t.Errorf("audits = %+v", logs)
	}
	if err := take(); err != nil {
		t.Fatalf("after the reset: %v", err)
	}
	if other, _ := s.TrialOf(ctx, "m2"); other.TenantID != "tnt_third" {
		t.Errorf("another PC's record changed: %+v", other)
	}

	// An old PC of this tenant whose record names someone else can come back too.
	freshAdmin(t, s, ctx, 1)
	if err := take(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Trials.UpdateByID(ctx, "m1", bson.D{{Key: "$set", Value: bson.D{{Key: "tenant_id", Value: ""}, {Key: "account_id", Value: "acc_old"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := a.ResetTrial(ctx, by, trialTenant, ""); err != nil {
		t.Fatal(err)
	}
	if err := NewSlots(s).Release(ctx, activeIn(t, s, ctx)[0], model.ReleasedByAdmin); err != nil {
		t.Fatal(err)
	}
	if err := take(); err != nil {
		t.Errorf("a PC of this tenant is locked out of its trial: %v", err)
	}
}

func TestGrantVersion(t *testing.T) {
	s, ctx := testStore(t)
	freshAdmin(t, s, ctx, 1)
	a := testAdmin(s)
	before := tenantNow(t, s, ctx).Entitlement
	if err := a.GrantVersion(ctx, by, trialTenant, "2.10.0"); err != nil {
		t.Fatal(err)
	}
	e := tenantNow(t, s, ctx).Entitlement
	if e.GrantedVersion != "2.10.0" || !e.UpdatesUntil.Equal(before.UpdatesUntil) {
		t.Errorf("entitlement = %+v", e)
	}
	oneAudit(t, s, ctx, "entitlement.grant_version", map[string]any{"old": "", "new": "2.10.0"})
	for v, want := range map[string]error{
		"9.9.9":   ErrUnknownVersion,
		"":        ErrUnknownVersion,
		"nightly": ErrUnknownVersion, // in the changelog, but the gate cannot compare it
		"2.9.0":   ErrLowerGrant,     // 2.10.0 is newer; PCs may already run it
	} {
		if err := a.GrantVersion(ctx, by, trialTenant, v); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", v, err, want)
		}
	}
	if err := a.GrantVersion(ctx, by, trialTenant, "2.11.0"); err != nil {
		t.Error(err)
	}
}

func TestReleaseDevice_ByAdmin(t *testing.T) {
	s, ctx := testStore(t)
	freshAdmin(t, s, ctx, 1)
	a, slots := testAdmin(s), NewSlots(s)
	for i := range 3 {
		d, err := slots.Take(ctx, trialTenant, "", pc(fmt.Sprintf("m%d", i)))
		if err != nil {
			t.Fatal(err)
		}
		if err := slots.Release(ctx, *d, model.ReleasedByApp); err != nil {
			t.Fatal(err)
		}
	}
	d, err := slots.Take(ctx, trialTenant, "", pc("m9"))
	if err != nil {
		t.Fatal(err)
	}
	if err := slots.Release(ctx, *d, model.ReleasedByApp); !errors.As(err, new(*ReleaseLimitError)) {
		t.Fatal(err)
	}
	for range 2 { // the second time there is nothing left to do
		if err := a.ReleaseDevice(ctx, by, trialTenant, d.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.BranchDeviceByID(ctx, d.ID)
	if got.Status != model.DeviceReleased || got.ReleasedBy != model.ReleasedByAdmin {
		t.Errorf("device = %+v", got)
	}
	oneAudit(t, s, ctx, "entitlement.release_device", map[string]any{"device_id": d.ID, "machine_id": "m9", "old": "active", "new": "released"})

	if err := a.ReleaseDevice(ctx, by, trialTenant, "bdv_nope"); !errors.Is(err, ErrUnknownBinding) {
		t.Errorf("missing device: %v", err)
	}
	if err := s.InsertBranchDevice(ctx, &model.BranchDevice{ID: "bdv_other", TenantID: "tnt_other", MachineID: "z", Status: model.DeviceActive}); err != nil {
		t.Fatal(err)
	}
	if err := a.ReleaseDevice(ctx, by, trialTenant, "bdv_other"); !errors.Is(err, ErrUnknownBinding) {
		t.Errorf("another tenant's device: %v", err)
	}
}

func TestView(t *testing.T) {
	s, ctx := testStore(t)
	freshAdmin(t, s, ctx, 2)
	addBranch(t, s, ctx, otherBranch, 3)
	a, slots := testAdmin(s), NewSlots(s)
	for m, branch := range map[string]string{"m1": "", "m2": otherBranch, "m3": otherBranch} {
		if _, err := slots.Take(ctx, trialTenant, branch, pc(m)); err != nil {
			t.Fatal(err)
		}
	}
	v, err := a.View(ctx, trialTenant)
	if err != nil {
		t.Fatal(err)
	}
	want := []BranchView{
		{Pending: true, Status: model.BranchActive, PCSlots: 2, PCsInUse: 1, AribLinkSlots: 1},
		{ID: otherBranch, Name: otherBranch, Status: model.BranchActive, PCSlots: 3, PCsInUse: 2, AribLinkSlots: 1},
	}
	if !slices.Equal(v.Branches, want) || len(v.Devices) != 3 || v.Tenant.ID != trialTenant {
		t.Errorf("view = %+v", v)
	}
	if _, err := a.View(ctx, "nope"); !errors.Is(err, mongostore.ErrNotFound) {
		t.Errorf("missing tenant: %v", err)
	}
}
