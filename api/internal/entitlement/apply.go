package entitlement

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

var (
	// ErrNotMigrated means the tenant has no entitlement: it is still on the
	// old license and bill system.
	ErrNotMigrated = errors.New("tenant has no entitlement; it is still on the old license system")
	// ErrInvoiceNotPaid means only a paid invoice can be applied.
	ErrInvoiceNotPaid = errors.New("invoice is not paid")
)

// Store is the storage ApplyInvoice needs. Each write is one atomic update of
// one document that has no effect when repeated.
type Store interface {
	TenantByID(ctx context.Context, id string) (*model.Tenant, error)
	CompanyByTenant(ctx context.Context, tenantID string) (*model.Company, error)

	ApplyBasePackage(ctx context.Context, tenantID, marker string, updatesUntil, at time.Time) error
	ApplyUpdates(ctx context.Context, tenantID, marker string, updatesUntil, at time.Time) error
	ApplyCloud(ctx context.Context, tenantID, marker string, interval model.CloudInterval, from time.Time, months int, at time.Time) error
	ApplyBranchSlots(ctx context.Context, tenantID, branchID, marker string, add mongostore.BranchSlots, at time.Time) error
	InsertBranchIfMissing(ctx context.Context, b *model.Branch) error
	MarkInvoiceApplied(ctx context.Context, id string, at time.Time) error
}

// Service changes what tenants own.
type Service struct {
	store Store
}

// New builds an entitlement Service.
func New(store Store) *Service { return &Service{store: store} }

// ApplyInvoice grows the tenant's entitlement from a paid invoice. Idempotent.
//
// Production Mongo is a single node without transactions, so this can stop
// between any two lines. It is safe to call again, also while another call is
// running, because:
//   - PaidAt was stored before the first call, and every date counts from it;
//   - each line's effect is stored in one update together with a marker that
//     stops it from happening again;
//   - a new branch's id was fixed on its invoice line;
//   - AppliedAt is written last, so an invoice that has it is complete.
func (s *Service) ApplyInvoice(ctx context.Context, inv model.Invoice) error {
	if inv.Status != model.InvoicePaid || inv.PaidAt == nil {
		return ErrInvoiceNotPaid
	}
	if inv.AppliedAt != nil {
		return nil
	}
	t, err := s.store.TenantByID(ctx, inv.TenantID)
	if err != nil {
		return fmt.Errorf("load tenant: %w", err)
	}
	if t.Entitlement == nil {
		return ErrNotMigrated
	}
	for i, l := range inv.Lines {
		if err := s.applyLine(ctx, inv, i, *inv.PaidAt); err != nil {
			return fmt.Errorf("apply line %d (%s): %w", i+1, l.Code, err)
		}
	}
	return s.store.MarkInvoiceApplied(ctx, inv.ID, now())
}

func (s *Service) applyLine(ctx context.Context, inv model.Invoice, i int, paidAt time.Time) error {
	l := inv.Lines[i]
	marker := fmt.Sprintf("%s:%d", inv.ID, i)
	switch l.Code {
	case model.ItemBasePackage:
		return s.store.ApplyBasePackage(ctx, inv.TenantID, marker, AddMonths(paidAt, 12), now())

	case model.ItemUpdatesYear:
		return s.store.ApplyUpdates(ctx, inv.TenantID, marker, AddMonths(paidAt, 12*l.Qty), now())

	case model.ItemExtraBranch:
		company, err := s.store.CompanyByTenant(ctx, inv.TenantID)
		if err != nil {
			return fmt.Errorf("load company: %w", err)
		}
		return s.store.InsertBranchIfMissing(ctx, &model.Branch{
			ID: l.BranchID, TenantID: inv.TenantID, CompanyID: company.ID, Name: l.BranchName,
			Seats: 1, AribLinkSlots: defaultAribLinkSlots, Status: model.BranchActive,
			CreatedAt: paidAt, UpdatedAt: paidAt,
		})

	case model.ItemExtraPC:
		return s.store.ApplyBranchSlots(ctx, inv.TenantID, l.BranchID, marker, mongostore.BranchSlots{PC: l.Qty}, now())

	case model.ItemExtraAribLink:
		return s.store.ApplyBranchSlots(ctx, inv.TenantID, l.BranchID, marker,
			mongostore.BranchSlots{AribLink: l.Qty, DefaultAribLink: defaultAribLinkSlots}, now())

	case model.ItemCloudBranchMonth, model.ItemCloudBranchYear:
		if l.PeriodEnd != nil {
			return nil // a new branch joining a period that is already paid
		}
		interval, months := model.CloudMonthly, l.Qty
		if l.Code == model.ItemCloudBranchYear {
			interval, months = model.CloudYearly, 12*l.Qty
		}
		// Cloud is billed per branch but is one subscription. All these lines
		// share one marker, so the first one extends it and the rest do nothing.
		return s.store.ApplyCloud(ctx, inv.TenantID, inv.ID+":cloud", interval, paidAt, months, now())

	default:
		return fmt.Errorf("unknown item %q", l.Code)
	}
}

func now() time.Time { return time.Now().UTC() }
