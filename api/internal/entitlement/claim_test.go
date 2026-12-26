package entitlement

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	trialTenant = "tnt_trial"
	firstBranch = "0d5f0c33-9d3a-7b21-a000-0000000000b1"
	otherBranch = "0d5f0c33-9d3a-7b21-a000-0000000000b2"
)

// claimStopStore fails every write after the first `writes`, like a process
// that was killed.
type claimStopStore struct {
	*mongostore.Store
	writes int
}

func (s *claimStopStore) next() error {
	if s.writes == 0 {
		return errStopped
	}
	s.writes--
	return nil
}

func (s *claimStopStore) ReservePendingBranch(ctx context.Context, tenantID string, b *model.Branch, at time.Time) error {
	if err := s.next(); err != nil {
		return err
	}
	return s.Store.ReservePendingBranch(ctx, tenantID, b, at)
}

func (s *claimStopStore) InsertBranchIfMissing(ctx context.Context, b *model.Branch) error {
	if err := s.next(); err != nil {
		return err
	}
	return s.Store.InsertBranchIfMissing(ctx, b)
}

func (s *claimStopStore) ClearPendingBranch(ctx context.Context, tenantID, branchID string, at time.Time) error {
	if err := s.next(); err != nil {
		return err
	}
	return s.Store.ClearPendingBranch(ctx, tenantID, branchID, at)
}

func (s *claimStopStore) PlaceBranchDevice(ctx context.Context, id, branchID string) error {
	if err := s.next(); err != nil {
		return err
	}
	return s.Store.PlaceBranchDevice(ctx, id, branchID)
}

// resetTrial leaves one tenant on trial with the given pending slots.
func resetTrial(t *testing.T, s *mongostore.Store, ctx context.Context, slots int) {
	t.Helper()
	for _, c := range []*mongo.Collection{s.Tenants, s.Companies, s.Branches, s.BranchDevices, s.Trials} {
		if _, err := c.DeleteMany(ctx, bson.D{}); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().UTC()
	e := NewTrial(at.Add(7 * 24 * time.Hour))
	e.PendingBranch.PCSlots = slots
	if err := s.InsertTenant(ctx, &model.Tenant{ID: trialTenant, AccountID: "acc_1", Name: "T", Status: model.TenantActive, Entitlement: e, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
}

func claimed(id string) model.Branch {
	return model.Branch{ID: id, TenantID: trialTenant, CompanyID: "company-1", Name: "الرئيسي", Phone1: "010"}
}

// Wherever a claim stops, repeating it — or any other PC or branch coming
// along — finishes the same claim.
func TestClaimBranch_FinishesAfterAStopAtEveryWrite(t *testing.T) {
	store, ctx := testStore(t)
	for stop := 0; ; stop++ {
		resetTrial(t, store, ctx, 3)
		for _, m := range []string{"m1", "m2"} {
			if err := store.InsertBranchDevice(ctx, &model.BranchDevice{
				ID: "bdv_" + m, TenantID: trialTenant, MachineID: m, Status: model.DeviceActive, BoundAt: time.Now().UTC(),
			}); err != nil {
				t.Fatal(err)
			}
		}
		_, err := NewSlots(&claimStopStore{store, stop}).ClaimBranch(ctx, claimed(firstBranch))
		if err == nil {
			if stop != 5 {
				t.Fatalf("a claim with two waiting PCs took %d writes, want 5", stop)
			}
			return
		}
		if !errors.Is(err, errStopped) {
			t.Fatal(err)
		}

		slots := NewSlots(store)
		if stop > 0 { // reserved: another branch cannot take the slots any more
			if _, err := slots.ClaimBranch(ctx, claimed(otherBranch)); !errors.Is(err, ErrBranchLimit) {
				t.Fatalf("stop %d: other branch: %v", stop, err)
			}
		}
		b, err := slots.ClaimBranch(ctx, claimed(firstBranch))
		if err != nil {
			t.Fatalf("stop %d: %v", stop, err)
		}
		if b.Seats != 3 || b.AribLinkSlots != 1 || b.Name != "الرئيسي" || b.Phone1 != "010" || b.CompanyID != "company-1" || b.Status != model.BranchActive {
			t.Errorf("stop %d: branch = %+v", stop, b)
		}
		tn, _ := store.TenantByID(ctx, trialTenant)
		if tn.Entitlement.PendingBranch != nil {
			t.Errorf("stop %d: pending = %+v", stop, tn.Entitlement.PendingBranch)
		}
		if all, _ := store.BranchesByTenant(ctx, trialTenant); len(all) != 1 {
			t.Errorf("stop %d: %d branches", stop, len(all))
		}
	}
}

func TestClaimBranch_AnotherTenantsBranch(t *testing.T) {
	store, ctx := testStore(t)
	resetTrial(t, store, ctx, 1)
	if err := store.UpsertBranch(ctx, &model.Branch{ID: firstBranch, TenantID: "tnt_other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSlots(store).ClaimBranch(ctx, claimed(firstBranch)); !errors.Is(err, ErrBranchTaken) {
		t.Fatalf("err = %v, want ErrBranchTaken", err)
	}
	if tn, _ := store.TenantByID(ctx, trialTenant); tn.Entitlement.PendingBranch == nil || tn.Entitlement.PendingBranch.Claim != nil {
		t.Fatalf("the slots must still be free to claim: %+v", tn.Entitlement.PendingBranch)
	}
}
