package mongostore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// UpsertBranch inserts or fully replaces a branch by its GUID (cloud-minted,
// or adopted from a standalone install on subscribe). To change a branch that
// exists use a field update below: replacing it would undo whatever else
// changed since it was read, such as a slot an invoice just added.
func (s *Store) UpsertBranch(ctx context.Context, b *model.Branch) error {
	_, err := s.Branches.ReplaceOne(ctx,
		bson.D{{Key: "_id", Value: b.ID}}, b, options.Replace().SetUpsert(true))
	return err
}

// BranchByID returns a branch by its GUID.
func (s *Store) BranchByID(ctx context.Context, id string) (*model.Branch, error) {
	var b model.Branch
	err := s.Branches.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&b)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	return &b, err
}

// BranchesByTenant lists a tenant's branches (the app's branch picker).
func (s *Store) BranchesByTenant(ctx context.Context, tenantID string) ([]model.Branch, error) {
	cur, err := s.Branches.Find(ctx,
		bson.D{{Key: "tenant_id", Value: tenantID}},
		options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var out []model.Branch
	return out, cur.All(ctx, &out)
}

// BranchFromPending returns the branch that took the tenant's pending slots.
func (s *Store) BranchFromPending(ctx context.Context, tenantID string) (*model.Branch, error) {
	var b model.Branch
	err := s.Branches.FindOne(ctx, bson.D{{Key: "tenant_id", Value: tenantID}, {Key: "from_pending", Value: true}}).Decode(&b)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	return &b, err
}

// SetBranchStatus activates/deactivates a branch (a licensing event).
func (s *Store) SetBranchStatus(ctx context.Context, id string, status model.BranchStatus, at time.Time) error {
	return s.updateBranch(ctx, id, bson.D{
		{Key: "status", Value: status},
		{Key: "updated_at", Value: at},
	})
}

// SetBranchName renames a branch.
func (s *Store) SetBranchName(ctx context.Context, id, name string, at time.Time) error {
	return s.updateBranch(ctx, id, bson.D{
		{Key: "name", Value: name},
		{Key: "updated_at", Value: at},
	})
}

// BranchContact is a branch's editable contact fields. Empty means unchanged.
type BranchContact struct {
	Phone1, Phone2, Phone3, Address string
}

// SetBranchContact updates the contact fields that are not empty.
func (s *Store) SetBranchContact(ctx context.Context, id string, c BranchContact, at time.Time) error {
	set := bson.D{{Key: "updated_at", Value: at}}
	for _, f := range []bson.E{
		{Key: "phone1", Value: c.Phone1},
		{Key: "phone2", Value: c.Phone2},
		{Key: "phone3", Value: c.Phone3},
		{Key: "address", Value: c.Address},
	} {
		if f.Value != "" {
			set = append(set, f)
		}
	}
	return s.updateBranch(ctx, id, set)
}

// SetBranchSeats changes the per-branch device-seat limit.
func (s *Store) SetBranchSeats(ctx context.Context, id string, seats int, at time.Time) error {
	return s.updateBranch(ctx, id, bson.D{
		{Key: "seats", Value: seats},
		{Key: "updated_at", Value: at},
	})
}

// InsertBranchIfMissing creates a branch unless its id already exists for the
// same tenant, in which case the existing branch is left exactly as it is.
func (s *Store) InsertBranchIfMissing(ctx context.Context, b *model.Branch) error {
	_, err := s.Branches.InsertOne(ctx, b)
	if !IsDuplicateKey(err) {
		return err
	}
	existing, err := s.BranchByID(ctx, b.ID)
	if err != nil {
		return err
	}
	if existing.TenantID != b.TenantID {
		return fmt.Errorf("branch %s belongs to another tenant", b.ID)
	}
	return nil
}

// BranchSlots is a number of slots to add to a branch.
type BranchSlots struct {
	PC              int
	AribLink        int
	DefaultAribLink int // what a branch without a stored AribLink count has now
}

// ApplyBranchSlots adds the slots an invoice line paid for. marker names the
// line, see applyOnce.
func (s *Store) ApplyBranchSlots(ctx context.Context, tenantID, branchID, marker string, add BranchSlots, at time.Time) error {
	set := bson.D{{Key: "updated_at", Value: at}}
	if add.PC > 0 {
		set = append(set, bson.E{Key: "seats", Value: bson.D{{Key: "$add", Value: bson.A{"$seats", add.PC}}}})
	}
	if add.AribLink > 0 {
		current := bson.D{{Key: "$ifNull", Value: bson.A{"$ariblink_slots", add.DefaultAribLink}}}
		set = append(set, bson.E{Key: "ariblink_slots", Value: bson.D{{Key: "$add", Value: bson.A{current, add.AribLink}}}})
	}
	return applyOnce(ctx, s.Branches,
		bson.D{{Key: "_id", Value: branchID}, {Key: "tenant_id", Value: tenantID}},
		"applied_lines", marker, set)
}

// SetBranchLastSync stamps the branch's last completed sync round (gateway
// sync-completed callback). Deliberately leaves updated_at alone — this is
// telemetry, not a registry edit.
func (s *Store) SetBranchLastSync(ctx context.Context, id string, at time.Time) error {
	return s.updateBranch(ctx, id, bson.D{
		{Key: "last_sync_at", Value: at},
	})
}

// DeleteBranchesByTenant removes every branch owned by the tenant, returning
// the count deleted.
func (s *Store) DeleteBranchesByTenant(ctx context.Context, tenantID string) (int64, error) {
	res, err := s.Branches.DeleteMany(ctx, bson.D{{Key: "tenant_id", Value: tenantID}})
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}

func (s *Store) updateBranch(ctx context.Context, id string, set bson.D) error {
	res, err := s.Branches.UpdateByID(ctx, id, bson.D{{Key: "$set", Value: set}})
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		return ErrNotFound
	}
	return nil
}
