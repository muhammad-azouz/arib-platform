package tenant

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
)

// Renaming a branch or editing its contact details while an invoice adds a PC
// slot must not undo the slot, and the edit must not get lost either.
func TestBranchEdits_KeepSlotsAddedByAnInvoice(t *testing.T) {
	s, ctx := testService(t)
	tenantID, _, branchID := setupTenant(t, s, ctx)
	if _, err := s.store.Tenants.UpdateByID(ctx, tenantID, map[string]any{"$set": map[string]any{
		"entitlement": model.Entitlement{Modules: []string{}, UpdatesUntil: time.Now().UTC()},
	}}); err != nil {
		t.Fatal(err)
	}
	before, err := s.store.BranchByID(ctx, branchID)
	if err != nil {
		t.Fatal(err)
	}

	const rounds = 40
	for i := range rounds {
		at := time.Now().UTC().Truncate(time.Millisecond)
		inv := model.Invoice{
			ID: fmt.Sprintf("inv_%d", i), TenantID: tenantID, Status: model.InvoicePaid, PaidAt: &at,
			Lines: []model.InvoiceLine{{Code: model.ItemExtraPC, Qty: 1, BranchID: branchID}},
		}
		if err := s.store.InsertInvoice(ctx, &inv); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 3)
		wg.Go(func() { errs[0] = s.RenameBranch(ctx, owner, tenantID, branchID, fmt.Sprintf("فرع %d", i)) })
		wg.Go(func() {
			errs[1] = s.SetBranchContact(ctx, owner, tenantID, branchID, BranchInput{Phone1: fmt.Sprintf("010%d", i)})
		})
		wg.Go(func() { errs[2] = entitlement.New(s.store).ApplyInvoice(ctx, inv) })
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.store.BranchByID(ctx, branchID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Seats != before.Seats+rounds {
		t.Errorf("PC slots = %d, want %d", got.Seats, before.Seats+rounds)
	}
	if want := fmt.Sprintf("فرع %d", rounds-1); got.Name != want {
		t.Errorf("name = %q, want %q", got.Name, want)
	}
	if want := fmt.Sprintf("010%d", rounds-1); got.Phone1 != want {
		t.Errorf("phone = %q, want %q", got.Phone1, want)
	}
}

// The edit endpoints behave as before: empty contact fields are left alone,
// values are trimmed, and only the edited fields change.
func TestBranchEdits_ChangeOnlyTheirFields(t *testing.T) {
	s, ctx := testService(t)
	tenantID, _, branchID := setupTenant(t, s, ctx)
	want, err := s.store.BranchByID(ctx, branchID)
	if err != nil {
		t.Fatal(err)
	}

	if err := s.RenameBranch(ctx, owner, tenantID, branchID, "  اسم جديد "); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBranchContact(ctx, owner, tenantID, branchID, BranchInput{Phone1: " 0111 ", Phone3: "0333", Address: "  "}); err != nil {
		t.Fatal(err)
	}
	got, err := s.store.BranchByID(ctx, branchID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.UpdatedAt.After(want.UpdatedAt) {
		t.Error("updated_at did not move")
	}
	want.Name, want.Phone1, want.Phone3, want.UpdatedAt = "اسم جديد", "0111", "0333", got.UpdatedAt
	if fmt.Sprintf("%+v", *got) != fmt.Sprintf("%+v", *want) {
		t.Errorf("branch = %+v\nwant     %+v", *got, *want)
	}
	if err := s.RenameBranch(ctx, owner, tenantID, branchID, "   "); err == nil {
		t.Error("an empty name must be refused")
	}
}
