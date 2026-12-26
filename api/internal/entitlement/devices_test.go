package entitlement

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/internal/perm"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/aribpos/license-api/pkg/licensetoken"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// trialStarter stands in for tenant.Service.
type trialStarter struct{ store *mongostore.Store }

func (r trialStarter) StartTrial(ctx context.Context, accountID string) (*model.Tenant, error) {
	t := &model.Tenant{ID: idgen.New("tnt"), AccountID: accountID, Status: model.TenantActive, OnePerAccount: true,
		Entitlement: NewTrial(time.Now().UTC().Add(7 * 24 * time.Hour)), CreatedAt: time.Now().UTC()}
	if err := r.store.InsertTenant(ctx, t); err != nil {
		owned, err := r.store.TenantsByAccount(ctx, accountID)
		if err != nil {
			return nil, err
		}
		t = &owned[0] // another call was first; it may not have added the owner yet
	}
	_, err := r.store.InsertMemberIfAbsent(ctx, &model.TenantMember{ID: idgen.New("mem"), TenantID: t.ID, AccountID: accountID, Role: model.RoleOwner})
	return t, err
}

func testSigner(t *testing.T) *licensetoken.Signer {
	t.Helper()
	xml, err := os.ReadFile("../../pkg/licensetoken/testdata/lease_v2_test_key.xml")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := licensetoken.NewSigner(string(xml))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func testDevices(t *testing.T) (*Devices, *mongostore.Store, context.Context) {
	t.Helper()
	s, ctx := testStore(t)
	return NewDevices(s, testSigner(t), trialStarter{s}), s, ctx
}

const cashierRole = "rol_cashier"

// addTenant creates a paid tenant with branches of two slots each.
func addTenant(t *testing.T, s *mongostore.Store, ctx context.Context, id, owner string, branches ...string) {
	t.Helper()
	at := time.Now().UTC()
	if err := s.InsertTenant(ctx, &model.Tenant{
		ID: id, AccountID: owner, Name: id, Status: model.TenantActive, CreatedAt: at,
		Entitlement: &model.Entitlement{Modules: []string{"pos"}, UpdatesUntil: at.AddDate(1, 0, 0)},
		Roles: []model.TenantRole{
			{ID: "rol_activate", Permissions: []string{perm.DevicesActivate}},
			{ID: cashierRole, Permissions: []string{perm.BranchesView}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	addMember(t, s, ctx, id, owner, model.RoleOwner, "")
	for _, b := range branches {
		if err := s.UpsertBranch(ctx, &model.Branch{ID: b, TenantID: id, Name: "فرع " + b, Seats: 2, Status: model.BranchActive, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
}

func addMember(t *testing.T, s *mongostore.Store, ctx context.Context, tenantID, account string, role model.MemberRole, roleID string, branches ...string) {
	t.Helper()
	if err := s.InsertMember(ctx, &model.TenantMember{ID: idgen.New("mem"), TenantID: tenantID, AccountID: account, Role: role, RoleID: roleID, BranchIDs: branches}); err != nil {
		t.Fatal(err)
	}
}

func addLicense(t *testing.T, s *mongostore.Store, ctx context.Context, account string, typ model.LicenseType, expires *time.Time) {
	t.Helper()
	id := idgen.New("lic")
	if err := s.InsertLicense(ctx, &model.License{ID: id, Key: id, AccountID: account, Type: typ, Status: model.LicenseActive, ExpiresAt: expires}); err != nil {
		t.Fatal(err)
	}
}

func TestBind_NewAccountStartsATrial(t *testing.T) {
	d, s, ctx := testDevices(t)
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			b, err := d.Bind(ctx, "acc_new", BindRequest{PC: pc("m1")})
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = b.Device.ID
		})
	}
	wg.Wait()
	if len(slices.Compact(ids)) != 1 {
		t.Fatalf("bindings = %v, want one", ids)
	}
	b, err := d.Bind(ctx, "acc_new", BindRequest{PC: pc("m1")})
	if err != nil {
		t.Fatal(err)
	}
	if b.Branch != nil || b.Device.BranchID != "" || Trial(*b.Tenant.Entitlement, time.Now()) != TrialActive {
		t.Errorf("binding = %+v", b)
	}

	// Release, sign up again with another email: no second trial, and no empty
	// tenant left behind.
	if err := d.slots.Release(ctx, *b.Device, model.ReleasedByApp); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Bind(ctx, "acc_second", BindRequest{PC: pc("m1")}); !errors.Is(err, ErrTrialUsed) {
		t.Fatalf("second trial on one PC: %v", err)
	}
	if owned, _ := s.TenantsByAccount(ctx, "acc_second"); len(owned) != 0 {
		t.Fatalf("a refused PC created %d tenants", len(owned))
	}
}

func TestBind_WhichTenant(t *testing.T) {
	d, s, ctx := testDevices(t)
	flagOff := NewDevices(s, d.signer, nil)
	past, future := time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Hour)

	addTenant(t, s, ctx, "tnt_a", "acc_a", "a1")
	addTenant(t, s, ctx, "tnt_b", "acc_b", "b1", "b2")
	// Owns one tenant and was invited to another.
	addMember(t, s, ctx, "tnt_b", "acc_a", model.RoleMember, "rol_activate")
	// Invited only.
	addMember(t, s, ctx, "tnt_a", "acc_staff", model.RoleMember, "rol_activate")
	addMember(t, s, ctx, "tnt_a", "acc_cashier", model.RoleMember, cashierRole)
	addMember(t, s, ctx, "tnt_b", "acc_b1", model.RoleMember, "rol_activate", "b1")
	// Invited, with what is left of the old signup trial.
	addMember(t, s, ctx, "tnt_a", "acc_lapsed", model.RoleMember, "rol_activate")
	addLicense(t, s, ctx, "acc_lapsed", model.LicenseTrial, &past)
	// Customers of the old system.
	addLicense(t, s, ctx, "acc_paid", model.LicensePaid, nil)
	addLicense(t, s, ctx, "acc_trial", model.LicenseTrial, &future)
	addMember(t, s, ctx, "tnt_a", "acc_paid", model.RoleMember, "rol_activate")
	if err := s.InsertTenant(ctx, &model.Tenant{ID: "tnt_old", AccountID: "acc_old", Status: model.TenantActive}); err != nil {
		t.Fatal(err)
	}
	addMember(t, s, ctx, "tnt_old", "acc_old", model.RoleOwner, "")
	addMember(t, s, ctx, "tnt_old", "acc_oldstaff", model.RoleMember, "rol_activate")

	for _, tc := range []struct {
		name    string
		account string
		req     BindRequest
		branch  string
		err     error
	}{
		{"owner: own tenant, not the one they were invited to", "acc_a", BindRequest{}, "a1", nil},
		{"owner naming the other tenant", "acc_a", BindRequest{BranchID: "b2"}, "b2", nil},
		{"member", "acc_staff", BindRequest{}, "a1", nil},
		{"member without the permission", "acc_cashier", BindRequest{}, "", ErrNotPermitted},
		{"member of one branch gets that branch", "acc_b1", BindRequest{}, "b1", nil},
		{"member of one branch naming another", "acc_b1", BindRequest{BranchID: "b2"}, "", ErrBranchNotAllowed},
		{"member with a lapsed signup trial", "acc_lapsed", BindRequest{}, "a1", nil},
		{"stranger naming a tenant", "acc_b", BindRequest{TenantID: "tnt_a"}, "", ErrForbidden},
		{"stranger naming a branch", "acc_b", BindRequest{BranchID: "a1"}, "", ErrUnknownBranch},
		{"branch of another tenant than named", "acc_a", BindRequest{TenantID: "tnt_a", BranchID: "b1"}, "", ErrUnknownBranch},
		{"no such branch", "acc_a", BindRequest{BranchID: "nope"}, "", ErrUnknownBranch},
		{"paid license, not migrated", "acc_paid", BindRequest{}, "", ErrNotMigrated},
		{"running old trial, not migrated", "acc_trial", BindRequest{}, "", ErrNotMigrated},
		{"tenant not migrated", "acc_old", BindRequest{}, "", ErrNotMigrated},
		{"tenant not migrated, by name", "acc_old", BindRequest{TenantID: "tnt_old"}, "", ErrNotMigrated},
		{"member of a tenant not migrated", "acc_oldstaff", BindRequest{}, "", ErrNotMigrated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.BranchDevices.DeleteMany(ctx, bson.D{}); err != nil {
				t.Fatal(err)
			}
			tc.req.PC = pc("m1")
			b, err := d.Bind(ctx, tc.account, tc.req)
			if !errors.Is(err, tc.err) || (tc.err == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if err == nil && (b.Device.BranchID != tc.branch || b.Branch.ID != tc.branch) {
				t.Errorf("branch = %q, want %q", b.Device.BranchID, tc.branch)
			}
		})
	}
	if _, err := flagOff.Bind(ctx, "acc_new", BindRequest{PC: pc("m1")}); !errors.Is(err, ErrNotMigrated) {
		t.Errorf("new account with the flag off: %v", err)
	}
}

func TestBind_SeveralBranches(t *testing.T) {
	d, s, ctx := testDevices(t)
	addTenant(t, s, ctx, "tnt_a", "acc_a", "a1", "a2")
	addTenant(t, s, ctx, "tnt_a_second", "acc_a", "x1")

	_, err := d.Bind(ctx, "acc_a", BindRequest{PC: pc("m1")})
	var choose *BranchRequiredError
	if !errors.As(err, &choose) || len(choose.Choices) != 3 {
		t.Fatalf("err = %v, want three choices", err)
	}
	if want := (BranchChoice{TenantID: "tnt_a", TenantName: "tnt_a", BranchID: "a1", BranchName: "فرع a1"}); choose.Choices[0] != want {
		t.Errorf("choice = %+v", choose.Choices[0])
	}
	// Once it has a branch it is not asked again.
	if _, err := d.Bind(ctx, "acc_a", BindRequest{PC: pc("m1"), BranchID: "a2"}); err != nil {
		t.Fatal(err)
	}
	if b, err := d.Bind(ctx, "acc_a", BindRequest{PC: pc("m1")}); err != nil || b.Device.BranchID != "a2" {
		t.Fatalf("again: %+v, %v", b, err)
	}

	// The old desktop cannot ask: it gets the first branch with room, and a
	// tenant whose trial ended comes last.
	fill := func(m, want string) {
		t.Helper()
		b, err := d.Bind(ctx, "acc_a", BindRequest{PC: pc(m), AnyBranch: true})
		if err != nil || b.Device.BranchID != want {
			t.Fatalf("PC %s: %+v, %v; want branch %s", m, b, err, want)
		}
	}
	if _, err := s.Tenants.UpdateByID(ctx, "tnt_a", bson.D{{Key: "$set", Value: bson.D{{Key: "entitlement.trial_ends_at", Value: time.Now().UTC().Add(-time.Hour)}}}}); err != nil {
		t.Fatal(err)
	}
	fill("m2", "x1")
	if _, err := s.Tenants.UpdateByID(ctx, "tnt_a", bson.D{{Key: "$unset", Value: bson.D{{Key: "entitlement.trial_ends_at", Value: ""}}}}); err != nil {
		t.Fatal(err)
	}
	fill("m3", "a1")
	fill("m4", "a1")
	fill("m5", "a2")
	fill("m6", "x1")
	if _, err := d.Bind(ctx, "acc_a", BindRequest{PC: pc("m7"), AnyBranch: true}); !errors.Is(err, ErrSlotLimit) {
		t.Fatalf("all full: %v", err)
	}
}

// A member limited to some branches cannot take the pending branch, because no
// list can name a branch that does not exist yet, nor pull a PC out of a branch
// they have no access to.
func TestBind_BranchLimits(t *testing.T) {
	d, s, ctx := testDevices(t)
	addTenant(t, s, ctx, "tnt_a", "acc_a", "a1", "a2")
	addMember(t, s, ctx, "tnt_a", "acc_a2", model.RoleMember, "rol_activate", "a2")
	if _, err := d.Bind(ctx, "acc_a", BindRequest{PC: pc("m1"), BranchID: "a1"}); err != nil {
		t.Fatal(err)
	}
	for _, req := range []BindRequest{{PC: pc("m1")}, {PC: pc("m1"), BranchID: "a2"}, {PC: pc("m1"), AnyBranch: true}} {
		if _, err := d.Bind(ctx, "acc_a2", req); !errors.Is(err, ErrBranchNotAllowed) {
			t.Errorf("%+v: err = %v, want ErrBranchNotAllowed", req, err)
		}
	}
	if _, err := s.Branches.DeleteMany(ctx, bson.D{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Tenants.UpdateByID(ctx, "tnt_a", bson.D{{Key: "$set", Value: bson.D{{Key: "entitlement.pending_branch", Value: model.PendingBranch{PCSlots: 1}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Bind(ctx, "acc_a2", BindRequest{PC: pc("m2")}); !errors.Is(err, ErrBranchNotAllowed) {
		t.Errorf("pending branch: %v", err)
	}
}

func TestBind_SuspendedTenantAndClosedBranch(t *testing.T) {
	d, s, ctx := testDevices(t)
	addTenant(t, s, ctx, "tnt_a", "acc_a", "a1")
	if err := s.SetBranchStatus(ctx, "a1", model.BranchDeactivated, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, req := range []BindRequest{{PC: pc("m1")}, {PC: pc("m1"), BranchID: "a1"}} {
		if _, err := d.Bind(ctx, "acc_a", req); !errors.Is(err, ErrBranchInactive) {
			t.Errorf("closed branch %+v: %v", req, err)
		}
	}
	if err := s.UpdateTenantStatus(ctx, "tnt_a", model.TenantSuspended, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Bind(ctx, "acc_a", BindRequest{PC: pc("m1")}); !errors.Is(err, ErrSuspended) {
		t.Errorf("suspended: %v", err)
	}
}
