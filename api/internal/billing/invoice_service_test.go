package billing

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const admin = "admin@arib.com"

// seedBuyer stores the price list and a tenant with a company, one branch and
// the given entitlement (nil = still on the old system).
func seedBuyer(t *testing.T, store *mongostore.Store, ctx context.Context, e *model.Entitlement, dbName string) (tenantID, branchID string) {
	t.Helper()
	for _, it := range testPrices() {
		if _, err := store.InsertCatalogItemIfMissing(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	tenantID, branchID = idgen.New("tnt"), idgen.New("branch")
	if err := store.InsertTenant(ctx, &model.Tenant{ID: tenantID, AccountID: "acc_1", Name: "T", Status: model.TenantActive, DBName: dbName, Entitlement: e, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertCompany(ctx, &model.Company{ID: idgen.New("company"), TenantID: tenantID, Name: "C"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertBranch(ctx, &model.Branch{ID: branchID, TenantID: tenantID, Name: "الرئيسي", Seats: 1, Status: model.BranchActive}); err != nil {
		t.Fatal(err)
	}
	return tenantID, branchID
}

func liveEntitlement() *model.Entitlement {
	return &model.Entitlement{Modules: []string{}, UpdatesUntil: time.Now().UTC().Truncate(time.Millisecond)}
}

func issue(t *testing.T, svc *Service, ctx context.Context, tenantID string, lines ...OrderLine) *model.Invoice {
	t.Helper()
	inv, err := svc.IssueInvoice(ctx, tenantID, lines, "", admin)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	return inv
}

func storedInvoice(t *testing.T, store *mongostore.Store, ctx context.Context, id string) model.Invoice {
	t.Helper()
	inv, err := store.InvoiceByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return *inv
}

func TestIssueInvoice_KeepsItsPricesAndChangesNothing(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, branchID := seedBuyer(t, store, ctx, liveEntitlement(), "arib_x")
	svc := New(store, &fakeProvisioner{})
	before, _ := store.TenantByID(ctx, tenantID)
	if list, err := svc.Invoices(ctx, tenantID); err != nil || list == nil || len(list) != 0 {
		t.Fatalf("no invoices yet: %#v, %v, want an empty list (JSON [], not null)", list, err)
	}

	inv := issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemExtraPC, Qty: 2, BranchID: branchID})
	if inv.Number != 1 || inv.Total != 2*pricePC || inv.CreatedBy != admin || inv.Source != "manual_admin" {
		t.Fatalf("invoice = %+v", inv)
	}
	if auditCount(t, store, ctx, "invoice.issue", inv.ID) != 1 {
		t.Fatal("expected one invoice.issue audit row")
	}
	if _, err := catalog.New(store).SetPrice(ctx, model.ItemExtraPC, 9999_00, admin); err != nil {
		t.Fatal(err)
	}
	if got := storedInvoice(t, store, ctx, inv.ID); got.Lines[0].UnitAmount != pricePC || got.Total != 2*pricePC {
		t.Fatalf("a price change reached an issued invoice: %+v", got)
	}
	if later := issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemExtraPC, Qty: 1, BranchID: branchID}); later.Total != 9999_00 || later.Number != 2 {
		t.Fatalf("the next invoice = %+v, want number 2 at the new price", later)
	}
	after, _ := store.TenantByID(ctx, tenantID)
	if b, _ := store.BranchByID(ctx, branchID); !reflect.DeepEqual(before, after) || b.Seats != 1 {
		t.Fatal("issuing an invoice changed what the tenant owns")
	}
}

func TestInvoices_TenantOnOldSystemIsRefused(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, branchID := seedBuyer(t, store, ctx, nil, "")
	prov := &fakeProvisioner{}
	svc := New(store, prov)
	noEntitlement := func(t *testing.T) {
		t.Helper()
		tn, err := store.TenantByID(ctx, tenantID)
		if err != nil || tn.Entitlement != nil {
			t.Fatalf("entitlement = %+v, err = %v; it must not be created", tn.Entitlement, err)
		}
		if b, _ := store.BranchByID(ctx, branchID); b.Seats != 1 {
			t.Fatalf("slots = %d, want 1", b.Seats)
		}
		if len(prov.calls) != 0 {
			t.Fatal("must not provision")
		}
	}

	if _, err := svc.IssueInvoice(ctx, tenantID, []OrderLine{{Code: model.ItemCloudBranchMonth, Qty: 1}}, "", admin); !errors.Is(err, ErrNotMigrated) {
		t.Fatalf("issue: err = %v, want ErrNotMigrated", err)
	}
	if n, _ := store.Invoices.CountDocuments(ctx, bson.D{}); n != 0 {
		t.Fatal("a refused invoice was stored")
	}
	noEntitlement(t)

	// Issued while on the new system, then rolled back before it was paid.
	if err := store.InsertInvoice(ctx, &model.Invoice{ID: "inv_1", TenantID: tenantID, Status: model.InvoicePending,
		Lines: []model.InvoiceLine{{Code: model.ItemCloudBranchMonth, Qty: 1}, {Code: model.ItemExtraPC, Qty: 1, BranchID: branchID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PayInvoice(ctx, "inv_1", admin); !errors.Is(err, ErrNotMigrated) {
		t.Fatalf("pay: err = %v, want ErrNotMigrated", err)
	}
	if got := storedInvoice(t, store, ctx, "inv_1"); got.Status != model.InvoicePending || got.PaidAt != nil {
		t.Fatalf("a refused payment changed the invoice: %+v", got)
	}
	noEntitlement(t)
}

func TestPayInvoice_AppliesAndProvisionsCloud(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, branchID := seedBuyer(t, store, ctx, liveEntitlement(), "")
	prov := &fakeProvisioner{}
	svc := New(store, prov)

	pc := issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemExtraPC, Qty: 1, BranchID: branchID})
	res, err := svc.PayInvoice(ctx, pc.ID, admin)
	if err != nil || res.ApplyErr != "" {
		t.Fatalf("pay: %+v, %v", res, err)
	}
	if res.Provisioned || len(prov.calls) != 0 {
		t.Fatal("an invoice without cloud must not provision")
	}
	if res.Invoice.Status != model.InvoicePaid || res.Invoice.PaidAt == nil || res.Invoice.AppliedAt == nil {
		t.Fatalf("invoice = %+v", res.Invoice)
	}
	if b, _ := store.BranchByID(ctx, branchID); b.Seats != 2 {
		t.Fatalf("slots = %d, want 2", b.Seats)
	}
	if auditCount(t, store, ctx, "invoice.pay", pc.ID) != 1 {
		t.Fatal("expected one invoice.pay audit row")
	}

	cloud := issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemCloudBranchMonth, Qty: 2})
	res, err = svc.PayInvoice(ctx, cloud.ID, admin)
	if err != nil || res.ApplyErr != "" || !res.Provisioned || len(prov.calls) != 1 || prov.calls[0] != tenantID {
		t.Fatalf("pay cloud: %+v, %v, calls %v", res, err, prov.calls)
	}
}

func TestPayInvoice_SkipsProvisionWhenAlreadyProvisioned(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, _ := seedBuyer(t, store, ctx, liveEntitlement(), "arib_already")
	prov := &fakeProvisioner{}
	svc := New(store, prov)
	res, err := svc.PayInvoice(ctx, issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemCloudBranchYear, Qty: 1}).ID, admin)
	if err != nil || res.Provisioned || len(prov.calls) != 0 {
		t.Fatalf("result = %+v, err = %v, calls = %v", res, err, prov.calls)
	}
}

func TestPayInvoice_ProvisionFailureKeepsThePaymentAndCanBeRetried(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, _ := seedBuyer(t, store, ctx, liveEntitlement(), "")
	prov := &fakeProvisioner{failErr: errors.New("shard unavailable")}
	svc := New(store, prov)
	inv := issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemCloudBranchMonth, Qty: 1})

	res, err := svc.PayInvoice(ctx, inv.ID, admin)
	if err != nil || res.Provisioned || res.ProvisionErr != "shard unavailable" || res.ApplyErr != "" {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
	if got := storedInvoice(t, store, ctx, inv.ID); got.Status != model.InvoicePaid || got.AppliedAt == nil {
		t.Fatalf("invoice = %+v", got)
	}
	paid, _ := store.TenantByID(ctx, tenantID)

	prov.failErr = nil
	res, err = svc.RetryInvoice(ctx, inv.ID, admin)
	if err != nil || !res.Provisioned || res.ProvisionErr != "" {
		t.Fatalf("retry = %+v, err = %v", res, err)
	}
	after, _ := store.TenantByID(ctx, tenantID)
	if !after.Entitlement.Cloud.PaidUntil.Equal(paid.Entitlement.Cloud.PaidUntil) {
		t.Fatal("the retry extended cloud again")
	}
}

type failingApplier struct{}

func (failingApplier) ApplyInvoice(context.Context, model.Invoice) error {
	return errors.New("mongo down")
}

func TestPayInvoice_FailedApplyIsVisibleAndCanBeRetried(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, branchID := seedBuyer(t, store, ctx, liveEntitlement(), "")
	prov := &fakeProvisioner{}
	svc := New(store, prov)
	inv := issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemExtraPC, Qty: 1, BranchID: branchID}, OrderLine{Code: model.ItemCloudBranchMonth, Qty: 1})

	working := svc.entitlements
	svc.entitlements = failingApplier{}
	res, err := svc.PayInvoice(ctx, inv.ID, admin)
	if err != nil || res.ApplyErr != "mongo down" || len(prov.calls) != 0 {
		t.Fatalf("result = %+v, err = %v, calls = %v", res, err, prov.calls)
	}
	list, err := svc.Invoices(ctx, tenantID)
	if err != nil || len(list) != 1 || list[0].Status != model.InvoicePaid || list[0].AppliedAt != nil {
		t.Fatalf("list = %+v, err = %v; want it paid and visibly not applied", list, err)
	}
	if _, err := svc.CancelInvoice(ctx, inv.ID, "", admin); !errors.Is(err, ErrInvoiceNotPending) {
		t.Fatalf("cancel: err = %v, want ErrInvoiceNotPending", err)
	}

	svc.entitlements = working
	for range 2 { // the second retry changes nothing
		res, err = svc.RetryInvoice(ctx, inv.ID, admin)
		if err != nil || res.ApplyErr != "" || res.Invoice.AppliedAt == nil {
			t.Fatalf("retry = %+v, err = %v", res, err)
		}
		if b, _ := store.BranchByID(ctx, branchID); b.Seats != 2 {
			t.Fatalf("slots = %d, want 2", b.Seats)
		}
	}
	if got := storedInvoice(t, store, ctx, inv.ID); !got.PaidAt.Equal(*list[0].PaidAt) {
		t.Fatal("the retry moved the payment date")
	}
}

func TestInvoice_PaidAndCancelledAreFinal(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, branchID := seedBuyer(t, store, ctx, liveEntitlement(), "arib_x")
	svc := New(store, &fakeProvisioner{})
	order := OrderLine{Code: model.ItemExtraPC, Qty: 1, BranchID: branchID}

	paid := issue(t, svc, ctx, tenantID, order)
	if _, err := svc.RetryInvoice(ctx, paid.ID, admin); !errors.Is(err, ErrInvoiceNotPaid) {
		t.Fatalf("retry before payment: %v, want ErrInvoiceNotPaid", err)
	}
	if _, err := svc.PayInvoice(ctx, paid.ID, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CancelInvoice(ctx, paid.ID, "", admin); !errors.Is(err, ErrInvoiceNotPending) {
		t.Fatalf("cancel a paid invoice: %v", err)
	}
	if _, err := svc.PayInvoice(ctx, paid.ID, admin); !errors.Is(err, ErrInvoiceNotPending) {
		t.Fatalf("pay twice: %v", err)
	}

	cancelled := issue(t, svc, ctx, tenantID, order)
	inv, err := svc.CancelInvoice(ctx, cancelled.ID, "طلب بالخطأ", admin)
	if err != nil || inv.Status != model.InvoiceCancelled {
		t.Fatalf("cancel: %+v, %v", inv, err)
	}
	if auditCount(t, store, ctx, "invoice.cancel", cancelled.ID) != 1 {
		t.Fatal("expected one invoice.cancel audit row")
	}
	if _, err := svc.PayInvoice(ctx, cancelled.ID, admin); !errors.Is(err, ErrInvoiceNotPending) {
		t.Fatalf("pay a cancelled invoice: %v", err)
	}
	if _, err := svc.RetryInvoice(ctx, cancelled.ID, admin); !errors.Is(err, ErrInvoiceNotPaid) {
		t.Fatalf("retry a cancelled invoice: %v", err)
	}
	if b, _ := store.BranchByID(ctx, branchID); b.Seats != 2 {
		t.Fatalf("slots = %d, want 2 (one paid invoice)", b.Seats)
	}
	for _, call := range []func() error{
		func() error { _, err := svc.PayInvoice(ctx, "inv_missing", admin); return err },
		func() error { _, err := svc.CancelInvoice(ctx, "inv_missing", "", admin); return err },
		func() error { _, err := svc.Invoices(ctx, "tnt_missing"); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing: err = %v, want ErrNotFound", err)
		}
	}
}

// Paying and cancelling at the same moment: exactly one of them wins.
func TestInvoice_PayAndCancelRace(t *testing.T) {
	store, ctx := testStore(t)
	tenantID, branchID := seedBuyer(t, store, ctx, liveEntitlement(), "arib_x")
	svc := New(store, &fakeProvisioner{})
	paid := 0
	for range 20 {
		inv := issue(t, svc, ctx, tenantID, OrderLine{Code: model.ItemExtraPC, Qty: 1, BranchID: branchID})
		var wg sync.WaitGroup
		var pay1, pay2, cancel error
		wg.Go(func() { _, pay1 = svc.PayInvoice(ctx, inv.ID, admin) })
		wg.Go(func() { _, pay2 = svc.PayInvoice(ctx, inv.ID, admin) })
		wg.Go(func() { _, cancel = svc.CancelInvoice(ctx, inv.ID, "", admin) })
		wg.Wait()
		wins := 0
		for _, err := range []error{pay1, pay2, cancel} {
			if err == nil {
				wins++
			} else if !errors.Is(err, ErrInvoiceNotPending) {
				t.Fatal(err)
			}
		}
		if wins != 1 {
			t.Fatalf("%d calls succeeded, want 1", wins)
		}
		if cancel != nil {
			paid++
		}
	}
	if b, _ := store.BranchByID(ctx, branchID); b.Seats != 1+paid {
		t.Fatalf("slots = %d, want %d", b.Seats, 1+paid)
	}
}

// Cloud is one subscription for the whole tenant. An invoice that waited may not
// leave a branch out of it, in whatever order things are paid.
func TestPayInvoice_CloudMustCoverEveryBranch(t *testing.T) {
	month := OrderLine{Code: model.ItemCloudBranchMonth, Qty: 1}
	branch := OrderLine{Code: model.ItemExtraBranch, Qty: 1, BranchName: "جديد"}
	setup := func(e *model.Entitlement) (pay func(want error, inv *model.Invoice), order func(...OrderLine) *model.Invoice) {
		store, ctx := testStore(t)
		tenantID, _ := seedBuyer(t, store, ctx, e, "arib_x")
		svc := New(store, &fakeProvisioner{})
		pay = func(want error, inv *model.Invoice) {
			t.Helper()
			res, err := svc.PayInvoice(ctx, inv.ID, admin)
			if !errors.Is(err, want) || (err == nil && res.ApplyErr != "") {
				t.Fatalf("pay = %+v, %v, want %v", res, err, want)
			}
			if got := storedInvoice(t, store, ctx, inv.ID).Status; (want == nil) != (got == model.InvoicePaid) {
				t.Fatalf("invoice is %s after %v", got, err)
			}
		}
		return pay, func(l ...OrderLine) *model.Invoice { t.Helper(); return issue(t, svc, ctx, tenantID, l...) }
	}
	running := func() *model.Entitlement {
		e := liveEntitlement()
		e.Cloud = &model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: time.Now().UTC().AddDate(0, 0, 20).Truncate(time.Millisecond)}
		return e
	}

	pay, order := setup(liveEntitlement())
	b, c := order(branch), order(month)
	pay(nil, b)
	pay(ErrBranchesChanged, c)
	pay(nil, order(month)) // a new one has both branches

	pay, order = setup(liveEntitlement())
	b, c = order(branch), order(month)
	pay(nil, c)
	pay(ErrBranchesChanged, b)
	pay(nil, order(branch)) // a new one has the days left

	// The period was renewed after the days left were worked out.
	pay, order = setup(running())
	b, c = order(branch), order(month)
	pay(nil, c)
	pay(ErrBranchesChanged, b)

	pay, order = setup(running())
	pay(nil, order(branch, month)) // together it was always right
	pay(nil, order(branch))
	pay(nil, order(month))
}
