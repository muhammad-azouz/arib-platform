// Package catalog is the editable price list invoices are built from.
package catalog

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

// Service errors surfaced to the admin HTTP layer.
var (
	ErrInvalidAmount = errors.New("amount must be greater than zero")
	ErrNotFound      = mongostore.ErrNotFound
)

const currency = "EGP"

// defaults is the starting price list, in the order admin sees it. Cloud is per
// branch; its year is already the discounted price.
var defaults = []struct {
	code   string
	amount int64 // minor units
}{
	{model.ItemBasePackage, 4000_00},
	{model.ItemExtraBranch, 2000_00},
	{model.ItemExtraPC, 2000_00},
	{model.ItemExtraAribLink, 1000_00},
	{model.ItemUpdatesYear, 1000_00},
	{model.ItemCloudBranchMonth, 1000_00},
	{model.ItemCloudBranchYear, 10_000_00},
}

// Service reads and edits the price list.
type Service struct {
	store *mongostore.Store
}

// New builds a catalog Service.
func New(store *mongostore.Store) *Service { return &Service{store: store} }

// Seed adds the items that do not exist yet and returns how many it added. It
// never changes an existing item, so it is safe on every boot.
func (s *Service) Seed(ctx context.Context) (int, error) {
	added := 0
	for _, d := range defaults {
		ok, err := s.store.InsertCatalogItemIfMissing(ctx, model.CatalogItem{
			Code: d.code, Amount: &d.amount, Currency: currency, UpdatedAt: time.Now().UTC(),
		})
		if err != nil {
			return added, err
		}
		if ok {
			added++
		}
	}
	return added, nil
}

// List returns the price list in display order.
func (s *Service) List(ctx context.Context) ([]model.CatalogItem, error) {
	items, err := s.store.AllCatalogItems(ctx)
	if err != nil {
		return nil, err
	}
	order := make(map[string]int, len(defaults))
	for i, d := range defaults {
		order[d.code] = i
	}
	slices.SortFunc(items, func(a, b model.CatalogItem) int { return order[a.Code] - order[b.Code] })
	return items, nil
}

// SetPrice changes an item's price (minor units) and records the old and new
// amounts. Issued invoices keep the price they were issued with.
func (s *Service) SetPrice(ctx context.Context, code string, amount int64, actor string) (*model.CatalogItem, error) {
	if amount <= 0 {
		return nil, ErrInvalidAmount
	}
	now := time.Now().UTC().Truncate(time.Millisecond) // Mongo's precision
	before, err := s.store.SetCatalogAmount(ctx, code, amount, now)
	if err != nil {
		return nil, err
	}
	if before.Amount == nil || *before.Amount != amount {
		s.audit(ctx, actor, "catalog.set_price", code, map[string]any{
			"old_amount": before.Amount, "new_amount": amount, "currency": before.Currency,
		})
	}
	after := *before
	after.Amount, after.UpdatedAt = &amount, now
	return &after, nil
}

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
