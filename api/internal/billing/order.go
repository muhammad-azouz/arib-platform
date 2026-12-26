package billing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

// This file has what a merchant can do in the console: order, and turn on the
// free cloud of the trial.

var (
	// ErrNoTrial means free cloud was asked for without a running trial.
	ErrNoTrial = errors.New("free cloud is only for a running trial")
	// ErrCloudExists means the tenant has, or had, paid cloud.
	ErrCloudExists = errors.New("this tenant already has a cloud subscription")
	// ErrProvision means cloud is on but its database is not assigned yet.
	// Asking again retries it.
	ErrProvision = errors.New("cloud is on, but its database could not be assigned")
)

// OrderPendingError means the same thing was ordered before and that invoice is
// not settled yet.
type OrderPendingError struct{ Invoice *model.Invoice }

func (e *OrderPendingError) Error() string {
	return fmt.Sprintf("invoice %d for this order is still open", e.Invoice.Number)
}

// Orderable lists the items the tenant can order now, with their prices, in
// display order. It asks BuildInvoice about each, so it never offers what an
// order would be refused for.
func (s *Service) Orderable(ctx context.Context, tenantID string) ([]model.CatalogItem, error) {
	prices, buyer, err := s.pricing(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if buyer.Tenant.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	try := OrderLine{Qty: 1, BranchName: "-"}
	for _, b := range buyer.Branches {
		if b.Status == model.BranchActive {
			try.BranchID = b.ID
		}
	}
	return slices.DeleteFunc(slices.Clone(prices), func(it model.CatalogItem) bool {
		try.Code = it.Code
		_, err := BuildInvoice([]OrderLine{try}, prices, buyer, mongoNow())
		return err != nil
	}), nil
}

// PlaceOrder stores a merchant's order as a pending invoice, priced by the
// server. total is what they were shown; ErrTotalChanged if it is no longer
// right. While an invoice for the same order is open it returns
// OrderPendingError with that one, so a second click does not order twice.
func (s *Service) PlaceOrder(ctx context.Context, tenantID string, order []OrderLine, total int64, actor string) (*model.Invoice, error) {
	inv, err := s.PreviewInvoice(ctx, tenantID, order)
	if err != nil {
		return nil, err
	}
	inv.CreatedBy, inv.Source, inv.OrderKey = actor, model.InvoiceByConsole, orderKey(order)
	for range 3 {
		open, err := s.store.OpenInvoiceByOrder(ctx, tenantID, inv.OrderKey)
		if err == nil {
			return nil, &OrderPendingError{open}
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if total != inv.Total {
			return nil, ErrTotalChanged
		}
		err = s.store.InsertInvoice(ctx, inv)
		if err == nil {
			s.auditInvoice(ctx, actor, "invoice.issue", inv, map[string]any{"source": inv.Source})
			return inv, nil
		}
		if !mongostore.IsDuplicateKey(err) {
			return nil, err
		}
		// Another request stored it first; the next round finds that one.
	}
	return nil, fmt.Errorf("the open invoices of tenant %s keep changing", tenantID)
}

// orderKey is equal for orders of the same things. The base package is sold
// once, so every order with it has the same key, whatever else is in it.
func orderKey(order []OrderLine) string {
	var lines []string
	for _, o := range order {
		if o.Code == model.ItemBasePackage {
			return o.Code
		}
		lines = append(lines, fmt.Sprintf("%s|%d|%s|%q", o.Code, o.Qty, o.BranchID, strings.TrimSpace(o.BranchName)))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// StartTrialCloud turns on cloud for a tenant on trial, free until the trial
// ends, and assigns its central DB. Repeating it changes nothing, except that it
// retries the DB if that failed before.
func (s *Service) StartTrialCloud(ctx context.Context, tenantID, actor string) error {
	at := mongoNow()
	started := s.store.StartTrialCloud(ctx, tenantID, at)
	if started != nil && !errors.Is(started, ErrNotFound) {
		return started
	}
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return err
	}
	if started != nil {
		switch e := t.Entitlement; {
		case e == nil:
			return ErrNotMigrated
		case e.Cloud != nil && !entitlement.OnTrialCloud(*e):
			return ErrCloudExists
		case !entitlement.TrialCloudActive(*e, at):
			return ErrNoTrial
		}
	} else {
		meta := map[string]any{"tenant_id": tenantID}
		if t.Entitlement != nil && t.Entitlement.Cloud != nil {
			meta["cloud_until"] = t.Entitlement.Cloud.PaidUntil
		}
		s.audit(ctx, actor, "trial.start_cloud", tenantID, meta)
	}
	if t.DBName != "" {
		return nil
	}
	if _, err := s.provisioner.ProvisionSync(ctx, tenantID); err != nil {
		return fmt.Errorf("%w: %w", ErrProvision, err)
	}
	return nil
}

// CanStartTrialCloud reports whether StartTrialCloud has something to do.
func CanStartTrialCloud(t *model.Tenant) bool {
	e, at := t.Entitlement, mongoNow()
	if e == nil {
		return false
	}
	if e.Cloud == nil {
		return entitlement.Trial(*e, at) == entitlement.TrialActive
	}
	return t.DBName == "" && entitlement.TrialCloudActive(*e, at)
}
