package mongostore

import (
	"context"
	"errors"
	"time"

	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// InsertInvoice stores a new invoice under the next running number, which it
// writes to inv.Number. If the insert itself fails the number is skipped, not
// reused.
func (s *Store) InsertInvoice(ctx context.Context, inv *model.Invoice) error {
	n, err := s.nextNumber(ctx, "invoice")
	if err != nil {
		return err
	}
	inv.Number = n
	_, err = s.Invoices.InsertOne(ctx, inv)
	return err
}

// nextNumber increments a counter and returns its new value, starting at 1.
func (s *Store) nextNumber(ctx context.Context, counter string) (int64, error) {
	var doc struct {
		Value int64 `bson:"value"`
	}
	err := s.Counters.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: counter}},
		bson.D{{Key: "$inc", Value: bson.D{{Key: "value", Value: int64(1)}}}},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After),
	).Decode(&doc)
	return doc.Value, err
}

// InvoiceByID returns an invoice by id.
func (s *Store) InvoiceByID(ctx context.Context, id string) (*model.Invoice, error) {
	var inv model.Invoice
	err := s.Invoices.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&inv)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	return &inv, err
}

// InvoicesByTenant lists a tenant's invoices, newest first.
func (s *Store) InvoicesByTenant(ctx context.Context, tenantID string) ([]model.Invoice, error) {
	cur, err := s.Invoices.Find(ctx,
		bson.D{{Key: "tenant_id", Value: tenantID}},
		options.Find().SetSort(bson.D{{Key: "number", Value: -1}}))
	if err != nil {
		return nil, err
	}
	out := []model.Invoice{}
	err = cur.All(ctx, &out)
	return out, err
}

// OpenInvoiceByOrder returns the newest invoice for this order that is not
// settled yet: it waits for payment, or was paid and did not take effect.
func (s *Store) OpenInvoiceByOrder(ctx context.Context, tenantID, orderKey string) (*model.Invoice, error) {
	var inv model.Invoice
	err := s.Invoices.FindOne(ctx,
		bson.D{{Key: "tenant_id", Value: tenantID}, {Key: "order_key", Value: orderKey}, {Key: "$or", Value: bson.A{
			bson.D{{Key: "status", Value: model.InvoicePending}},
			bson.D{{Key: "status", Value: model.InvoicePaid}, {Key: "applied_at", Value: nil}},
		}}},
		options.FindOne().SetSort(bson.D{{Key: "number", Value: -1}})).Decode(&inv)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &inv, nil
}

// MarkInvoicePaid moves a pending invoice to paid and records when, returning
// the invoice as stored. ErrNotFound means there is no such pending invoice:
// of two calls at once, or a payment and a cancellation, only one succeeds.
func (s *Store) MarkInvoicePaid(ctx context.Context, id string, at time.Time) (*model.Invoice, error) {
	return s.closeInvoice(ctx, id, bson.D{
		{Key: "status", Value: model.InvoicePaid},
		{Key: "paid_at", Value: at},
		{Key: "updated_at", Value: at},
	})
}

// CancelInvoice moves a pending invoice to cancelled. ErrNotFound means there
// is no such pending invoice.
func (s *Store) CancelInvoice(ctx context.Context, id string, at time.Time) (*model.Invoice, error) {
	return s.closeInvoice(ctx, id, bson.D{
		{Key: "status", Value: model.InvoiceCancelled},
		{Key: "updated_at", Value: at},
	})
}

func (s *Store) closeInvoice(ctx context.Context, id string, set bson.D) (*model.Invoice, error) {
	var inv model.Invoice
	err := s.Invoices.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "status", Value: model.InvoicePending}},
		bson.D{{Key: "$set", Value: set}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&inv)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &inv, nil
}

// MarkInvoiceApplied records that every line of a paid invoice took effect.
// The first time is kept if it is called again.
func (s *Store) MarkInvoiceApplied(ctx context.Context, id string, at time.Time) error {
	_, err := s.Invoices.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "status", Value: model.InvoicePaid}, {Key: "applied_at", Value: nil}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "applied_at", Value: at}, {Key: "updated_at", Value: at}}}})
	return err
}

// applyOnce changes one document unless marker is already in its markers
// array, and adds the marker in the same update. The database runs both as one
// step, so however often and however concurrently it is called, the change
// happens once. set is an aggregation $set stage and may read current values.
// Returns ErrNotFound when match selects no document.
func applyOnce(ctx context.Context, coll *mongo.Collection, match bson.D, markers, marker string, set bson.D) error {
	with := func(cond any) bson.D {
		return append(append(bson.D{}, match...), bson.E{Key: markers, Value: cond})
	}
	set = append(set, bson.E{Key: markers, Value: bson.D{{Key: "$concatArrays", Value: bson.A{
		bson.D{{Key: "$ifNull", Value: bson.A{"$" + markers, bson.A{}}}},
		bson.A{marker},
	}}}})
	res, err := coll.UpdateOne(ctx,
		with(bson.D{{Key: "$ne", Value: marker}}),
		mongo.Pipeline{{{Key: "$set", Value: set}}})
	if err != nil {
		return err
	}
	if res.MatchedCount > 0 {
		return nil
	}
	// Nothing matched: either it was applied before, or match itself fails.
	n, err := coll.CountDocuments(ctx, with(marker))
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
