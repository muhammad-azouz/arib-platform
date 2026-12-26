package mongostore

import (
	"context"
	"time"

	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Every write here requires the cloud date the caller saw. If the tenant paid
// since, nothing matches and nothing happens.
func ifCloudIs(tenantID string, seen model.CloudSubscription) bson.D {
	return bson.D{
		{Key: "_id", Value: tenantID},
		{Key: "entitlement.cloud.paid_until", Value: seen.PaidUntil},
		{Key: "entitlement.cloud.interval", Value: seen.Interval},
	}
}

// TenantsWithEndedCloud lists tenants that have a central database and whose
// cloud was paid until before now. It may include ones in their grace week.
func (s *Store) TenantsWithEndedCloud(ctx context.Context, now time.Time) ([]model.Tenant, error) {
	cur, err := s.Tenants.Find(ctx, bson.D{
		{Key: "entitlement.cloud.paid_until", Value: bson.D{{Key: "$lt", Value: now}}},
		{Key: "db_name", Value: bson.D{{Key: "$gt", Value: ""}}},
	})
	if err != nil {
		return nil, err
	}
	var out []model.Tenant
	return out, cur.All(ctx, &out)
}

// CloudWarningField is one of the two warnings of model.CloudData.
type CloudWarningField string

const (
	WarningWeek CloudWarningField = "week"
	WarningDay  CloudWarningField = "day"
)

// ClaimCloudWarning reserves a warning for the caller to send. False: somebody
// else has it, or the tenant paid.
func (s *Store) ClaimCloudWarning(ctx context.Context, t *model.Tenant, w CloudWarningField, stoppedAt, at time.Time) (bool, error) {
	filter := ifCloudIs(t.ID, *t.Entitlement.Cloud)
	set := bson.D{{Key: "cloud_data." + string(w), Value: model.CloudWarning{ClaimedAt: at}}}
	change := bson.D{}
	if t.CloudData != nil && t.CloudData.StoppedAt.Equal(stoppedAt) {
		filter = append(filter, bson.E{Key: "cloud_data.stopped_at", Value: stoppedAt}, bson.E{Key: "cloud_data." + string(w), Value: nil})
	} else {
		// The first warning since sync stopped this time; older ones are over.
		filter = append(filter, bson.E{Key: "cloud_data.stopped_at", Value: bson.D{{Key: "$ne", Value: stoppedAt}}})
		set = append(set, bson.E{Key: "cloud_data.stopped_at", Value: stoppedAt})
		other := WarningDay
		if w == WarningDay {
			other = WarningWeek
		}
		change = bson.D{{Key: "$unset", Value: bson.D{{Key: "cloud_data." + string(other), Value: ""}}}}
	}
	return matched(s.Tenants.UpdateOne(ctx, filter, append(change, bson.E{Key: "$set", Value: set})))
}

// EndCloudWarning records that a claimed warning was sent, or, with sent false,
// frees it to be tried again.
func (s *Store) EndCloudWarning(ctx context.Context, tenantID string, w CloudWarningField, claimedAt time.Time, sent bool, at time.Time) error {
	field := "cloud_data." + string(w)
	change := bson.D{{Key: "$unset", Value: bson.D{{Key: field, Value: ""}}}}
	if sent {
		change = bson.D{{Key: "$set", Value: bson.D{{Key: field + ".sent_at", Value: at}}}}
	}
	_, err := s.Tenants.UpdateOne(ctx, bson.D{{Key: "_id", Value: tenantID}, {Key: field + ".claimed_at", Value: claimedAt}}, change)
	return err
}

// ClaimCloudDeletion records that the central database is about to be deleted.
// False: the tenant paid since it was read, and it must not be.
func (s *Store) ClaimCloudDeletion(ctx context.Context, t *model.Tenant, stoppedAt, at time.Time) (bool, error) {
	return matched(s.Tenants.UpdateOne(ctx, ifCloudIs(t.ID, *t.Entitlement.Cloud), bson.D{
		{Key: "$set", Value: bson.D{{Key: "cloud_data.deleting_at", Value: at}, {Key: "cloud_data.deleted_stop", Value: stoppedAt}}},
		{Key: "$unset", Value: bson.D{{Key: "cloud_data.deleted_at", Value: ""}}},
	}))
}

// UndoCloudDeletion takes back a claim after which nothing was deleted. t is the
// tenant as it was before the claim.
func (s *Store) UndoCloudDeletion(ctx context.Context, t *model.Tenant, claimedAt time.Time) error {
	set, unset := bson.D{}, bson.D{}
	put := func(field string, old *time.Time) {
		if old == nil {
			unset = append(unset, bson.E{Key: "cloud_data." + field, Value: ""})
		} else {
			set = append(set, bson.E{Key: "cloud_data." + field, Value: *old})
		}
	}
	old := model.CloudData{}
	if t.CloudData != nil {
		old = *t.CloudData
	}
	put("deleting_at", old.DeletingAt)
	put("deleted_at", old.DeletedAt)
	put("deleted_stop", old.DeletedStop)
	change := bson.D{}
	if len(set) > 0 {
		change = append(change, bson.E{Key: "$set", Value: set})
	}
	if len(unset) > 0 {
		change = append(change, bson.E{Key: "$unset", Value: unset})
	}
	_, err := s.Tenants.UpdateOne(ctx, bson.D{{Key: "_id", Value: t.ID}, {Key: "cloud_data.deleting_at", Value: claimedAt}}, change)
	return err
}

// EndCloudDeletion records that the database is gone.
func (s *Store) EndCloudDeletion(ctx context.Context, tenantID string, at time.Time) error {
	_, err := s.Tenants.UpdateByID(ctx, tenantID, bson.D{{Key: "$set", Value: bson.D{{Key: "cloud_data.deleted_at", Value: at}}}})
	return err
}
