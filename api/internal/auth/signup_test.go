package auth

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

type countingTrials struct{ created []string }

func (c *countingTrials) CreateTrial(_ context.Context, accountID string) (*model.License, error) {
	c.created = append(c.created, accountID)
	return &model.License{}, nil
}

// With ENTITLEMENTS_FOR_NEW_TENANTS on, Trials is nil and signing up creates
// no license: the trial starts with the tenant.
func TestSignup_TrialLicense(t *testing.T) {
	uri := os.Getenv("TEST_MONGO_URI")
	if uri == "" {
		t.Skip("TEST_MONGO_URI not set; skipping Mongo integration tests")
	}
	ctx := context.Background()
	store, err := mongostore.Connect(ctx, uri, fmt.Sprintf("arib_auth_test_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.DropDatabase(ctx); _ = store.Close(ctx) })

	user := &ExternalUser{Email: "new@shop.test", Subject: "g-1"}
	acc, err := NewService(Deps{Store: store}).LoginExternal(ctx, "google", user)
	if err != nil || acc.Email != user.Email {
		t.Fatalf("signup without trial licenses: %+v, %v", acc, err)
	}

	old := &countingTrials{}
	acc, err = NewService(Deps{Store: store, Trials: old}).LoginExternal(ctx, "google", &ExternalUser{Email: "old@shop.test", Subject: "g-2"})
	if err != nil || len(old.created) != 1 || old.created[0] != acc.ID {
		t.Fatalf("signup on the old system: created %v for %+v, %v", old.created, acc, err)
	}
}
