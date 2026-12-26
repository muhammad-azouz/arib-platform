package tenant

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	localCompany = "0d5f0c33-9d3a-7b21-a000-0000000000c1"
	localBranch  = "0d5f0c33-9d3a-7b21-a000-0000000000b1"
	otherBranch  = "0d5f0c33-9d3a-7b21-a000-0000000000b2"
)

// trialService is testService with ENTITLEMENTS_FOR_NEW_TENANTS on.
func trialService(t *testing.T) (*Service, context.Context) {
	t.Helper()
	s, ctx := testService(t)
	s.UseTrials(7 * 24 * time.Hour)
	return s, ctx
}

func registerWithCompany(t *testing.T, s *Service, ctx context.Context) *model.Tenant {
	t.Helper()
	tn, err := s.Register(ctx, owner, "متجر")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetCompany(ctx, owner, tn.ID, CompanyInput{ID: localCompany, Name: "شركة"}); err != nil {
		t.Fatal(err)
	}
	return tn
}

func TestRegister_StartsATrial(t *testing.T) {
	s, ctx := trialService(t)
	before := time.Now().UTC()
	created, err := s.Register(ctx, owner, "متجر")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.store.TenantByID(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	e := got.Entitlement
	if e == nil || e.TrialEndsAt == nil {
		t.Fatalf("entitlement = %+v, want a trial", e)
	}
	if d := e.TrialEndsAt.Sub(before); d < 7*24*time.Hour-time.Second || d > 7*24*time.Hour+time.Minute {
		t.Errorf("trial lasts %v, want 7 days", d)
	}
	if !e.UpdatesUntil.Equal(*e.TrialEndsAt) {
		t.Errorf("updates until %v, want the trial end", e.UpdatesUntil)
	}
	for _, m := range model.AllModules {
		if want := m != model.ModuleAribLink; slices.Contains(e.Modules, m) != want {
			t.Errorf("module %s granted = %v, want %v", m, !want, want)
		}
	}
	if !reflect.DeepEqual(e.PendingBranch, &model.PendingBranch{PCSlots: 1, AribLinkSlots: 1}) {
		t.Errorf("pending branch = %+v", e.PendingBranch)
	}
	if e.Cloud != nil || got.DBName != "" {
		t.Errorf("a new trial must have no cloud and no central DB: %+v, %q", e.Cloud, got.DBName)
	}
	if got.NamePlaceholder {
		t.Error("a name the merchant typed is not a placeholder")
	}
}

func TestRegister_OneOwnedTenantPerAccount(t *testing.T) {
	s, ctx := trialService(t)
	const callers = 12
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() { _, errs[i] = s.Register(ctx, owner, fmt.Sprintf("متجر %d", i)) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrTenantExists):
			t.Errorf("err = %v, want ErrTenantExists", err)
		}
	}
	if owned, _ := s.store.TenantsByAccount(ctx, owner); won != 1 || len(owned) != 1 {
		t.Fatalf("%d calls succeeded and the account owns %d tenants, want 1 and 1", won, len(owned))
	}
}

// Accounts could own several tenants before. Those keep working; only a new
// one is refused.
func TestRegister_AccountsWithSeveralTenantsKeepWorking(t *testing.T) {
	s, ctx := testService(t)
	first, _, firstBranch := setupTenant(t, s, ctx)
	second, err := s.Register(ctx, owner, "منشأة ثانية")
	if err != nil {
		t.Fatal(err)
	}
	s.UseTrials(7 * 24 * time.Hour)
	if err := s.store.EnsureIndexes(ctx); err != nil {
		t.Fatalf("indexes with an account that owns two tenants: %v", err)
	}

	if _, err := s.Register(ctx, owner, "ثالثة"); !errors.Is(err, ErrTenantExists) {
		t.Fatalf("third tenant: err = %v, want ErrTenantExists", err)
	}
	if list, err := s.Tenants(ctx, owner); err != nil || len(list) != 2 {
		t.Fatalf("tenants = %d, err = %v", len(list), err)
	}
	if _, err := s.BindDevice(ctx, owner, first, firstBranch, "m1", "", ""); err != nil {
		t.Fatal(err)
	}
	// Neither has an entitlement, so both still add branches the old way.
	if _, err := s.SetCompany(ctx, owner, second.ID, CompanyInput{Name: "ش"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if b, err := s.AddBranch(ctx, owner, second.ID, BranchInput{Name: "فرع", Seats: 4}); err != nil || b.Seats != 4 {
			t.Fatalf("old tenant branch = %+v, err = %v", b, err)
		}
	}
}

// A customer of the old system who registers in the console must not get a
// trial that would hide the license they paid for. Migration moves them.
func TestRegister_AccountWithALicenseStaysOnTheOldSystem(t *testing.T) {
	s, ctx := trialService(t)
	if err := s.store.InsertLicense(ctx, &model.License{ID: "lic_1", Key: "K", AccountID: owner, Type: model.LicensePaid, Status: model.LicenseActive}); err != nil {
		t.Fatal(err)
	}
	tn, err := s.Register(ctx, owner, "متجر")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.store.TenantByID(ctx, tn.ID); got.Entitlement != nil {
		t.Fatalf("entitlement = %+v, want none", got.Entitlement)
	}
}

func TestRegister_FlagOffStoresWhatItDidBefore(t *testing.T) {
	s, ctx := testService(t)
	tn, err := s.Register(ctx, owner, "متجر")
	if err != nil {
		t.Fatal(err)
	}
	var doc bson.M
	if err := s.store.Tenants.FindOne(ctx, bson.D{{Key: "_id", Value: tn.ID}}).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"entitlement", "name_placeholder", "one_per_account"} {
		if _, ok := doc[key]; ok {
			t.Errorf("tenant has a new field %q", key)
		}
	}
	if _, err := s.Register(ctx, owner, "ثانية"); err != nil {
		t.Errorf("a second tenant is still allowed with the flag off: %v", err)
	}
}

func TestStartTrial_PlaceholderNameIsReplacedByTheCompany(t *testing.T) {
	s, ctx := trialService(t)
	var wg sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wg.Go(func() {
			tn, err := s.StartTrial(ctx, owner)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = tn.ID
		})
	}
	wg.Wait()
	if len(slices.Compact(ids)) != 1 {
		t.Fatalf("tenants = %v, want the same one for every caller", ids)
	}
	name := func() string {
		tn, err := s.GetBundle(ctx, owner, ids[0])
		if err != nil {
			t.Fatal(err)
		}
		return tn.Tenant.Name
	}
	if name() != PlaceholderName {
		t.Fatalf("name = %q", name())
	}
	if _, err := s.SetCompany(ctx, owner, ids[0], CompanyInput{ID: localCompany, Name: " شركة النور "}); err != nil {
		t.Fatal(err)
	}
	if name() != "شركة النور" {
		t.Fatalf("name after registering the company = %q", name())
	}
	// Only the placeholder is replaced: a later company edit leaves it alone.
	if _, err := s.SetCompany(ctx, owner, ids[0], CompanyInput{Name: "اسم آخر"}); err != nil {
		t.Fatal(err)
	}
	if name() != "شركة النور" {
		t.Fatalf("name after a company edit = %q", name())
	}
}

// A crash between the tenant and its owner row must not lock the owner out.
func TestStartTrial_RestoresAMissingOwnerRow(t *testing.T) {
	s, ctx := trialService(t)
	tn, err := s.StartTrial(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.TenantMembers.DeleteMany(ctx, bson.D{}); err != nil {
		t.Fatal(err)
	}
	if again, err := s.StartTrial(ctx, owner); err != nil || again.ID != tn.ID {
		t.Fatalf("again = %+v, err = %v", again, err)
	}
	if _, err := s.GetBundle(ctx, owner, tn.ID); err != nil {
		t.Fatalf("owner has no access: %v", err)
	}
}

func TestStartTrial_NotForInvitedAccounts(t *testing.T) {
	s, ctx := trialService(t)
	if err := s.store.MarkHasBeenMember(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartTrial(ctx, owner); !errors.Is(err, ErrMembersCannotCreateTenant) {
		t.Fatalf("err = %v", err)
	}
}

func TestAddBranch_ClaimsThePendingBranchOnly(t *testing.T) {
	s, ctx := trialService(t)
	tn, err := s.Register(ctx, owner, "متجر")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddBranch(ctx, owner, tn.ID, BranchInput{Name: "الرئيسي"}); !errors.Is(err, ErrNoCompany) {
		t.Fatalf("branch before company: %v", err)
	}
	if _, err := s.SetCompany(ctx, owner, tn.ID, CompanyInput{ID: localCompany, Name: "شركة"}); err != nil {
		t.Fatal(err)
	}
	b, err := s.AddBranch(ctx, owner, tn.ID, BranchInput{ID: localBranch, Name: "الرئيسي", Phone1: "010", Seats: 50})
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != localBranch || b.CompanyID != localCompany || b.Seats != 1 || b.AribLinkSlots != 1 || b.Phone1 != "010" || b.Status != model.BranchActive {
		t.Errorf("first branch = %+v", b)
	}
	if got, _ := s.store.TenantByID(ctx, tn.ID); got.Entitlement.PendingBranch != nil {
		t.Errorf("pending branch is still there: %+v", got.Entitlement.PendingBranch)
	}
	if _, err := s.AddBranch(ctx, owner, tn.ID, BranchInput{ID: otherBranch, Name: "ثان"}); !errors.Is(err, ErrBranchLimit) {
		t.Fatalf("second branch: err = %v, want ErrBranchLimit", err)
	}
	if all, _ := s.store.BranchesByTenant(ctx, tn.ID); len(all) != 1 {
		t.Fatalf("branches = %d, want 1", len(all))
	}
}

// Sending a branch that already exists is an edit of its details. It used to
// replace the document, which would undo paid slots.
func TestAddBranch_ExistingBranchKeepsWhatWasPaidFor(t *testing.T) {
	s, ctx := trialService(t)
	tn := registerWithCompany(t, s, ctx)
	if _, err := s.AddBranch(ctx, owner, tn.ID, BranchInput{ID: localBranch, Name: "الرئيسي", Phone1: "010", Address: "ش 1"}); err != nil {
		t.Fatal(err)
	}
	synced := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := s.store.Branches.UpdateByID(ctx, localBranch, bson.D{{Key: "$set", Value: bson.D{
		{Key: "seats", Value: 4}, {Key: "ariblink_slots", Value: 3}, {Key: "applied_lines", Value: bson.A{"inv_1:0"}},
		{Key: "last_sync_at", Value: synced}, {Key: "status", Value: model.BranchDeactivated},
	}}}); err != nil {
		t.Fatal(err)
	}
	want, _ := s.store.BranchByID(ctx, localBranch)

	got, err := s.AddBranch(ctx, owner, tn.ID, BranchInput{ID: localBranch, Name: "اسم جديد", Phone1: "011", Seats: 1})
	if err != nil {
		t.Fatal(err)
	}
	want.Name, want.Phone1, want.UpdatedAt = "اسم جديد", "011", got.UpdatedAt
	if !reflect.DeepEqual(got, want) {
		t.Errorf("branch = %+v\nwant     %+v", got, want)
	}
	if stored, _ := s.store.BranchByID(ctx, localBranch); !reflect.DeepEqual(stored, want) {
		t.Errorf("stored = %+v\nwant     %+v", stored, want)
	}
}

func TestAddBranch_RacingClaimsGiveOneBranch(t *testing.T) {
	s, ctx := trialService(t)
	tn := registerWithCompany(t, s, ctx)
	const callers = 10
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() { _, errs[i] = s.AddBranch(ctx, owner, tn.ID, BranchInput{Name: fmt.Sprintf("فرع %d", i)}) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, ErrBranchLimit) {
			t.Errorf("err = %v", err)
		}
	}
	if all, _ := s.store.BranchesByTenant(ctx, tn.ID); won != 1 || len(all) != 1 {
		t.Fatalf("%d calls succeeded, %d branches; want 1 and 1", won, len(all))
	}
}

// The console and old desktops bind through BindDevice. On an entitlement it
// uses the same slots, limits and permission as /v2.
func TestBindDevice_OnAnEntitlement(t *testing.T) {
	s, ctx := trialService(t)
	tn := registerWithCompany(t, s, ctx)
	if _, err := s.AddBranch(ctx, owner, tn.ID, BranchInput{ID: localBranch, Name: "الرئيسي"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetBranchSeats(ctx, localBranch, 2, time.Now()); err != nil {
		t.Fatal(err)
	}
	role := model.TenantRole{ID: "rol_branches", Name: "فروع", Permissions: []string{"branches.manage"}}
	if err := s.store.AddTenantRole(ctx, tn.ID, role); err != nil {
		t.Fatal(err)
	}
	if err := s.store.InsertMember(ctx, &model.TenantMember{ID: "mem_x", TenantID: tn.ID, AccountID: "acc_member", Role: model.RoleMember, RoleID: role.ID}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.BindDevice(ctx, "acc_member", tn.ID, localBranch, "m1", "", ""); !errors.Is(err, entitlement.ErrNotPermitted) {
		t.Fatalf("new PC without devices.activate: %v", err)
	}
	d, err := s.BindDevice(ctx, owner, tn.ID, localBranch, "m1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.BindDevice(ctx, "acc_member", tn.ID, localBranch, "m1", "", ""); err != nil || again.ID != d.ID {
		t.Fatalf("a PC that is active already: %+v, %v", again, err)
	}

	// Two PCs for the last slot: one gets it, neither rolls the other back.
	for range 10 {
		errs := make([]error, 2)
		got := make([]*model.BranchDevice, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { got[i], errs[i] = s.BindDevice(ctx, owner, tn.ID, localBranch, fmt.Sprintf("r%d", i), "", "") })
		}
		wg.Wait()
		winner := slices.IndexFunc(errs, func(err error) bool { return err == nil })
		if winner < 0 || !errors.Is(errs[1-winner], ErrSeatLimit) {
			t.Fatalf("errs = %v, want one winner", errs)
		}
		if err := s.store.ReleaseBranchDevice(ctx, got[winner].ID, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	// A PC in use is not released from here.
	if err := s.ReleaseDevice(ctx, owner, tn.ID, d.ID); !errors.Is(err, ErrReleaseInApp) {
		t.Fatalf("release of a PC in use: %v", err)
	}
}
