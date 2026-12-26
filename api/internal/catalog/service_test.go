package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// testStore connects to the Mongo given by TEST_MONGO_URI (skips otherwise),
// using a throwaway database dropped on cleanup.
func testStore(t *testing.T) (*mongostore.Store, context.Context) {
	t.Helper()
	uri := os.Getenv("TEST_MONGO_URI")
	if uri == "" {
		t.Skip("TEST_MONGO_URI not set; skipping Mongo integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	store, err := mongostore.Connect(ctx, uri, fmt.Sprintf("arib_catalog_test_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		_ = store.DropDatabase(context.Background())
		_ = store.Close(context.Background())
	})
	return store, ctx
}

func auditRows(t *testing.T, store *mongostore.Store, ctx context.Context) []model.AuditLog {
	t.Helper()
	cur, err := store.Audit.Find(ctx, bson.D{{Key: "action", Value: "catalog.set_price"}})
	if err != nil {
		t.Fatal(err)
	}
	var rows []model.AuditLog
	if err := cur.All(ctx, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestSeed_DefaultPrices(t *testing.T) {
	store, ctx := testStore(t)
	svc := New(store)
	if n, err := svc.Seed(ctx); err != nil || n != 7 {
		t.Fatalf("seed = %d, %v, want 7 items", n, err)
	}
	items, err := svc.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := []struct {
		code   string
		amount int64
	}{
		{"base_package", 400000},
		{"extra_branch", 200000},
		{"extra_pc", 200000},
		{"extra_ariblink", 100000},
		{"updates_year", 100000},
		{"cloud_branch_month", 100000},
		{"cloud_branch_year", 1000000},
	}
	if len(items) != len(want) {
		t.Fatalf("got %d items, want %d: %+v", len(items), len(want), items)
	}
	for i, w := range want {
		it := items[i]
		if it.Amount == nil {
			t.Errorf("%s has no price", it.Code)
			continue
		}
		if it.Code != w.code || *it.Amount != w.amount || it.Currency != "EGP" || it.UpdatedAt.IsZero() {
			t.Errorf("item %d = %+v (amount %d), want %+v in EGP", i, it, *it.Amount, w)
		}
	}
}

func TestSeed_NeverOverwritesAnEditedPrice(t *testing.T) {
	store, ctx := testStore(t)
	svc := New(store)
	if _, err := svc.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	edited, err := svc.SetPrice(ctx, model.ItemBasePackage, 450000, "admin@arib.com")
	if err != nil {
		t.Fatalf("set price: %v", err)
	}
	// An item missing from an older database is still added.
	if _, err := store.CatalogItems.DeleteOne(ctx, bson.D{{Key: "_id", Value: model.ItemUpdatesYear}}); err != nil {
		t.Fatal(err)
	}

	if n, err := svc.Seed(ctx); err != nil || n != 1 {
		t.Fatalf("second seed = %d, %v, want only the missing item", n, err)
	}
	items, err := svc.List(ctx)
	if err != nil || len(items) != 7 {
		t.Fatalf("list = %d items, %v", len(items), err)
	}
	if got := items[0]; *got.Amount != 450000 || !got.UpdatedAt.Equal(edited.UpdatedAt) {
		t.Fatalf("edited item was overwritten: %+v (amount %d)", got, *got.Amount)
	}
}

// An item stored without a price keeps having none, and nothing else is wrong
// with it: seeding only adds what is missing.
func TestSeed_LeavesAnItemWithoutAPriceAlone(t *testing.T) {
	store, ctx := testStore(t)
	svc := New(store)
	if _, err := store.InsertCatalogItemIfMissing(ctx, model.CatalogItem{Code: model.ItemExtraAribLink, Currency: currency}); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.Seed(ctx); err != nil || n != 6 {
		t.Fatalf("seed = %d, %v, want the 6 other items", n, err)
	}
	items, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if it := items[3]; it.Code != model.ItemExtraAribLink || it.Amount != nil {
		t.Errorf("item = %+v, want it without a price", it)
	}
}

func TestSetPrice_AuditsOldAndNew(t *testing.T) {
	store, ctx := testStore(t)
	svc := New(store)
	if _, err := store.InsertCatalogItemIfMissing(ctx, model.CatalogItem{Code: model.ItemExtraAribLink, Currency: currency}); err != nil {
		t.Fatal(err)
	}
	// First price of an item stored without one, then a change of it.
	for _, amount := range []int64{50000, 60000} {
		it, err := svc.SetPrice(ctx, model.ItemExtraAribLink, amount, "admin@arib.com")
		if err != nil || it.Amount == nil || *it.Amount != amount {
			t.Fatalf("set price %d: %+v, %v", amount, it, err)
		}
	}
	// The same price again changes nothing, so there is nothing to log.
	if _, err := svc.SetPrice(ctx, model.ItemExtraAribLink, 60000, "admin@arib.com"); err != nil {
		t.Fatal(err)
	}

	rows := auditRows(t, store, ctx)
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want 2: %+v", len(rows), rows)
	}
	for i, want := range []struct{ old, new any }{{nil, int64(50000)}, {int64(50000), int64(60000)}} {
		r := rows[i]
		if r.Actor != "admin@arib.com" || r.Target != model.ItemExtraAribLink ||
			r.Meta["old_amount"] != want.old || r.Meta["new_amount"] != want.new {
			t.Errorf("audit row %d = %+v, want %v -> %v", i, r, want.old, want.new)
		}
	}
}

func TestSetPrice_Refuses(t *testing.T) {
	store, ctx := testStore(t)
	svc := New(store)
	if _, err := svc.Seed(ctx); err != nil {
		t.Fatal(err)
	}
	for _, amount := range []int64{0, -1} {
		if _, err := svc.SetPrice(ctx, model.ItemBasePackage, amount, "a@b.com"); !errors.Is(err, ErrInvalidAmount) {
			t.Errorf("amount %d: want ErrInvalidAmount, got %v", amount, err)
		}
	}
	if _, err := svc.SetPrice(ctx, "no_such_item", 100, "a@b.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown code: want ErrNotFound, got %v", err)
	}
	if rows := auditRows(t, store, ctx); len(rows) != 0 {
		t.Errorf("refused changes were audited: %+v", rows)
	}
}
