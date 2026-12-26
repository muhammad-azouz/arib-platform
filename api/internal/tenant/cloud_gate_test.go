package tenant

import (
	"errors"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Once a tenant has an entitlement, sync follows Cloud.PaidUntil and its old
// bills no longer count, in either direction.
func TestCloudGate_FollowsTheEntitlement(t *testing.T) {
	s, ctx := testService(t)
	tenantID, _, branchID := setupTenant(t, s, ctx)
	d, err := s.BindDevice(ctx, owner, tenantID, branchID, "machine-1", "POS-1", "windows")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProvisionSync(ctx, tenantID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	const day = 24 * time.Hour
	seedBill(t, s, ctx, tenantID, now.AddDate(0, -1, 0), now.AddDate(1, 0, 0))

	trialOver := now.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		ent  *model.Entitlement // nil = old system
		want billing.State
		sync bool
	}{
		{"no entitlement: the bill counts", nil, billing.StateActive, true},
		{"never had cloud", &model.Entitlement{}, billing.StateNone, false},
		{"paid", &model.Entitlement{Cloud: &model.CloudSubscription{PaidUntil: now.Add(60 * day)}}, billing.StateActive, true},
		{"grace week", &model.Entitlement{Cloud: &model.CloudSubscription{PaidUntil: now.Add(-6 * day)}}, billing.StateGrace, true},
		{"past the grace week", &model.Entitlement{Cloud: &model.CloudSubscription{PaidUntil: now.Add(-8 * day)}}, billing.StateExpired, false},
		{"trial over", &model.Entitlement{TrialEndsAt: &trialOver, Cloud: &model.CloudSubscription{Interval: model.CloudTrial, PaidUntil: trialOver}}, billing.StateExpired, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := bson.D{{Key: "$unset", Value: bson.D{{Key: "entitlement", Value: ""}}}}
			if tc.ent != nil {
				update = bson.D{{Key: "$set", Value: bson.D{{Key: "entitlement", Value: tc.ent}}}}
			}
			if _, err := s.store.Tenants.UpdateByID(ctx, tenantID, update); err != nil {
				t.Fatal(err)
			}
			bills, summary, err := s.Subscription(ctx, owner, tenantID)
			if err != nil || summary.State != tc.want || len(bills) != 1 {
				t.Errorf("subscription = %+v, %d bills, err = %v, want %s", summary, len(bills), err, tc.want)
			}
			issued, err := s.IssueSyncToken(ctx, owner, tenantID, d.ID)
			if !tc.sync {
				if !errors.Is(err, ErrSubscriptionExpired) {
					t.Errorf("token: err = %v, want ErrSubscriptionExpired", err)
				}
				return
			}
			if err != nil || issued.Subscription.State != tc.want {
				t.Errorf("token = %+v, err = %v", issued, err)
			}
		})
	}
}
