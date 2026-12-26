package entitlement

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func pc(id string) PC { return PC{MachineID: id, MachineName: "POS-" + id, OS: "windows"} }

func addBranch(t *testing.T, s *mongostore.Store, ctx context.Context, id string, seats int) {
	t.Helper()
	if err := s.UpsertBranch(ctx, &model.Branch{
		ID: id, TenantID: trialTenant, CompanyID: "company-1", Name: id, Seats: seats, Status: model.BranchActive, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func activeIn(t *testing.T, s *mongostore.Store, ctx context.Context) []model.BranchDevice {
	t.Helper()
	all, err := s.ActiveBranchDevicesByTenant(ctx, trialTenant)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func setTenant(t *testing.T, s *mongostore.Store, ctx context.Context, set bson.D) {
	t.Helper()
	if _, err := s.Tenants.UpdateByID(ctx, trialTenant, bson.D{{Key: "$set", Value: set}}); err != nil {
		t.Fatal(err)
	}
}

func setBranch(t *testing.T, s *mongostore.Store, ctx context.Context, id string, set bson.D) {
	t.Helper()
	if _, err := s.Branches.UpdateByID(ctx, id, bson.D{{Key: "$set", Value: set}}); err != nil {
		t.Fatal(err)
	}
}

func TestTake_LimitRetakeAndRelease(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	for _, branch := range []string{"", firstBranch} {
		t.Run("branch "+branch, func(t *testing.T) {
			resetTrial(t, s, ctx, 2)
			if branch != "" {
				addBranch(t, s, ctx, branch, 2)
			}
			d1, err := slots.Take(ctx, trialTenant, branch, pc("m1"))
			if err != nil {
				t.Fatal(err)
			}
			if d1.BranchID != branch || d1.MachineName != "POS-m1" || d1.OS != "windows" || d1.TenantID != trialTenant {
				t.Errorf("binding = %+v", d1)
			}
			if _, err := slots.Take(ctx, trialTenant, branch, pc("m2")); err != nil {
				t.Fatal(err)
			}
			if _, err := slots.Take(ctx, trialTenant, branch, pc("m3")); !errors.Is(err, ErrSlotLimit) {
				t.Fatalf("third PC on two slots: %v", err)
			}
			if again, err := slots.Take(ctx, trialTenant, branch, pc("m1")); err != nil || again.ID != d1.ID {
				t.Fatalf("same machine: %+v, %v; want its own slot back", again, err)
			}
			if err := slots.Release(ctx, *d1, model.ReleasedByApp); err != nil {
				t.Fatal(err)
			}
			if _, err := slots.Take(ctx, trialTenant, branch, pc("m3")); err != nil {
				t.Fatalf("after a release: %v", err)
			}
			if _, err := slots.Take(ctx, trialTenant, branch, pc("m1")); !errors.Is(err, ErrSlotLimit) {
				t.Fatalf("a released machine has no claim on a full branch: %v", err)
			}
		})
	}
}

// One PC starting two trials at once gets one of them.
func TestTake_OnePCRacingForTwoTrials(t *testing.T) {
	s, ctx := testStore(t)
	for range 10 {
		resetTrial(t, s, ctx, 1)
		second := &model.Tenant{ID: "tnt_second", AccountID: "acc_2", Status: model.TenantActive, Entitlement: NewTrial(time.Now().UTC().Add(time.Hour))}
		if err := s.InsertTenant(ctx, second); err != nil {
			t.Fatal(err)
		}
		tenants := []string{trialTenant, second.ID}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { _, errs[i] = NewSlots(s).Take(ctx, tenants[i], "", pc("m1")) })
		}
		wg.Wait()
		won := 0
		for i, err := range errs {
			active, _ := s.ActiveBranchDevicesByTenant(ctx, tenants[i])
			if err == nil {
				won++
			} else if !errors.Is(err, ErrTrialUsed) {
				t.Fatal(err)
			}
			if (err == nil) != (len(active) == 1) {
				t.Fatalf("tenant %s: err = %v with %d active", tenants[i], err, len(active))
			}
		}
		if won != 1 {
			t.Fatalf("%d trials started", won)
		}
	}
}

// However many PCs ask at once, exactly as many as there are slots get one:
// never more, and never fewer because they all backed off.
func TestTake_RacingPCs(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	for _, tc := range []struct {
		name            string
		branch          string
		slots, inUse, n int
	}{
		{"two for the last slot", firstBranch, 3, 2, 2},
		{"two for the last pending slot", "", 3, 2, 2},
		{"two for the only pending slot", "", 1, 0, 2},
		{"twelve for four", firstBranch, 4, 0, 12},
		{"twelve for four pending", "", 4, 0, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for round := range 12 {
				resetTrial(t, s, ctx, tc.slots)
				if tc.branch != "" {
					addBranch(t, s, ctx, tc.branch, tc.slots)
				}
				for i := range tc.inUse {
					if _, err := slots.Take(ctx, trialTenant, tc.branch, pc(fmt.Sprintf("old-%d", i))); err != nil {
						t.Fatal(err)
					}
				}
				errs := make([]error, tc.n)
				var wg sync.WaitGroup
				for i := range errs {
					wg.Go(func() { _, errs[i] = slots.Take(ctx, trialTenant, tc.branch, pc(fmt.Sprintf("new-%d", i))) })
				}
				wg.Wait()
				won := 0
				for _, err := range errs {
					if err == nil {
						won++
					} else if !errors.Is(err, ErrSlotLimit) {
						t.Fatalf("round %d: %v", round, err)
					}
				}
				if want := tc.slots - tc.inUse; won != want || len(activeIn(t, s, ctx)) != tc.slots {
					t.Fatalf("round %d: %d of %d PCs won, %d active; want %d and %d", round, won, tc.n, len(activeIn(t, s, ctx)), want, tc.slots)
				}
			}
		})
	}
}

// The same PC asking many times at once still uses one slot.
func TestTake_SamePCRacing(t *testing.T) {
	s, ctx := testStore(t)
	resetTrial(t, s, ctx, 5)
	ids := make([]string, 10)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			d, err := NewSlots(s).Take(ctx, trialTenant, "", pc("m1"))
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = d.ID
		})
	}
	wg.Wait()
	if n := len(activeIn(t, s, ctx)); n != 1 {
		t.Fatalf("%d slots used by one PC", n)
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("bindings = %v, want one", ids)
		}
	}
}

// PCs activating while the pending branch is being claimed: some wait for the
// branch, some ask for it by id. All of them must end up on it, within its
// slots.
func TestTake_WhileTheBranchIsClaimed(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	for round := range 25 {
		resetTrial(t, s, ctx, 3)
		errs := make([]error, 6)
		var claimErr error
		var wg sync.WaitGroup
		wg.Go(func() { _, claimErr = slots.ClaimBranch(ctx, claimed(firstBranch)) })
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = slots.Take(ctx, trialTenant, "", pc(fmt.Sprintf("m%d", i)))
			})
		}
		wg.Wait()
		if claimErr != nil {
			t.Fatal(claimErr)
		}
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else if !errors.Is(err, ErrSlotLimit) {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		active := activeIn(t, s, ctx)
		if won != 3 || len(active) != 3 {
			t.Fatalf("round %d: %d won, %d active, want 3", round, won, len(active))
		}
		for _, d := range active {
			if d.BranchID != firstBranch {
				t.Fatalf("round %d: PC %s is still waiting", round, d.MachineID)
			}
		}
	}
}

// The old desktop activates first, registers its branch, then binds to that
// branch. It is one PC and keeps one binding throughout.
func TestTake_WaitingPCIsPlacedNotDuplicated(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	resetTrial(t, s, ctx, 1)
	d, err := slots.Take(ctx, trialTenant, "", pc("m1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := slots.ClaimBranch(ctx, claimed(firstBranch)); err != nil {
		t.Fatal(err)
	}
	for _, branch := range []string{firstBranch, "", firstBranch} {
		got, err := slots.Take(ctx, trialTenant, branch, pc("m1"))
		if err != nil || got.ID != d.ID || got.BranchID != firstBranch {
			t.Fatalf("take %q = %+v, %v", branch, got, err)
		}
	}
	if n := len(activeIn(t, s, ctx)); n != 1 {
		t.Fatalf("%d slots used", n)
	}

	// A claim that stopped before placing the PC is repaired by the PC itself.
	if _, err := s.BranchDevices.UpdateByID(ctx, d.ID, bson.D{{Key: "$set", Value: bson.D{{Key: "branch_id", Value: ""}}}}); err != nil {
		t.Fatal(err)
	}
	if got, err := slots.Take(ctx, trialTenant, firstBranch, pc("m1")); err != nil || got.ID != d.ID || got.BranchID != firstBranch {
		t.Fatalf("repair = %+v, %v", got, err)
	}
}

// Moving to another branch gives a new binding id: the old desktop releases
// its previous id after a move, and that must not free the new slot.
func TestTake_MovingBetweenBranches(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	resetTrial(t, s, ctx, 1)
	addBranch(t, s, ctx, firstBranch, 1)
	addBranch(t, s, ctx, otherBranch, 1)

	a, err := slots.Take(ctx, trialTenant, firstBranch, pc("m1"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := slots.Take(ctx, trialTenant, otherBranch, pc("m1"))
	if err != nil {
		t.Fatal(err)
	}
	if active := activeIn(t, s, ctx); len(active) != 1 || active[0].ID != b.ID || a.ID == b.ID {
		t.Fatalf("after the move: %+v", active)
	}
	old, _ := s.BranchDeviceByID(ctx, a.ID)
	if old.ReleasedBy != model.ReleasedByMove {
		t.Errorf("released by %q", old.ReleasedBy)
	}
	if err := slots.Release(ctx, *old, model.ReleasedByApp); err != nil {
		t.Fatal(err)
	}
	if len(activeIn(t, s, ctx)) != 1 {
		t.Fatal("releasing the old id freed the new slot")
	}

	// A move into a full branch is refused and the PC keeps what it has.
	if _, err := slots.Take(ctx, trialTenant, firstBranch, pc("m2")); err != nil {
		t.Fatal(err)
	}
	if _, err := slots.Take(ctx, trialTenant, firstBranch, pc("m1")); !errors.Is(err, ErrSlotLimit) {
		t.Fatalf("move into a full branch: %v", err)
	}
	if got, err := slots.Take(ctx, trialTenant, otherBranch, pc("m1")); err != nil || got.ID != b.ID {
		t.Fatalf("PC lost its slot: %+v, %v", got, err)
	}
}

// Bindings made before migration have no slot number, and an admin can lower a
// branch's slots below a number in use. Neither may hide a PC from the count.
func TestTake_CountsPCsWithoutAUsableNumber(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	resetTrial(t, s, ctx, 1)
	addBranch(t, s, ctx, firstBranch, 3)
	for i := range 2 {
		if err := s.InsertBranchDevice(ctx, &model.BranchDevice{
			ID: fmt.Sprintf("bdv_old%d", i), TenantID: trialTenant, BranchID: firstBranch,
			MachineID: fmt.Sprintf("old%d", i), Status: model.DeviceActive, BoundAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := slots.Take(ctx, trialTenant, firstBranch, pc("m1")); err != nil {
		t.Fatal(err)
	}
	if _, err := slots.Take(ctx, trialTenant, firstBranch, pc("m2")); !errors.Is(err, ErrSlotLimit) {
		t.Fatalf("fourth PC on three slots: %v", err)
	}

	// Leave one PC, on slot 3, then lower the branch to two slots: one is free,
	// and only one of two PCs may take it.
	for _, d := range activeIn(t, s, ctx) {
		if d.MachineID != "m1" {
			if err := slots.Release(ctx, d, model.ReleasedByAdmin); err != nil {
				t.Fatal(err)
			}
		}
	}
	setBranch(t, s, ctx, firstBranch, bson.D{{Key: "seats", Value: 2}})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { _, errs[i] = slots.Take(ctx, trialTenant, firstBranch, pc(fmt.Sprintf("n%d", i))) })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || len(activeIn(t, s, ctx)) != 2 {
		t.Fatalf("errs = %v, active = %d; want one winner and 2 active", errs, len(activeIn(t, s, ctx)))
	}
}

func TestTake_Refusals(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	resetTrial(t, s, ctx, 1)
	addBranch(t, s, ctx, firstBranch, 1)
	setBranch(t, s, ctx, firstBranch, bson.D{{Key: "status", Value: model.BranchDeactivated}})
	if _, err := slots.Take(ctx, trialTenant, firstBranch, pc("m1")); !errors.Is(err, ErrBranchInactive) {
		t.Errorf("inactive branch: %v", err)
	}
	if _, err := slots.Take(ctx, trialTenant, otherBranch, pc("m1")); !errors.Is(err, ErrUnknownBranch) {
		t.Errorf("missing branch: %v", err)
	}
	if err := s.UpsertBranch(ctx, &model.Branch{ID: otherBranch, TenantID: "tnt_other", Seats: 1, Status: model.BranchActive}); err != nil {
		t.Fatal(err)
	}
	if _, err := slots.Take(ctx, trialTenant, otherBranch, pc("m1")); !errors.Is(err, ErrUnknownBranch) {
		t.Errorf("another tenant's branch: %v", err)
	}
	if n := len(activeIn(t, s, ctx)); n != 0 {
		t.Errorf("%d bindings after refusals", n)
	}
}

// One free trial per machine. The ledger belongs to the trial that used it, so
// a PC may come back to the same trial.
func TestTake_TrialLedger(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	fresh := func(t *testing.T) { resetTrial(t, s, ctx, 1) }
	record := func(t *testing.T, l model.TrialLedger) {
		if err := s.RecordTrial(ctx, &l); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the first PC is recorded and may return", func(t *testing.T) {
		fresh(t)
		d, err := slots.Take(ctx, trialTenant, "", pc("m1"))
		if err != nil {
			t.Fatal(err)
		}
		if used, err := s.TrialOf(ctx, "m1"); err != nil || used.TenantID != trialTenant || used.AccountID != "acc_1" {
			t.Fatalf("ledger = %+v, %v", used, err)
		}
		if err := slots.Release(ctx, *d, model.ReleasedByApp); err != nil {
			t.Fatal(err)
		}
		if _, err := slots.Take(ctx, trialTenant, "", pc("m1")); err != nil {
			t.Fatalf("back to the same trial: %v", err)
		}
	})
	t.Run("used in another trial", func(t *testing.T) {
		fresh(t)
		record(t, model.TrialLedger{MachineID: "m1", AccountID: "acc_1", TenantID: "tnt_deleted"})
		if _, err := slots.Take(ctx, trialTenant, "", pc("m1")); !errors.Is(err, ErrTrialUsed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("used in the old system by another account", func(t *testing.T) {
		fresh(t)
		record(t, model.TrialLedger{MachineID: "m1", AccountID: "acc_other"})
		if _, err := slots.Take(ctx, trialTenant, "", pc("m1")); !errors.Is(err, ErrTrialUsed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("used in the old system by this merchant, whose trial was migrated", func(t *testing.T) {
		fresh(t)
		record(t, model.TrialLedger{MachineID: "m1", AccountID: "acc_1"})
		if _, err := slots.Take(ctx, trialTenant, "", pc("m1")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a paid tenant does not ask", func(t *testing.T) {
		fresh(t)
		record(t, model.TrialLedger{MachineID: "m1", AccountID: "acc_other"})
		if _, err := s.Tenants.UpdateByID(ctx, trialTenant, bson.D{{Key: "$unset", Value: bson.D{{Key: "entitlement.trial_ends_at", Value: ""}}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := slots.Take(ctx, trialTenant, "", pc("m1")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("no slot, no record", func(t *testing.T) {
		fresh(t)
		if _, err := slots.Take(ctx, trialTenant, "", pc("m1")); err != nil {
			t.Fatal(err)
		}
		if _, err := slots.Take(ctx, trialTenant, "", pc("m2")); !errors.Is(err, ErrSlotLimit) {
			t.Fatal(err)
		}
		if used, err := s.TrialOf(ctx, "m2"); !errors.Is(err, mongostore.ErrNotFound) {
			t.Fatalf("a refused PC lost its own trial: %+v, %v", used, err)
		}
	})
}

func TestRelease_LimitPerSlot(t *testing.T) {
	s, ctx := testStore(t)
	slots := NewSlots(s)
	resetTrial(t, s, ctx, 1)
	cycle := func(m string, by model.ReleasedBy) error {
		t.Helper()
		d, err := slots.Take(ctx, trialTenant, "", pc(m))
		if err != nil {
			t.Fatal(err)
		}
		return slots.Release(ctx, *d, by)
	}
	setTenant(t, s, ctx, bson.D{{Key: "entitlement.trial_ends_at", Value: nil}})

	// Admin releases neither count nor are limited.
	for i := range 4 {
		if err := cycle(fmt.Sprintf("a%d", i), model.ReleasedByAdmin); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		if err := cycle(fmt.Sprintf("m%d", i), model.ReleasedByApp); err != nil {
			t.Fatalf("release %d: %v", i+1, err)
		}
	}
	// The branch is claimed in between: it is still the same slot.
	if _, err := slots.ClaimBranch(ctx, claimed(firstBranch)); err != nil {
		t.Fatal(err)
	}
	d, err := slots.Take(ctx, trialTenant, firstBranch, pc("m4"))
	if err != nil {
		t.Fatal(err)
	}
	err = slots.Release(ctx, *d, model.ReleasedByApp)
	var limit *ReleaseLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("fourth release: %v, want ReleaseLimitError", err)
	}
	if left := time.Until(limit.RetryAt); left < releaseWindow-time.Hour || left > releaseWindow {
		t.Errorf("retry in %v, want when the first release is 30 days old", left)
	}
	if len(activeIn(t, s, ctx)) != 1 {
		t.Fatal("a refused release freed the slot")
	}
	if err := slots.Release(ctx, *d, model.ReleasedByAdmin); err != nil {
		t.Fatalf("admin release: %v", err)
	}
	if got, _ := s.BranchDeviceByID(ctx, d.ID); got.Status != model.DeviceReleased || got.ReleasedBy != model.ReleasedByAdmin || got.ReleasedAt == nil {
		t.Errorf("released binding = %+v", got)
	}

	// Once the first release is older than the window there is room again.
	d, err = slots.Take(ctx, trialTenant, firstBranch, pc("m5"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BranchDevices.UpdateOne(ctx, bson.D{{Key: "machine_id", Value: "m0"}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "released_at", Value: time.Now().UTC().Add(-releaseWindow)}}}}); err != nil {
		t.Fatal(err)
	}
	if err := slots.Release(ctx, *d, model.ReleasedByApp); err != nil {
		t.Fatalf("after the window: %v", err)
	}
	if d, err = s.BranchDeviceByID(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := slots.Release(ctx, *d, model.ReleasedByApp); err != nil {
		t.Fatalf("repeating a release: %v", err)
	}
}
