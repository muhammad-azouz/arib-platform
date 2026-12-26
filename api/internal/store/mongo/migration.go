package mongostore

import (
	"context"
	"time"

	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// This file has the writes that move a tenant between the two license systems
// (package migrate). The one that matters is GiveEntitlement or, for an account
// without a tenant, InsertTenant: before it the tenant is on the old system,
// after it on the new one.

// GiveEntitlement puts a tenant of the old system on the new one, reporting
// false if it is there already.
func (s *Store) GiveEntitlement(ctx context.Context, tenantID string, e *model.Entitlement, at time.Time) (bool, error) {
	return matched(s.Tenants.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: tenantID}, {Key: "entitlement", Value: nil}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "entitlement", Value: e}, {Key: "updated_at", Value: at}}}}))
}

// TakeEntitlement puts a tenant back on the old system, reporting false if it
// changed since it was read.
func (s *Store) TakeEntitlement(ctx context.Context, t *model.Tenant, at time.Time) (bool, error) {
	return matched(s.Tenants.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: t.ID}, {Key: "updated_at", Value: t.UpdatedAt}, {Key: "entitlement", Value: bson.D{{Key: "$type", Value: "object"}}}},
		bson.D{{Key: "$unset", Value: bson.D{{Key: "entitlement", Value: ""}}}, {Key: "$set", Value: bson.D{{Key: "updated_at", Value: at}}}}))
}

// SwapBranchSeats changes a branch's seats if they are still as the caller saw
// them.
func (s *Store) SwapBranchSeats(ctx context.Context, branchID string, from, to int, at time.Time) (bool, error) {
	return matched(s.Branches.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: branchID}, {Key: "seats", Value: from}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "seats", Value: to}, {Key: "updated_at", Value: at}}}}))
}

// TakeSeatsOnce lowers a branch's seats by n, once per marker. ErrNotFound means
// a PC or an invoice changed the branch since it was read.
func (s *Store) TakeSeatsOnce(ctx context.Context, b *model.Branch, marker string, n int, at time.Time) error {
	return applyOnce(ctx, s.Branches,
		bson.D{{Key: "_id", Value: b.ID}, {Key: "seats", Value: b.Seats}, {Key: "slot_rev", Value: orMissing(b.SlotRev, 0)}},
		"applied_lines", marker, bson.D{
			{Key: "seats", Value: bson.D{{Key: "$subtract", Value: bson.A{"$seats", n}}}},
			{Key: "updated_at", Value: at},
		})
}

// ReplaceCloud changes the cloud subscription if it is still old.
func (s *Store) ReplaceCloud(ctx context.Context, tenantID string, old, to *model.CloudSubscription, at time.Time) (bool, error) {
	match := bson.D{{Key: "_id", Value: tenantID}, {Key: "entitlement", Value: bson.D{{Key: "$type", Value: "object"}}}}
	if old == nil {
		match = append(match, bson.E{Key: "entitlement.cloud", Value: nil})
	} else {
		match = append(match, bson.E{Key: "entitlement.cloud.paid_until", Value: old.PaidUntil}, bson.E{Key: "entitlement.cloud.interval", Value: old.Interval})
	}
	change := bson.D{{Key: "$set", Value: bson.D{{Key: "entitlement.cloud", Value: to}, {Key: "updated_at", Value: at}}}}
	if to == nil {
		change = bson.D{{Key: "$unset", Value: bson.D{{Key: "entitlement.cloud", Value: ""}}}, {Key: "$set", Value: bson.D{{Key: "updated_at", Value: at}}}}
	}
	return matched(s.Tenants.UpdateOne(ctx, match, change))
}

// SetOldBillStatus corrects an invoice that was copied from a bill.
func (s *Store) SetOldBillStatus(ctx context.Context, id string, status model.InvoiceStatus, notes string, at time.Time) error {
	change := bson.D{{Key: "$set", Value: bson.D{{Key: "status", Value: status}, {Key: "notes", Value: notes}, {Key: "updated_at", Value: at}}}}
	if status == model.InvoiceCancelled {
		change = append(change, bson.E{Key: "$unset", Value: bson.D{{Key: "paid_at", Value: ""}}})
	}
	_, err := s.Invoices.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}, {Key: "source", Value: model.InvoiceFromBill}}, change)
	return err
}

// LoadMigration reads a migration record into rec. ErrNotFound if there is none.
func (s *Store) LoadMigration(ctx context.Context, tenantID string, rec any) error {
	err := s.Migrations.FindOne(ctx, bson.D{{Key: "_id", Value: tenantID}}).Decode(rec)
	if err == mongo.ErrNoDocuments {
		return ErrNotFound
	}
	return err
}

// SaveMigration writes a migration record.
func (s *Store) SaveMigration(ctx context.Context, tenantID string, rec any) error {
	_, err := s.Migrations.ReplaceOne(ctx, bson.D{{Key: "_id", Value: tenantID}}, rec, options.Replace().SetUpsert(true))
	return err
}

// ReadyForMigration reports whether the API version that knows entitlements has
// started on this database: it creates the indexes a migration relies on.
func (s *Store) ReadyForMigration(ctx context.Context) (bool, error) {
	specs, err := s.BranchDevices.Indexes().ListSpecifications(ctx)
	for _, i := range specs {
		if i.Name == "tenant_branch_machine_active_unique" {
			return true, err
		}
	}
	return false, err
}
