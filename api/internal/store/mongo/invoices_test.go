package mongostore

import (
	"sync"
	"testing"

	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
)

func pendingInvoice(tenantID string) *model.Invoice {
	return &model.Invoice{
		ID: idgen.New("inv"), TenantID: tenantID, Status: model.InvoicePending,
		Lines: []model.InvoiceLine{{Code: model.ItemUpdatesYear, Qty: 1, UnitAmount: 1000_00}},
		Total: 1000_00, Currency: "EGP", CreatedAt: now(), UpdatedAt: now(),
	}
}

func TestInsertInvoice_NumbersAreUniqueUnderConcurrency(t *testing.T) {
	s, ctx := testStore(t)
	const n = 40
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { errs[i] = s.InsertInvoice(ctx, pendingInvoice("tnt_1")) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.InvoicesByTenant(ctx, "tnt_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != n {
		t.Fatalf("stored %d invoices, want %d", len(list), n)
	}
	// Newest first, and with no failures the numbers have no gap.
	for i, inv := range list {
		if want := int64(n - i); inv.Number != want {
			t.Fatalf("list[%d].Number = %d, want %d", i, inv.Number, want)
		}
	}
}
