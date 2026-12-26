package mongostore

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/aribpos/license-api/internal/idgen"
	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// A tenant, branch or seat written before entitlements existed must read and
// write back without gaining a field, in Mongo or in the JSON the apps see.
func TestDocumentsWithoutEntitlementAreUnchanged(t *testing.T) {
	s, ctx := testStore(t)
	at := now()

	// rewrite inserts doc, decodes it into into, replaces it with what was
	// decoded, and returns the stored document afterwards.
	rewrite := func(coll *mongo.Collection, doc bson.D, into any) bson.D {
		t.Helper()
		if _, err := coll.InsertOne(ctx, doc); err != nil {
			t.Fatalf("insert: %v", err)
		}
		byID := bson.D{{Key: "_id", Value: doc[0].Value}}
		if err := coll.FindOne(ctx, byID).Decode(into); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if _, err := coll.ReplaceOne(ctx, byID, into); err != nil {
			t.Fatalf("replace: %v", err)
		}
		var after bson.D
		if err := coll.FindOne(ctx, byID).Decode(&after); err != nil {
			t.Fatalf("read back: %v", err)
		}
		return after
	}
	when := bson.NewDateTimeFromTime(at)
	cases := []struct {
		name    string
		coll    *mongo.Collection
		doc     bson.D
		into    any
		newKeys []string // JSON keys that must stay absent
	}{
		{"tenant", s.Tenants, bson.D{
			{Key: "_id", Value: "tnt_old"}, {Key: "account_id", Value: "acc_1"},
			{Key: "name", Value: "متجر"}, {Key: "status", Value: "active"},
			{Key: "created_at", Value: when}, {Key: "updated_at", Value: when},
			{Key: "rollout_at", Value: when},
		}, &model.Tenant{}, []string{"Entitlement"}},
		{"branch", s.Branches, bson.D{
			{Key: "_id", Value: "branch-old"}, {Key: "tenant_id", Value: "tnt_old"},
			{Key: "company_id", Value: "cmp"}, {Key: "name", Value: "فرع"},
			{Key: "seats", Value: int32(2)}, {Key: "status", Value: "active"},
			{Key: "created_at", Value: when}, {Key: "updated_at", Value: when},
		}, &model.Branch{}, []string{"AribLinkSlots"}},
		{"branch device", s.BranchDevices, bson.D{
			{Key: "_id", Value: "bdv_old"}, {Key: "tenant_id", Value: "tnt_old"},
			{Key: "branch_id", Value: "branch-old"}, {Key: "machine_id", Value: "m1"},
			{Key: "status", Value: "active"},
			{Key: "bound_at", Value: when}, {Key: "last_seen_at", Value: when},
		}, &model.BranchDevice{}, []string{"ReleasedBy"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if after := rewrite(tc.coll, tc.doc, tc.into); !reflect.DeepEqual(after, tc.doc) {
				t.Fatalf("document changed:\nbefore %v\nafter  %v", tc.doc, after)
			}
			out, err := json.Marshal(tc.into)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range tc.newKeys {
				if strings.Contains(string(out), key) {
					t.Fatalf("JSON gained %s: %s", key, out)
				}
			}
		})
	}
}

func TestTenantEntitlementRoundTrip(t *testing.T) {
	s, ctx := testStore(t)
	at := now()
	trialEnds := at.AddDate(0, 0, 7)
	want := &model.Entitlement{
		Modules:        []string{model.ModuleBills, model.ModuleInventory},
		UpdatesUntil:   at.AddDate(1, 0, 0),
		TrialEndsAt:    &trialEnds,
		GrantedVersion: "2.10.0",
		Cloud:          &model.CloudSubscription{Interval: model.CloudYearly, PaidUntil: at.AddDate(1, 0, 0)},
		PendingBranch:  &model.PendingBranch{PCSlots: 2, AribLinkSlots: 1},
	}
	tn := &model.Tenant{
		ID: idgen.New("tnt"), AccountID: "acc_1", Name: "T", Status: model.TenantActive,
		CreatedAt: at, UpdatedAt: at, Entitlement: want,
	}
	if err := s.InsertTenant(ctx, tn); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, err := s.TenantByID(ctx, tn.ID)
	if err != nil {
		t.Fatalf("byID: %v", err)
	}
	if !reflect.DeepEqual(got.Entitlement, want) {
		t.Fatalf("entitlement = %+v, want %+v", got.Entitlement, want)
	}
}

// branchDeviceIndexKeys returns the branch_devices indexes as name -> fields.
func branchDeviceIndexKeys(t *testing.T, s *Store) map[string]string {
	t.Helper()
	specs, err := s.BranchDevices.Indexes().ListSpecifications(t.Context())
	if err != nil {
		t.Fatalf("list indexes: %v", err)
	}
	out := map[string]string{}
	for _, sp := range specs {
		elems, err := sp.KeysDocument.Elements()
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, e := range elems {
			keys = append(keys, e.Key())
		}
		out[sp.Name] = strings.Join(keys, ",")
	}
	return out
}

// createOldBranchDeviceIndex puts back the unique index as it was before the
// license redesign, the way it exists on production today.
func createOldBranchDeviceIndex(t *testing.T, s *Store) {
	t.Helper()
	_, err := s.BranchDevices.Indexes().CreateOne(t.Context(), mongo.IndexModel{
		Keys: bson.D{{Key: "branch_id", Value: 1}, {Key: "machine_id", Value: 1}},
		Options: options.Index().
			SetName("branch_machine_active_unique").
			SetUnique(true).
			SetPartialFilterExpression(bson.D{{Key: "status", Value: "active"}}),
	})
	if err != nil {
		t.Fatalf("create old index: %v", err)
	}
}

func seatDevice(tenantID, branchID, machineID string) *model.BranchDevice {
	at := now()
	return &model.BranchDevice{
		ID: idgen.New("bdv"), TenantID: tenantID, BranchID: branchID, MachineID: machineID,
		Status: model.DeviceActive, BoundAt: at, LastSeenAt: at,
	}
}

func TestEnsureIndexes_ReplacesOldBranchDeviceIndex(t *testing.T) {
	s, ctx := testStore(t)

	// Rebuild the database production has: old unique index, live seats, no
	// new index.
	if err := s.BranchDevices.Drop(ctx); err != nil {
		t.Fatal(err)
	}
	createOldBranchDeviceIndex(t, s)
	for _, d := range []*model.BranchDevice{
		seatDevice("tnt_1", "branch-1", "m1"),
		seatDevice("tnt_1", "branch-1", "m2"),
		seatDevice("tnt_2", "branch-2", "m1"),
	} {
		if err := s.InsertBranchDevice(ctx, d); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	for boot := 1; boot <= 3; boot++ {
		if err := s.EnsureIndexes(ctx); err != nil {
			t.Fatalf("boot %d: %v", boot, err)
		}
		idx := branchDeviceIndexKeys(t, s)
		if _, ok := idx["branch_machine_active_unique"]; ok {
			t.Fatalf("boot %d: old index still there: %v", boot, idx)
		}
		if got := idx["tenant_branch_machine_active_unique"]; got != "tenant_id,branch_id,machine_id" {
			t.Fatalf("boot %d: new index keys = %q", boot, got)
		}
		// An older build started in between (a rollback) puts the old index
		// back; the next boot must clean it up again.
		if boot == 2 {
			createOldBranchDeviceIndex(t, s)
		}
	}

	if n, err := s.BranchDevices.CountDocuments(ctx, bson.D{}); err != nil || n != 3 {
		t.Fatalf("seats after the swap = %d, err=%v, want 3", n, err)
	}
	if err := s.InsertBranchDevice(ctx, seatDevice("tnt_1", "branch-1", "m1")); !IsDuplicateKey(err) {
		t.Fatalf("double bind in one branch: want duplicate key, got %v", err)
	}
}

// If the new index cannot be built, startup must fail with the old one still
// protecting the seats.
func TestEnsureIndexes_KeepsOldIndexWhenNewOneFails(t *testing.T) {
	s, ctx := testStore(t)
	if err := s.BranchDevices.Drop(ctx); err != nil {
		t.Fatal(err)
	}
	// Same name, different keys: Mongo refuses to create the new index.
	if _, err := s.BranchDevices.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "os", Value: 1}},
		Options: options.Index().SetName("tenant_branch_machine_active_unique"),
	}); err != nil {
		t.Fatal(err)
	}
	createOldBranchDeviceIndex(t, s)

	if err := s.EnsureIndexes(ctx); err == nil {
		t.Fatal("want an error when the new index cannot be created")
	}
	if _, ok := branchDeviceIndexKeys(t, s)["branch_machine_active_unique"]; !ok {
		t.Fatal("old index was dropped before the new one existed")
	}
}

// Unplaced bindings have an empty branch_id (the PC is waiting for its branch
// to be claimed), so the tenant has to be part of the key.
func TestUnplacedBranchDevicesOfTwoTenantsDoNotCollide(t *testing.T) {
	s, ctx := testStore(t)
	if err := s.InsertBranchDevice(ctx, seatDevice("tnt_1", "", "m1")); err != nil {
		t.Fatalf("tenant 1: %v", err)
	}
	if err := s.InsertBranchDevice(ctx, seatDevice("tnt_2", "", "m1")); err != nil {
		t.Fatalf("tenant 2 with the same machine id: %v", err)
	}
	if err := s.InsertBranchDevice(ctx, seatDevice("tnt_1", "", "m1")); !IsDuplicateKey(err) {
		t.Fatalf("same tenant twice: want duplicate key, got %v", err)
	}
}
