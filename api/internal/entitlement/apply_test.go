package entitlement

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func testStore(t *testing.T) (*mongostore.Store, context.Context) {
	t.Helper()
	uri := os.Getenv("TEST_MONGO_URI")
	if uri == "" {
		t.Skip("TEST_MONGO_URI not set; skipping Mongo integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	store, err := mongostore.Connect(ctx, uri, fmt.Sprintf("arib_entitlement_test_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := store.EnsureIndexes(ctx); err != nil {
		t.Fatalf("ensure indexes: %v", err)
	}
	t.Cleanup(func() {
		_ = store.DropDatabase(context.Background())
		_ = store.Close(context.Background())
	})
	return store, ctx
}

const (
	testTenant    = "tnt_1"
	mainBranch    = "branch-main"
	newBranch     = "branch-new"
	testInvoiceID = "inv_1"
)

var (
	paidAt    = time.Date(2027, 1, 31, 10, 30, 0, 0, time.UTC)
	trialEnds = paidAt.AddDate(0, 0, 3)
)

// trialEntitlement is a merchant on the free trial, with its free cloud.
func trialEntitlement() *model.Entitlement {
	ends := trialEnds
	return &model.Entitlement{
		Modules: []string{model.ModuleBills}, UpdatesUntil: ends, TrialEndsAt: &ends,
		Cloud: &model.CloudSubscription{Interval: model.CloudTrial, PaidUntil: ends},
	}
}

func paidEntitlement() *model.Entitlement {
	return &model.Entitlement{Modules: []string{model.ModuleBills}, UpdatesUntil: paidAt.AddDate(0, 2, 0)}
}

// reset puts the database back to one tenant with one branch and one paid,
// not yet applied invoice, so every run can start from the same state.
func reset(t *testing.T, s *mongostore.Store, ctx context.Context, e *model.Entitlement, lines ...model.InvoiceLine) model.Invoice {
	t.Helper()
	for _, c := range []*mongo.Collection{s.Tenants, s.Companies, s.Branches, s.BranchDevices, s.Invoices} {
		if _, err := c.DeleteMany(ctx, bson.D{}); err != nil {
			t.Fatal(err)
		}
	}
	created := paidAt.AddDate(0, -1, 0)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.InsertTenant(ctx, &model.Tenant{ID: testTenant, AccountID: "acc_1", Name: "T", Status: model.TenantActive, Entitlement: e, CreatedAt: created, UpdatedAt: created}))
	check(s.UpsertCompany(ctx, &model.Company{ID: "company-1", TenantID: testTenant, Name: "C", CreatedAt: created, UpdatedAt: created}))
	check(s.UpsertBranch(ctx, &model.Branch{ID: mainBranch, TenantID: testTenant, CompanyID: "company-1", Name: "الرئيسي", Phone1: "010", Seats: 1, Status: model.BranchActive, CreatedAt: created, UpdatedAt: created}))
	check(s.InsertBranchDevice(ctx, &model.BranchDevice{ID: "bdv_1", TenantID: testTenant, BranchID: mainBranch, MachineID: "m1", Status: model.DeviceActive, BoundAt: created, LastSeenAt: created}))
	return addPaid(t, s, ctx, testInvoiceID, lines...)
}

func addPaid(t *testing.T, s *mongostore.Store, ctx context.Context, id string, lines ...model.InvoiceLine) model.Invoice {
	t.Helper()
	if err := s.InsertInvoice(ctx, &model.Invoice{ID: id, TenantID: testTenant, Lines: lines, Status: model.InvoicePending, CreatedAt: paidAt, UpdatedAt: paidAt}); err != nil {
		t.Fatal(err)
	}
	inv, err := s.MarkInvoicePaid(ctx, id, paidAt)
	if err != nil {
		t.Fatal(err)
	}
	return *inv
}

// state is everything an invoice can change, without the last-touched times.
type state struct {
	Tenant   model.Tenant
	Branches []model.Branch
	Devices  int64
	Applied  bool
}

func readState(t *testing.T, s *mongostore.Store, ctx context.Context) state {
	t.Helper()
	tn, err := s.TenantByID(ctx, testTenant)
	if err != nil {
		t.Fatal(err)
	}
	branches, err := s.BranchesByTenant(ctx, testTenant)
	if err != nil {
		t.Fatal(err)
	}
	devices, err := s.CountActiveBranchDevices(ctx, mainBranch)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := s.InvoiceByID(ctx, testInvoiceID)
	if err != nil {
		t.Fatal(err)
	}
	tn.UpdatedAt = time.Time{}
	if tn.Entitlement != nil {
		slices.Sort(tn.Entitlement.AppliedLines) // lines of one invoice may finish in any order
	}
	for i := range branches {
		branches[i].UpdatedAt = time.Time{}
		slices.Sort(branches[i].AppliedLines)
	}
	return state{*tn, branches, devices, inv.AppliedAt != nil}
}

func (st state) branch(t *testing.T, id string) model.Branch {
	t.Helper()
	i := slices.IndexFunc(st.Branches, func(b model.Branch) bool { return b.ID == id })
	if i < 0 {
		t.Fatalf("no branch %s in %+v", id, st.Branches)
	}
	return st.Branches[i]
}

func line(code string, qty int) model.InvoiceLine { return model.InvoiceLine{Code: code, Qty: qty} }

func branchLine(code string, qty int, branchID string) model.InvoiceLine {
	return model.InvoiceLine{Code: code, Qty: qty, BranchID: branchID, BranchName: "فرع " + branchID}
}

func remainingDays(branchID string) model.InvoiceLine {
	l := branchLine(model.ItemCloudBranchMonth, 1, branchID)
	from, until := paidAt, paidAt.AddDate(0, 0, 9)
	l.PeriodStart, l.PeriodEnd = &from, &until
	return l
}

func TestApplyInvoice_EachItem(t *testing.T) {
	s, ctx := testStore(t)
	cases := []struct {
		name  string
		e     *model.Entitlement
		lines []model.InvoiceLine
		check func(t *testing.T, before, after state)
	}{
		{"base package ends the trial and keeps what is in use", trialEntitlement(), []model.InvoiceLine{line(model.ItemBasePackage, 1)},
			func(t *testing.T, before, after state) {
				e := after.Tenant.Entitlement
				if e.TrialEndsAt != nil || !e.UpdatesUntil.Equal(paidAt.AddDate(1, 0, 0)) {
					t.Errorf("trial = %v, updates = %v", e.TrialEndsAt, e.UpdatesUntil)
				}
				if !reflect.DeepEqual(before.Branches, after.Branches) || after.Devices != 1 {
					t.Errorf("branches or PCs changed: %+v, %d PCs", after.Branches, after.Devices)
				}
				if !reflect.DeepEqual(before.Tenant.Entitlement.Modules, e.Modules) || !reflect.DeepEqual(before.Tenant.Entitlement.Cloud, e.Cloud) {
					t.Errorf("modules or cloud changed: %+v", e)
				}
			}},
		{"base package keeps a pending first branch", func() *model.Entitlement {
			e := trialEntitlement()
			e.PendingBranch = &model.PendingBranch{PCSlots: 1, AribLinkSlots: 1}
			return e
		}(), []model.InvoiceLine{line(model.ItemBasePackage, 1)},
			func(t *testing.T, before, after state) {
				if !reflect.DeepEqual(after.Tenant.Entitlement.PendingBranch, &model.PendingBranch{PCSlots: 1, AribLinkSlots: 1}) {
					t.Errorf("pending branch = %+v", after.Tenant.Entitlement.PendingBranch)
				}
			}},
		{"extra branch", paidEntitlement(), []model.InvoiceLine{branchLine(model.ItemExtraBranch, 1, newBranch)},
			func(t *testing.T, before, after state) {
				b := after.branch(t, newBranch)
				if b.Name != "فرع "+newBranch || b.Seats != 1 || AribLinkSlots(b) != 1 || b.Status != model.BranchActive ||
					b.CompanyID != "company-1" || b.TenantID != testTenant || !b.CreatedAt.Equal(paidAt) {
					t.Errorf("new branch = %+v", b)
				}
				if !reflect.DeepEqual(before.branch(t, mainBranch), after.branch(t, mainBranch)) || len(after.Branches) != 2 {
					t.Errorf("branches = %+v", after.Branches)
				}
			}},
		{"extra PCs", paidEntitlement(), []model.InvoiceLine{branchLine(model.ItemExtraPC, 2, mainBranch)},
			func(t *testing.T, before, after state) {
				b := after.branch(t, mainBranch)
				if b.Seats != 3 || AribLinkSlots(b) != 1 || b.Phone1 != "010" {
					t.Errorf("branch = %+v", b)
				}
			}},
		{"extra ariblink counts from the default one", paidEntitlement(), []model.InvoiceLine{branchLine(model.ItemExtraAribLink, 2, mainBranch)},
			func(t *testing.T, before, after state) {
				if b := after.branch(t, mainBranch); b.AribLinkSlots != 3 || b.Seats != 1 {
					t.Errorf("branch = %+v", b)
				}
			}},
		{"update years count from the payment", paidEntitlement(), []model.InvoiceLine{line(model.ItemUpdatesYear, 2)},
			func(t *testing.T, before, after state) {
				if got := after.Tenant.Entitlement.UpdatesUntil; !got.Equal(paidAt.AddDate(2, 0, 0)) {
					t.Errorf("updates = %v", got)
				}
			}},
		{"updates never move backwards", func() *model.Entitlement {
			e := trialEntitlement()
			e.UpdatesUntil = paidAt.AddDate(5, 0, 0)
			return e
		}(), []model.InvoiceLine{line(model.ItemBasePackage, 1), line(model.ItemUpdatesYear, 1)},
			func(t *testing.T, before, after state) {
				if got := after.Tenant.Entitlement.UpdatesUntil; !got.Equal(paidAt.AddDate(5, 0, 0)) {
					t.Errorf("updates = %v", got)
				}
			}},
		{"first cloud months, two branches extend once", paidEntitlement(), []model.InvoiceLine{
			branchLine(model.ItemCloudBranchMonth, 1, mainBranch), branchLine(model.ItemCloudBranchMonth, 1, newBranch)},
			func(t *testing.T, before, after state) {
				c := after.Tenant.Entitlement.Cloud
				if c == nil || c.Interval != model.CloudMonthly || !c.PaidUntil.Equal(time.Date(2027, 2, 28, 10, 30, 0, 0, time.UTC)) {
					t.Errorf("cloud = %+v", c)
				}
			}},
		{"early yearly renewal extends the running period", withCloud(model.CloudMonthly, paidAt.AddDate(0, 0, 10)), []model.InvoiceLine{branchLine(model.ItemCloudBranchYear, 1, mainBranch)},
			func(t *testing.T, before, after state) {
				c := after.Tenant.Entitlement.Cloud
				if c.Interval != model.CloudYearly || !c.PaidUntil.Equal(paidAt.AddDate(1, 0, 10)) {
					t.Errorf("cloud = %+v", c)
				}
			}},
		{"lapsed cloud restarts from the payment", withCloud(model.CloudMonthly, paidAt.AddDate(0, -3, 0)), []model.InvoiceLine{branchLine(model.ItemCloudBranchMonth, 2, mainBranch)},
			func(t *testing.T, before, after state) {
				if c := after.Tenant.Entitlement.Cloud; !c.PaidUntil.Equal(AddMonths(paidAt, 2)) {
					t.Errorf("cloud = %+v", c)
				}
			}},
		{"remaining days do not extend cloud", withCloud(model.CloudMonthly, paidAt.AddDate(0, 0, 9)), []model.InvoiceLine{
			branchLine(model.ItemExtraBranch, 1, newBranch), remainingDays(newBranch)},
			func(t *testing.T, before, after state) {
				if !reflect.DeepEqual(before.Tenant.Entitlement.Cloud, after.Tenant.Entitlement.Cloud) || len(after.Branches) != 2 {
					t.Errorf("cloud = %+v, branches = %d", after.Tenant.Entitlement.Cloud, len(after.Branches))
				}
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := reset(t, s, ctx, tc.e, tc.lines...)
			before := readState(t, s, ctx)
			if err := New(s).ApplyInvoice(ctx, inv); err != nil {
				t.Fatal(err)
			}
			after := readState(t, s, ctx)
			if !after.Applied {
				t.Error("AppliedAt is not set")
			}
			tc.check(t, before, after)
		})
	}
}

func withCloud(interval model.CloudInterval, until time.Time) *model.Entitlement {
	e := paidEntitlement()
	e.Cloud = &model.CloudSubscription{Interval: interval, PaidUntil: until}
	return e
}

// everyLine is an invoice with every item on it, some of them twice.
func everyLine() []model.InvoiceLine {
	return []model.InvoiceLine{
		line(model.ItemBasePackage, 1),
		branchLine(model.ItemExtraBranch, 1, newBranch),
		branchLine(model.ItemExtraPC, 2, mainBranch),
		branchLine(model.ItemExtraPC, 1, mainBranch),
		branchLine(model.ItemExtraAribLink, 1, mainBranch),
		line(model.ItemUpdatesYear, 2),
		remainingDays(newBranch),
		branchLine(model.ItemCloudBranchMonth, 3, mainBranch),
		branchLine(model.ItemCloudBranchMonth, 3, newBranch),
	}
}

// applyOnceState is the correct result: everyLine applied once, undisturbed.
func applyOnceState(t *testing.T, s *mongostore.Store, ctx context.Context) state {
	t.Helper()
	inv := reset(t, s, ctx, trialEntitlement(), everyLine()...)
	if err := New(s).ApplyInvoice(ctx, inv); err != nil {
		t.Fatal(err)
	}
	want := readState(t, s, ctx)
	e, b := want.Tenant.Entitlement, want.branch(t, mainBranch)
	if e.TrialEndsAt != nil || !e.UpdatesUntil.Equal(paidAt.AddDate(2, 0, 0)) || !e.Cloud.PaidUntil.Equal(AddMonths(trialEnds, 3)) ||
		b.Seats != 4 || b.AribLinkSlots != 2 || len(want.Branches) != 2 || !want.Applied {
		t.Fatalf("applied once: entitlement %+v, cloud %+v, branches %+v", e, e.Cloud, want.Branches)
	}
	return want
}

func requireState(t *testing.T, s *mongostore.Store, ctx context.Context, want state) {
	t.Helper()
	if got := readState(t, s, ctx); !reflect.DeepEqual(got, want) {
		t.Fatalf("state differs from applying once:\ngot  %+v\n     %+v\nwant %+v\n     %+v", got, got.Tenant.Entitlement, want, want.Tenant.Entitlement)
	}
}

func TestApplyInvoice_TwiceIsTheSameAsOnce(t *testing.T) {
	s, ctx := testStore(t)
	want := applyOnceState(t, s, ctx)
	fresh, err := s.InvoiceByID(ctx, testInvoiceID)
	if err != nil {
		t.Fatal(err)
	}
	stale := *fresh
	stale.AppliedAt = nil // read before the first apply finished
	for _, inv := range []model.Invoice{*fresh, stale} {
		if err := New(s).ApplyInvoice(ctx, inv); err != nil {
			t.Fatal(err)
		}
		requireState(t, s, ctx, want)
	}
}

var errStopped = errors.New("process stopped")

// stoppingStore lets a number of writes through, then fails every call, the
// way the database looks to a process that was killed at that point.
type stoppingStore struct {
	*mongostore.Store
	left int
}

func (s *stoppingStore) write(f func() error) error {
	if s.left == 0 {
		return errStopped
	}
	s.left--
	return f()
}

func (s *stoppingStore) ApplyBasePackage(ctx context.Context, tenantID, marker string, updatesUntil, at time.Time) error {
	return s.write(func() error { return s.Store.ApplyBasePackage(ctx, tenantID, marker, updatesUntil, at) })
}
func (s *stoppingStore) ApplyUpdates(ctx context.Context, tenantID, marker string, updatesUntil, at time.Time) error {
	return s.write(func() error { return s.Store.ApplyUpdates(ctx, tenantID, marker, updatesUntil, at) })
}
func (s *stoppingStore) ApplyCloud(ctx context.Context, tenantID, marker string, interval model.CloudInterval, from time.Time, months int, at time.Time) error {
	return s.write(func() error { return s.Store.ApplyCloud(ctx, tenantID, marker, interval, from, months, at) })
}
func (s *stoppingStore) ApplyBranchSlots(ctx context.Context, tenantID, branchID, marker string, add mongostore.BranchSlots, at time.Time) error {
	return s.write(func() error { return s.Store.ApplyBranchSlots(ctx, tenantID, branchID, marker, add, at) })
}
func (s *stoppingStore) InsertBranchIfMissing(ctx context.Context, b *model.Branch) error {
	return s.write(func() error { return s.Store.InsertBranchIfMissing(ctx, b) })
}
func (s *stoppingStore) MarkInvoiceApplied(ctx context.Context, id string, at time.Time) error {
	return s.write(func() error { return s.Store.MarkInvoiceApplied(ctx, id, at) })
}

// Writes for everyLine: one per line except the remaining-days line, plus
// AppliedAt.
const everyLineWrites = 9

func TestApplyInvoice_StopAfterEveryStepThenRerun(t *testing.T) {
	s, ctx := testStore(t)
	want := applyOnceState(t, s, ctx)
	for stop := 0; stop < everyLineWrites; stop++ {
		t.Run(fmt.Sprintf("after %d writes", stop), func(t *testing.T) {
			inv := reset(t, s, ctx, trialEntitlement(), everyLine()...)
			if err := New(&stoppingStore{Store: s, left: stop}).ApplyInvoice(ctx, inv); !errors.Is(err, errStopped) {
				t.Fatalf("err = %v, want the stop", err)
			}
			if readState(t, s, ctx).Applied {
				t.Fatal("AppliedAt was written before the last step")
			}
			if err := New(s).ApplyInvoice(ctx, inv); err != nil {
				t.Fatal(err)
			}
			requireState(t, s, ctx, want)
		})
	}
	// The count above is the whole run: with one more write nothing stops.
	inv := reset(t, s, ctx, trialEntitlement(), everyLine()...)
	if err := New(&stoppingStore{Store: s, left: everyLineWrites}).ApplyInvoice(ctx, inv); err != nil {
		t.Fatalf("everyLineWrites is too low: %v", err)
	}
	requireState(t, s, ctx, want)
}

func TestApplyInvoice_StoppedAgainAndAgain(t *testing.T) {
	s, ctx := testStore(t)
	want := applyOnceState(t, s, ctx)
	inv := reset(t, s, ctx, trialEntitlement(), everyLine()...)
	for stop := 0; stop < everyLineWrites; stop++ {
		if err := New(&stoppingStore{Store: s, left: stop}).ApplyInvoice(ctx, inv); !errors.Is(err, errStopped) {
			t.Fatalf("stop %d: err = %v", stop, err)
		}
	}
	if err := New(s).ApplyInvoice(ctx, inv); err != nil {
		t.Fatal(err)
	}
	requireState(t, s, ctx, want)
}

func TestApplyInvoice_AtTheSameTime(t *testing.T) {
	s, ctx := testStore(t)
	want := applyOnceState(t, s, ctx)
	for round := range 15 {
		inv := reset(t, s, ctx, trialEntitlement(), everyLine()...)
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Go(func() { errs[i] = New(s).ApplyInvoice(ctx, inv) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		requireState(t, s, ctx, want)
	}
}

// Different invoices paid together must all count.
func TestApplyInvoice_DifferentInvoicesAtTheSameTime(t *testing.T) {
	s, ctx := testStore(t)
	const n = 12
	invoices := []model.Invoice{reset(t, s, ctx, paidEntitlement(), branchLine(model.ItemExtraPC, 1, mainBranch), branchLine(model.ItemCloudBranchYear, 1, mainBranch))}
	for i := 1; i < n; i++ {
		invoices = append(invoices, addPaid(t, s, ctx, fmt.Sprintf("inv_x%d", i), branchLine(model.ItemExtraPC, 1, mainBranch), branchLine(model.ItemCloudBranchYear, 1, mainBranch)))
	}
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { errs[i] = New(s).ApplyInvoice(ctx, invoices[i]) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	got := readState(t, s, ctx)
	if b := got.branch(t, mainBranch); b.Seats != 1+n {
		t.Errorf("PC slots = %d, want %d", b.Seats, 1+n)
	}
	if until := got.Tenant.Entitlement.Cloud.PaidUntil; !until.Equal(paidAt.AddDate(n, 0, 0)) {
		t.Errorf("cloud = %v, want %v", until, paidAt.AddDate(n, 0, 0))
	}
}

func TestApplyInvoice_Refused(t *testing.T) {
	s, ctx := testStore(t)

	t.Run("tenant without an entitlement", func(t *testing.T) {
		inv := reset(t, s, ctx, nil, everyLine()...)
		before := readState(t, s, ctx)
		if err := New(s).ApplyInvoice(ctx, inv); !errors.Is(err, ErrNotMigrated) {
			t.Fatalf("err = %v, want ErrNotMigrated", err)
		}
		requireState(t, s, ctx, before) // no entitlement, branch or slot appeared
	})

	// The service checks first, but the entitlement can be removed (a migration
	// rollback) between that check and the write.
	t.Run("the store never creates an entitlement", func(t *testing.T) {
		reset(t, s, ctx, nil)
		before := readState(t, s, ctx)
		for name, err := range map[string]error{
			"base":    s.ApplyBasePackage(ctx, testTenant, "x", paidAt, paidAt),
			"updates": s.ApplyUpdates(ctx, testTenant, "x", paidAt, paidAt),
			"cloud":   s.ApplyCloud(ctx, testTenant, "x", model.CloudMonthly, paidAt, 1, paidAt),
		} {
			if !errors.Is(err, mongostore.ErrNotFound) {
				t.Errorf("%s: err = %v, want ErrNotFound", name, err)
			}
		}
		requireState(t, s, ctx, before)
	})

	for _, status := range []model.InvoiceStatus{model.InvoicePending, model.InvoiceCancelled} {
		t.Run(string(status)+" invoice", func(t *testing.T) {
			inv := reset(t, s, ctx, trialEntitlement(), everyLine()...)
			before := readState(t, s, ctx)
			inv.Status = status
			if err := New(s).ApplyInvoice(ctx, inv); !errors.Is(err, ErrInvoiceNotPaid) {
				t.Fatalf("err = %v, want ErrInvoiceNotPaid", err)
			}
			requireState(t, s, ctx, before)
		})
	}

	t.Run("slots for another tenant's branch", func(t *testing.T) {
		inv := reset(t, s, ctx, paidEntitlement(), branchLine(model.ItemExtraPC, 1, "branch-other"))
		if err := s.UpsertBranch(ctx, &model.Branch{ID: "branch-other", TenantID: "tnt_2", Seats: 1, Status: model.BranchActive}); err != nil {
			t.Fatal(err)
		}
		if err := New(s).ApplyInvoice(ctx, inv); err == nil {
			t.Fatal("want an error")
		}
		if b, _ := s.BranchByID(ctx, "branch-other"); b.Seats != 1 {
			t.Fatalf("another tenant's branch got %d slots", b.Seats)
		}
		if readState(t, s, ctx).Applied {
			t.Fatal("a failed invoice must stay not applied")
		}
	})
}

// A line that cannot take effect yet leaves the invoice open for a retry.
func TestApplyInvoice_NewBranchWaitsForCompany(t *testing.T) {
	s, ctx := testStore(t)
	inv := reset(t, s, ctx, paidEntitlement(), line(model.ItemUpdatesYear, 1), branchLine(model.ItemExtraBranch, 1, newBranch))
	if _, err := s.DeleteCompanyByTenant(ctx, testTenant); err != nil {
		t.Fatal(err)
	}
	if err := New(s).ApplyInvoice(ctx, inv); err == nil {
		t.Fatal("want an error without a company")
	}
	if readState(t, s, ctx).Applied {
		t.Fatal("must stay not applied")
	}
	if err := s.UpsertCompany(ctx, &model.Company{ID: "company-1", TenantID: testTenant, Name: "C"}); err != nil {
		t.Fatal(err)
	}
	if err := New(s).ApplyInvoice(ctx, inv); err != nil {
		t.Fatal(err)
	}
	if got := readState(t, s, ctx); !got.Applied || len(got.Branches) != 2 {
		t.Fatalf("after the retry: %+v", got)
	}
}
