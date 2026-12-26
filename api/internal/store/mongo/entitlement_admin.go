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

// This file has the writes behind the admin's changes to an entitlement. Each
// is one update of the fields it is about, and applies only while the document
// is still as the caller saw it: an invoice or a PC may change it at any moment.

// ConfirmSlot reports whether a slot number still exists in a branch, or among
// the pending slots when branchID is empty, and counts up SlotRev in the same
// update.
func (s *Store) ConfirmSlot(ctx context.Context, tenantID, branchID string, slot int) (bool, error) {
	coll, match, prefix, count := s.Branches, bson.D{{Key: "_id", Value: branchID}, {Key: "tenant_id", Value: tenantID}}, "", "seats"
	if branchID == "" {
		coll, match, prefix, count = s.Tenants, bson.D{{Key: "_id", Value: tenantID}}, "entitlement.pending_branch.", "pc_slots"
	}
	match = append(match, bson.E{Key: prefix + count, Value: bson.D{{Key: "$gte", Value: slot}}})
	return matched(coll.UpdateOne(ctx, match,
		bson.D{{Key: "$inc", Value: bson.D{{Key: prefix + "slot_rev", Value: int64(1)}}}}))
}

// SlotEdit changes one slot count. From and Rev are what the caller saw.
type SlotEdit struct {
	AribLink bool // which count: AribLink terminals, or PCs
	From, To int
	Rev      int64 // PCs only
	// DefaultAribLink is what a branch without a stored AribLink count has.
	DefaultAribLink int
	Move            *model.SlotMove // stored on the branch the slot leaves
	At              time.Time
}

// guard adds the conditions under which the edit applies.
func (e SlotEdit) guard(match bson.D, prefix, field string) bson.D {
	if !e.AribLink {
		return append(match, bson.E{Key: prefix + field, Value: e.From}, bson.E{Key: prefix + "slot_rev", Value: orMissing(e.Rev, 0)})
	}
	return append(match, bson.E{Key: prefix + field, Value: orMissing(int64(e.From), int64(e.DefaultAribLink))})
}

// orMissing matches v, and a missing field too if that stands for v.
func orMissing(v, missing int64) any {
	if v == missing {
		return bson.D{{Key: "$in", Value: bson.A{v, 0, nil}}}
	}
	return v
}

// ChangeBranchSlots applies e to a branch, reporting false if the branch changed
// since it was read. A slot that is still leaving the branch blocks another
// move, so a move that stopped halfway cannot be forgotten.
func (s *Store) ChangeBranchSlots(ctx context.Context, tenantID, branchID string, e SlotEdit) (bool, error) {
	field := "seats"
	if e.AribLink {
		field = "ariblink_slots"
	}
	match := e.guard(bson.D{{Key: "_id", Value: branchID}, {Key: "tenant_id", Value: tenantID}}, "", field)
	set := bson.D{{Key: field, Value: e.To}, {Key: "updated_at", Value: e.At}}
	if e.Move != nil {
		match = append(match, bson.E{Key: "slot_move", Value: nil})
		set = append(set, bson.E{Key: "slot_move", Value: e.Move})
	}
	return matched(s.Branches.UpdateOne(ctx, match, bson.D{{Key: "$set", Value: set}}))
}

// ChangePendingSlots is ChangeBranchSlots for the pending branch. It does
// nothing once a branch is taking the slots: they are being copied.
func (s *Store) ChangePendingSlots(ctx context.Context, tenantID string, e SlotEdit) (bool, error) {
	const prefix = "entitlement.pending_branch."
	field := "pc_slots"
	if e.AribLink {
		field = "ariblink_slots"
	}
	match := e.guard(bson.D{
		{Key: "_id", Value: tenantID},
		{Key: "entitlement.pending_branch", Value: bson.D{{Key: "$type", Value: "object"}}},
		{Key: prefix + "claim", Value: nil},
	}, prefix, field)
	return matched(s.Tenants.UpdateOne(ctx, match, bson.D{{Key: "$set", Value: bson.D{
		{Key: prefix + field, Value: e.To}, {Key: "updated_at", Value: e.At},
	}}}))
}

// ClearSlotMove records that a moved slot has arrived.
func (s *Store) ClearSlotMove(ctx context.Context, branchID, moveID string, at time.Time) error {
	_, err := s.Branches.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: branchID}, {Key: "slot_move.id", Value: moveID}},
		bson.D{
			{Key: "$unset", Value: bson.D{{Key: "slot_move", Value: ""}}},
			{Key: "$set", Value: bson.D{{Key: "updated_at", Value: at}}},
		})
	return err
}

// SetEntitlementModules replaces the modules and returns the tenant as it was
// before, read in the same operation so an audit record can trust it.
// ErrNotFound means there is no such tenant with an entitlement.
func (s *Store) SetEntitlementModules(ctx context.Context, tenantID string, modules []string, at time.Time) (*model.Tenant, error) {
	return s.changeEntitlement(ctx, tenantID, nil, bson.D{{Key: "$set", Value: bson.D{
		{Key: "entitlement.modules", Value: modules}, {Key: "updated_at", Value: at},
	}}})
}

// SetGrantedVersion changes the granted version from old ("" = none).
// ErrNotFound means it is no longer old.
func (s *Store) SetGrantedVersion(ctx context.Context, tenantID, old, version string, at time.Time) (*model.Tenant, error) {
	var current any = old
	if old == "" {
		current = nil
	}
	return s.changeEntitlement(ctx, tenantID, bson.D{{Key: "entitlement.granted_version", Value: current}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "entitlement.granted_version", Value: version}, {Key: "updated_at", Value: at},
		}}})
}

// MoveTrialEnd moves the end of a running or ended trial to until, together with
// the updates and the free cloud that last as long as the trial. Paid cloud
// stays. None of these dates moves backwards. With mustBeLater a trial that
// already runs until then is not matched. ErrNotFound means nothing matched; a
// tenant that has paid never does.
func (s *Store) MoveTrialEnd(ctx context.Context, tenantID string, until time.Time, mustBeLater bool, at time.Time) (*model.Tenant, error) {
	ends := bson.D{{Key: "$type", Value: "date"}}
	if mustBeLater {
		ends = append(ends, bson.E{Key: "$lt", Value: until})
	}
	freeCloud := bson.D{{Key: "$mergeObjects", Value: bson.A{"$entitlement.cloud", bson.D{
		{Key: "paid_until", Value: laterOf("$entitlement.trial_ends_at", until)},
	}}}}
	return s.changeEntitlement(ctx, tenantID, bson.D{{Key: "entitlement.trial_ends_at", Value: ends}},
		mongo.Pipeline{{{Key: "$set", Value: bson.D{
			{Key: "entitlement.trial_ends_at", Value: laterOf("$entitlement.trial_ends_at", until)},
			{Key: "entitlement.updates_until", Value: laterOf("$entitlement.updates_until", until)},
			{Key: "entitlement.cloud", Value: bson.D{{Key: "$cond", Value: bson.A{
				bson.D{{Key: "$eq", Value: bson.A{"$entitlement.cloud.interval", model.CloudTrial}}},
				freeCloud,
				"$entitlement.cloud",
			}}}},
			{Key: "updated_at", Value: at},
		}}}})
}

func (s *Store) changeEntitlement(ctx context.Context, tenantID string, match bson.D, update any) (*model.Tenant, error) {
	filter := append(bson.D{
		{Key: "_id", Value: tenantID},
		{Key: "entitlement", Value: bson.D{{Key: "$type", Value: "object"}}},
	}, match...)
	var before model.Tenant
	err := s.Tenants.FindOneAndUpdate(ctx, filter, update).Decode(&before)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &before, nil
}

// ReassignTrial makes a PC's used trial the one of this tenant, so the PC may
// work in it again. It returns the record as it was, or ErrNotFound if the PC
// never used a trial.
func (s *Store) ReassignTrial(ctx context.Context, machineID, tenantID, accountID string) (*model.TrialLedger, error) {
	var before model.TrialLedger
	err := s.Trials.FindOneAndUpdate(ctx,
		bson.D{{Key: "_id", Value: machineID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "tenant_id", Value: tenantID}, {Key: "account_id", Value: accountID}}}},
	).Decode(&before)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &before, nil
}

// BranchDevicesSince lists a tenant's active PCs and those released after since,
// newest first.
func (s *Store) BranchDevicesSince(ctx context.Context, tenantID string, since time.Time) ([]model.BranchDevice, error) {
	cur, err := s.BranchDevices.Find(ctx,
		bson.D{{Key: "tenant_id", Value: tenantID}, {Key: "$or", Value: bson.A{
			bson.D{{Key: "status", Value: model.DeviceActive}},
			bson.D{{Key: "released_at", Value: bson.D{{Key: "$gt", Value: since}}}},
		}}},
		options.Find().SetSort(bson.D{{Key: "bound_at", Value: -1}, {Key: "_id", Value: -1}}))
	if err != nil {
		return nil, err
	}
	out := []model.BranchDevice{}
	err = cur.All(ctx, &out)
	return out, err
}

func matched(res *mongo.UpdateResult, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}
