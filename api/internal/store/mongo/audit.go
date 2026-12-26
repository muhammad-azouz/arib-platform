package mongostore

import (
	"context"

	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// AuditQuery picks audit records. A record matches if it is about any of these
// ids: as its target, or through the tenant or account in its meta.
type AuditQuery struct {
	Targets []string // empty: every record
	Limit   int64
}

// ListAudit returns audit records, newest first.
func (s *Store) ListAudit(ctx context.Context, q AuditQuery) ([]model.AuditLog, error) {
	match := bson.D{}
	if len(q.Targets) > 0 {
		in := bson.D{{Key: "$in", Value: q.Targets}}
		match = bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: "target", Value: in}},
			bson.D{{Key: "meta.tenant_id", Value: in}},
			bson.D{{Key: "meta.account_id", Value: in}},
		}}}
	}
	return findAll[model.AuditLog](ctx, s.Audit, match,
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(q.Limit))
}

// The four below read many documents at once, only to name what an audit record
// is about. Ids that do not exist are left out.

func (s *Store) TenantsByIDs(ctx context.Context, ids []string) ([]model.Tenant, error) {
	return findIDs[model.Tenant](ctx, s.Tenants, ids, "account_id", "name")
}

func (s *Store) AccountsByIDs(ctx context.Context, ids []string) ([]model.Account, error) {
	return findIDs[model.Account](ctx, s.Accounts, ids, "email", "first_name", "last_name")
}

func (s *Store) BranchesByIDs(ctx context.Context, ids []string) ([]model.Branch, error) {
	return findIDs[model.Branch](ctx, s.Branches, ids, "name")
}

// OwnersByIDs maps license and device ids to the account that owns them.
func (s *Store) OwnersByIDs(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, coll := range []*mongo.Collection{s.Licenses, s.Devices} {
		type owned struct {
			ID        string `bson:"_id"`
			AccountID string `bson:"account_id"`
		}
		list, err := findIDs[owned](ctx, coll, ids, "account_id")
		if err != nil {
			return nil, err
		}
		for _, o := range list {
			out[o.ID] = o.AccountID
		}
	}
	return out, nil
}

func findIDs[T any](ctx context.Context, coll *mongo.Collection, ids []string, fields ...string) ([]T, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	only := bson.D{}
	for _, f := range fields {
		only = append(only, bson.E{Key: f, Value: 1})
	}
	return findAll[T](ctx, coll, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: ids}}}}, options.Find().SetProjection(only))
}

func findAll[T any](ctx context.Context, coll *mongo.Collection, match bson.D, opts ...options.Lister[options.FindOptions]) ([]T, error) {
	cur, err := coll.Find(ctx, match, opts...)
	if err != nil {
		return nil, err
	}
	out := []T{}
	err = cur.All(ctx, &out)
	return out, err
}
