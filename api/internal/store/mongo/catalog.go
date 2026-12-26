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

// InsertCatalogItemIfMissing adds a price list item unless its code already
// exists, in which case nothing changes. Reports whether it was added.
func (s *Store) InsertCatalogItemIfMissing(ctx context.Context, it model.CatalogItem) (bool, error) {
	res, err := s.CatalogItems.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: it.Code}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{
			{Key: "amount", Value: it.Amount},
			{Key: "currency", Value: it.Currency},
			{Key: "updated_at", Value: it.UpdatedAt},
		}}},
		options.UpdateOne().SetUpsert(true))
	if err != nil {
		return false, err
	}
	return res.UpsertedCount > 0, nil
}

// AllCatalogItems returns the whole price list, in no particular order.
func (s *Store) AllCatalogItems(ctx context.Context) ([]model.CatalogItem, error) {
	cur, err := s.CatalogItems.Find(ctx, bson.D{})
	if err != nil {
		return nil, err
	}
	var out []model.CatalogItem
	return out, cur.All(ctx, &out)
}

// SetCatalogAmount changes an item's price and returns the item as it was
// before, read in the same operation so an audit record can trust it.
func (s *Store) SetCatalogAmount(ctx context.Context, code string, amount int64, at time.Time) (*model.CatalogItem, error) {
	var before model.CatalogItem
	err := s.CatalogItems.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: code}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "amount", Value: amount},
			{Key: "updated_at", Value: at},
		}}},
	).Decode(&before)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &before, nil
}
