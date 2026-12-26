package billing

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

// Service errors surfaced to the admin HTTP layer.
var (
	ErrInvalidAmount      = errors.New("amount must be greater than zero")
	ErrInvalidPeriod      = errors.New("ends_at must be after starts_at")
	ErrVoidReasonRequired = errors.New("void reason is required")
	ErrBillNotPaid        = errors.New("bill is not paid")
	ErrInvoiceNotPending  = errors.New("invoice is already paid or cancelled")
	ErrInvoiceNotPaid     = entitlement.ErrInvoiceNotPaid
	ErrTotalChanged       = errors.New("the total is no longer what was shown; check the new one and issue again")
	ErrBranchesChanged    = errors.New("this invoice no longer covers every branch with cloud; cancel it and issue a new one")
	ErrNotFound           = mongostore.ErrNotFound
)

const defaultCurrency = "EGP"

// Provisioner is the one tenant.Service method billing needs: assigning a
// central DB the first time a tenant gets a paid bill. Declared here instead
// of importing package tenant directly — tenant depends on billing for
// Derive/SyncAllowed (the sync-token gate), so billing importing tenant back
// would be a cycle. main.go wires the real *tenant.Service in, which already
// satisfies this signature.
type Provisioner interface {
	ProvisionSync(ctx context.Context, tenantID string) (*model.Tenant, error)
}

// invoiceApplier is the one entitlement.Service method billing needs.
type invoiceApplier interface {
	ApplyInvoice(ctx context.Context, inv model.Invoice) error
}

// Service creates and voids bills and reports derived subscription summaries.
// For tenants with an entitlement it issues and settles invoices instead.
type Service struct {
	store        *mongostore.Store
	provisioner  Provisioner
	entitlements invoiceApplier
}

// New builds a billing Service.
func New(store *mongostore.Store, provisioner Provisioner) *Service {
	return &Service{store: store, provisioner: provisioner, entitlements: entitlement.New(store)}
}

// CreateResult is what Create reports back to the admin caller: the bill
// just recorded, whether this call auto-provisioned the tenant's central DB,
// and the tenant's subscription summary immediately after.
type CreateResult struct {
	Bill         *model.Bill
	Provisioned  bool   // true if this call provisioned the tenant's central DB
	ProvisionErr string // set if provisioning was attempted and failed
	Summary      Summary
}

// Create records a paid bill for a tenant. Currency defaults to
// defaultCurrency when empty. If the tenant has no central DB yet, it is
// auto-provisioned; a provisioning failure does not roll back the bill — the
// bill is a record of money already received — the caller sees
// CreateResult.ProvisionErr and the admin UI falls back to the existing
// manual "Provision sync" action.
func (s *Service) Create(ctx context.Context, tenantID string, amount int64, currency string, startsAt, endsAt time.Time, notes, createdBy string) (*CreateResult, error) {
	if amount <= 0 {
		return nil, ErrInvalidAmount
	}
	if !endsAt.After(startsAt) {
		return nil, ErrInvalidPeriod
	}
	if currency == "" {
		currency = defaultCurrency
	}

	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if t.Entitlement != nil {
		return nil, entitlement.ErrManaged // the bill would buy nothing; it takes an invoice
	}

	now := time.Now().UTC()
	b := &model.Bill{
		ID:        idgen.New("bil"),
		TenantID:  tenantID,
		Amount:    amount,
		Currency:  currency,
		StartsAt:  startsAt.UTC(),
		EndsAt:    endsAt.UTC(),
		Status:    model.BillPaid,
		Notes:     notes,
		CreatedBy: createdBy,
		Source:    "manual_admin",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.store.InsertBill(ctx, b); err != nil {
		return nil, err
	}
	s.audit(ctx, createdBy, "bill.create", b.ID, map[string]any{
		"tenant_id": tenantID, "amount": amount, "currency": currency,
		"starts_at": b.StartsAt, "ends_at": b.EndsAt,
	})

	res := &CreateResult{Bill: b}
	if t.DBName == "" {
		if _, err := s.provisioner.ProvisionSync(ctx, tenantID); err != nil {
			res.ProvisionErr = err.Error()
		} else {
			res.Provisioned = true
		}
	}

	bills, err := s.store.BillsByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	res.Summary = Summarize(t, bills, now)
	return res, nil
}

// Void marks a bill void, recording who and why. Bills are append-only —
// this never deletes the document. Voiding a tenant's covering bill
// downgrades its derived subscription state on the next read; that is the
// intended effect of correcting a mis-entered bill.
func (s *Service) Void(ctx context.Context, billID, reason, actor string) error {
	if reason == "" {
		return ErrVoidReasonRequired
	}
	b, err := s.store.BillByID(ctx, billID)
	if err != nil {
		return err
	}
	if b.Status != model.BillPaid {
		return ErrBillNotPaid
	}
	t, err := s.store.TenantByID(ctx, b.TenantID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err == nil && t.Entitlement != nil {
		return entitlement.ErrManaged
	}
	if err := s.store.VoidBill(ctx, billID, reason, time.Now().UTC()); err != nil {
		return err
	}
	s.audit(ctx, actor, "bill.void", billID, map[string]any{
		"tenant_id": b.TenantID, "reason": reason,
	})
	return nil
}

// ListWithSummary returns every bill for a tenant (newest period first) and
// the tenant's current derived subscription Summary.
func (s *Service) ListWithSummary(ctx context.Context, tenantID string) ([]model.Bill, Summary, error) {
	bills, err := s.store.BillsByTenant(ctx, tenantID)
	if err != nil {
		return nil, Summary{}, err
	}
	t, err := s.store.TenantByID(ctx, tenantID)
	if errors.Is(err, ErrNotFound) {
		t = &model.Tenant{} // deleted: its bills are still listed
	} else if err != nil {
		return nil, Summary{}, err
	}
	return bills, Summarize(t, bills, time.Now().UTC()), nil
}

// --- invoices (tenants with an entitlement) ---

// PreviewInvoice prices an order exactly as IssueInvoice does and stores
// nothing.
func (s *Service) PreviewInvoice(ctx context.Context, tenantID string, order []OrderLine) (*model.Invoice, error) {
	prices, buyer, err := s.pricing(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return BuildInvoice(order, prices, buyer, mongoNow())
}

// pricing loads what BuildInvoice needs. The price list is in display order.
func (s *Service) pricing(ctx context.Context, tenantID string) ([]model.CatalogItem, Buyer, error) {
	t, err := s.store.TenantByID(ctx, tenantID)
	if err != nil {
		return nil, Buyer{}, err
	}
	company, err := s.store.CompanyByTenant(ctx, tenantID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, Buyer{}, err
	}
	branches, err := s.store.BranchesByTenant(ctx, tenantID)
	if err != nil {
		return nil, Buyer{}, err
	}
	prices, err := catalog.New(s.store).List(ctx)
	return prices, Buyer{Tenant: t, Company: company, Branches: branches}, err
}

// IssueInvoice prices an order at today's price list and stores it as a
// pending invoice. Nothing the tenant owns changes until it is paid.
func (s *Service) IssueInvoice(ctx context.Context, tenantID string, order []OrderLine, notes, actor string) (*model.Invoice, error) {
	return s.issue(ctx, tenantID, order, nil, notes, actor)
}

// IssueInvoiceAt is IssueInvoice for a total somebody was shown. If a price or
// the days left changed since, it stores nothing and returns ErrTotalChanged.
func (s *Service) IssueInvoiceAt(ctx context.Context, tenantID string, order []OrderLine, total int64, notes, actor string) (*model.Invoice, error) {
	return s.issue(ctx, tenantID, order, &total, notes, actor)
}

func (s *Service) issue(ctx context.Context, tenantID string, order []OrderLine, total *int64, notes, actor string) (*model.Invoice, error) {
	inv, err := s.PreviewInvoice(ctx, tenantID, order)
	if err != nil {
		return nil, err
	}
	if total != nil && *total != inv.Total {
		return nil, ErrTotalChanged
	}
	inv.Notes, inv.CreatedBy, inv.Source, inv.OrderKey = notes, actor, model.InvoiceByAdmin, orderKey(order)
	if err := s.store.InsertInvoice(ctx, inv); err != nil {
		return nil, err
	}
	s.auditInvoice(ctx, actor, "invoice.issue", inv, nil)
	return inv, nil
}

// Invoices lists a tenant's invoices, newest first. A paid one without
// AppliedAt still needs RetryInvoice.
func (s *Service) Invoices(ctx context.Context, tenantID string) ([]model.Invoice, error) {
	if _, err := s.store.TenantByID(ctx, tenantID); err != nil {
		return nil, err
	}
	return s.store.InvoicesByTenant(ctx, tenantID)
}

// SettleResult is what happened to a paid invoice. The payment itself is
// recorded whatever the two errors say; RetryInvoice finishes the rest.
type SettleResult struct {
	Invoice      *model.Invoice
	ApplyErr     string // set if the tenant did not get everything it paid for
	Provisioned  bool   // true if this call provisioned the tenant's central DB
	ProvisionErr string // set if provisioning was attempted and failed
}

// PayInvoice records that a pending invoice was paid now, then gives the
// tenant what it paid for.
func (s *Service) PayInvoice(ctx context.Context, id, actor string) (*SettleResult, error) {
	inv, err := s.store.InvoiceByID(ctx, id)
	if err != nil {
		return nil, err
	}
	// Checked before the payment is recorded: an invoice of a tenant that was
	// moved back to the old system stays pending.
	t, err := s.store.TenantByID(ctx, inv.TenantID)
	if err != nil {
		return nil, err
	}
	if t.Entitlement == nil {
		return nil, ErrNotMigrated
	}
	if inv.Status == model.InvoicePending {
		branches, err := s.store.BranchesByTenant(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		if !coversEveryBranch(inv, t, branches, mongoNow()) {
			return nil, ErrBranchesChanged
		}
	}
	inv, err = s.store.MarkInvoicePaid(ctx, id, mongoNow())
	if errors.Is(err, ErrNotFound) {
		return nil, ErrInvoiceNotPending
	}
	if err != nil {
		return nil, err
	}
	s.auditInvoice(ctx, actor, "invoice.pay", inv, nil)
	return s.settle(ctx, inv)
}

// RetryInvoice finishes a paid invoice whose apply or provisioning failed. On
// a complete invoice it changes nothing.
func (s *Service) RetryInvoice(ctx context.Context, id, actor string) (*SettleResult, error) {
	inv, err := s.store.InvoiceByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if inv.Status != model.InvoicePaid {
		return nil, ErrInvoiceNotPaid
	}
	s.auditInvoice(ctx, actor, "invoice.retry", inv, nil)
	return s.settle(ctx, inv)
}

// settle applies a paid invoice and, if it bought cloud for a tenant without a
// central DB, provisions one.
func (s *Service) settle(ctx context.Context, inv *model.Invoice) (*SettleResult, error) {
	res := &SettleResult{Invoice: inv}
	if err := s.entitlements.ApplyInvoice(ctx, *inv); err != nil {
		res.ApplyErr = err.Error()
		return res, nil
	}
	if applied, err := s.store.InvoiceByID(ctx, inv.ID); err == nil {
		res.Invoice = applied
	}
	if !hasCloud(inv) {
		return res, nil
	}
	t, err := s.store.TenantByID(ctx, inv.TenantID)
	if err != nil {
		res.ProvisionErr = err.Error()
		return res, nil
	}
	if t.DBName == "" {
		if _, err := s.provisioner.ProvisionSync(ctx, inv.TenantID); err != nil {
			res.ProvisionErr = err.Error()
		} else {
			res.Provisioned = true
		}
	}
	return res, nil
}

func hasCloud(inv *model.Invoice) bool {
	return slices.ContainsFunc(inv.Lines, isCloud)
}

// CancelInvoice closes a pending invoice without payment.
func (s *Service) CancelInvoice(ctx context.Context, id, reason, actor string) (*model.Invoice, error) {
	if _, err := s.store.InvoiceByID(ctx, id); err != nil {
		return nil, err
	}
	inv, err := s.store.CancelInvoice(ctx, id, mongoNow())
	if errors.Is(err, ErrNotFound) {
		return nil, ErrInvoiceNotPending
	}
	if err != nil {
		return nil, err
	}
	s.auditInvoice(ctx, actor, "invoice.cancel", inv, map[string]any{"reason": reason})
	return inv, nil
}

func (s *Service) auditInvoice(ctx context.Context, actor, action string, inv *model.Invoice, extra map[string]any) {
	meta := map[string]any{"tenant_id": inv.TenantID, "number": inv.Number, "total": inv.Total, "currency": inv.Currency}
	maps.Copy(meta, extra)
	s.audit(ctx, actor, action, inv.ID, meta)
}

// mongoNow is the current time at the precision Mongo stores, so a value just
// written equals the same value read back.
func mongoNow() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func (s *Service) audit(ctx context.Context, actor, action, target string, meta map[string]any) {
	_ = s.store.InsertAudit(ctx, &model.AuditLog{
		ID:        idgen.New("aud"),
		Actor:     actor,
		Action:    action,
		Target:    target,
		Meta:      meta,
		CreatedAt: time.Now().UTC(),
	})
}
