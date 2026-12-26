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

// InsertBranchDevice creates an active branch-seat binding. The unique partial
// index on (tenant_id, branch_id, machine_id, status=active) rejects
// double-binding the same machine; the seat-count limit is the service layer's job.
func (s *Store) InsertBranchDevice(ctx context.Context, d *model.BranchDevice) error {
	_, err := s.BranchDevices.InsertOne(ctx, d)
	return err
}

// BranchDeviceByID returns a branch-seat binding by id.
func (s *Store) BranchDeviceByID(ctx context.Context, id string) (*model.BranchDevice, error) {
	var d model.BranchDevice
	err := s.BranchDevices.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	return &d, err
}

// ActiveBranchDeviceForMachine returns the active binding of a machine in a
// branch, if any.
func (s *Store) ActiveBranchDeviceForMachine(ctx context.Context, branchID, machineID string) (*model.BranchDevice, error) {
	var d model.BranchDevice
	err := s.BranchDevices.FindOne(ctx, bson.D{
		{Key: "branch_id", Value: branchID},
		{Key: "machine_id", Value: machineID},
		{Key: "status", Value: model.DeviceActive},
	}).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	return &d, err
}

// CountActiveBranchDevices returns how many seats a branch currently uses.
func (s *Store) CountActiveBranchDevices(ctx context.Context, branchID string) (int64, error) {
	return s.BranchDevices.CountDocuments(ctx, bson.D{
		{Key: "branch_id", Value: branchID},
		{Key: "status", Value: model.DeviceActive},
	})
}

// ActiveBranchDevicesByTenant lists the PCs that hold a slot, in any branch or
// waiting for one, oldest first.
func (s *Store) ActiveBranchDevicesByTenant(ctx context.Context, tenantID string) ([]model.BranchDevice, error) {
	cur, err := s.BranchDevices.Find(ctx,
		bson.D{{Key: "tenant_id", Value: tenantID}, {Key: "status", Value: model.DeviceActive}},
		options.Find().SetSort(bson.D{{Key: "bound_at", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var out []model.BranchDevice
	return out, cur.All(ctx, &out)
}

// SetBranchDeviceSlot changes the slot number of an active PC from old ("" =
// none), reporting false if it no longer has that one. A duplicate-key error
// means another PC holds the new number.
func (s *Store) SetBranchDeviceSlot(ctx context.Context, id, old, slotKey string) (bool, error) {
	var current any = old
	if old == "" {
		current = nil // matches a missing field
	}
	res, err := s.BranchDevices.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "status", Value: model.DeviceActive}, {Key: "slot_key", Value: current}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "slot_key", Value: slotKey}}}})
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}

// AppReleasesOfSlot lists when PCs released a slot themselves after since,
// oldest first. Released bindings are kept, so they are the history.
func (s *Store) AppReleasesOfSlot(ctx context.Context, slotKey string, since time.Time) ([]time.Time, error) {
	cur, err := s.BranchDevices.Find(ctx,
		bson.D{
			{Key: "slot_key", Value: slotKey},
			{Key: "released_by", Value: model.ReleasedByApp},
			{Key: "released_at", Value: bson.D{{Key: "$gt", Value: since}}},
		},
		options.Find().SetSort(bson.D{{Key: "released_at", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var rows []model.BranchDevice
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, len(rows))
	for _, d := range rows {
		out = append(out, *d.ReleasedAt)
	}
	return out, nil
}

// PlaceBranchDevice moves a PC that was waiting for its branch onto it. It
// keeps its slot. A PC that is not waiting any more is left alone.
func (s *Store) PlaceBranchDevice(ctx context.Context, id, branchID string) error {
	_, err := s.BranchDevices.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "branch_id", Value: ""}, {Key: "status", Value: model.DeviceActive}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "branch_id", Value: branchID}}}})
	return err
}

// FreeBranchDevice releases an active PC and records who did it, reporting
// whether this call was the one that released it.
func (s *Store) FreeBranchDevice(ctx context.Context, id string, by model.ReleasedBy, at time.Time) (bool, error) {
	res, err := s.BranchDevices.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: id}, {Key: "status", Value: model.DeviceActive}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "status", Value: model.DeviceReleased},
			{Key: "released_at", Value: at},
			{Key: "released_by", Value: by},
		}}})
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}

// BranchDevicesByBranch lists all bindings of a branch, newest first.
func (s *Store) BranchDevicesByBranch(ctx context.Context, branchID string) ([]model.BranchDevice, error) {
	cur, err := s.BranchDevices.Find(ctx,
		bson.D{{Key: "branch_id", Value: branchID}},
		options.Find().SetSort(bson.D{{Key: "bound_at", Value: -1}}))
	if err != nil {
		return nil, err
	}
	var out []model.BranchDevice
	return out, cur.All(ctx, &out)
}

// ReleaseBranchDevice frees a seat.
func (s *Store) ReleaseBranchDevice(ctx context.Context, id string, at time.Time) error {
	res, err := s.BranchDevices.UpdateByID(ctx, id, bson.D{{Key: "$set", Value: bson.D{
		{Key: "status", Value: model.DeviceReleased},
		{Key: "released_at", Value: at},
	}}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteBranchDevicesByTenant removes every seat binding (active or released)
// owned by the tenant, returning the count deleted.
func (s *Store) DeleteBranchDevicesByTenant(ctx context.Context, tenantID string) (int64, error) {
	res, err := s.BranchDevices.DeleteMany(ctx, bson.D{{Key: "tenant_id", Value: tenantID}})
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}

// TouchBranchDeviceSeen updates the heartbeat timestamp.
func (s *Store) TouchBranchDeviceSeen(ctx context.Context, id string, at time.Time) error {
	_, err := s.BranchDevices.UpdateByID(ctx, id, bson.D{{Key: "$set", Value: bson.D{
		{Key: "last_seen_at", Value: at},
	}}})
	return err
}
