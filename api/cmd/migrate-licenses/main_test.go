package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
)

type cli struct {
	t     *testing.T
	store *mongostore.Store
	env   map[string]string
	dir   string
}

func newCLI(t *testing.T) *cli {
	t.Helper()
	uri := os.Getenv("TEST_MONGO_URI")
	if uri == "" {
		t.Skip("TEST_MONGO_URI not set; skipping Mongo integration tests")
	}
	ctx, name := context.Background(), fmt.Sprintf("arib_cli_test_%d", time.Now().UnixNano())
	store, err := mongostore.Connect(ctx, uri, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.DropDatabase(ctx); _ = store.Close(ctx) })
	for i := range 3 {
		id := fmt.Sprintf("acc_%d", i)
		for _, err := range []error{
			store.InsertAccount(ctx, &model.Account{ID: id, Email: id + "@shop.test", FirstName: "Client", LastName: id}),
			store.InsertLicense(ctx, &model.License{ID: "lic_" + id, Key: "K" + id, AccountID: id, Type: model.LicensePaid, Status: model.LicenseActive, Modules: []string{"bills"}}),
			store.InsertDevice(ctx, &model.Device{ID: "dev_" + id, LicenseID: "lic_" + id, AccountID: id, MachineID: "m_" + id, Status: model.DeviceActive}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	return &cli{t, store, map[string]string{"MONGO_URI": uri, "MONGO_DB": name}, t.TempDir()}
}

func (c *cli) run(args ...string) (string, error) {
	var out bytes.Buffer
	err := run(context.Background(), append(args, "--settle=0"), func(k string) string { return c.env[k] }, &out)
	return out.String(), err
}

func (c *cli) read(args ...string) (string, error) {
	var out bytes.Buffer
	err := run(context.Background(), args, func(k string) string { return c.env[k] }, &out)
	return out.String(), err
}

func (c *cli) moved() (n int) {
	c.t.Helper()
	all, err := c.store.Tenants.Distinct(context.Background(), "account_id", map[string]any{"entitlement": map[string]any{"$type": "object"}}).Raw()
	if err != nil {
		c.t.Fatal(err)
	}
	values, _ := all.Values()
	return len(values)
}

func TestCommand(t *testing.T) {
	c := newCLI(t)
	db := c.env["MONGO_DB"]
	out, err := c.read()
	if err != nil || !strings.Contains(out, "3  clients can move now") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if out, err = c.read("--out", c.dir); err != nil || strings.Contains(out, "shop.test") {
		t.Fatalf("dry run to files: %v\n%s", err, out)
	}
	plans, _ := filepath.Glob(filepath.Join(c.dir, "*.json"))
	if len(plans) != 1 {
		t.Fatal(plans)
	}
	plan := plans[0]

	for name, args := range map[string][]string{
		"no database":       {"--apply=", "--plan", plan, "--all"},
		"another database":  {"--apply=other", "--plan", plan, "--all"},
		"no plan":           {"--apply=" + db, "--all"},
		"nobody named":      {"--apply=" + db, "--plan", plan},
		"both":              {"--apply=" + db, "--plan", plan, "--all", "--tenant", "acc_0@shop.test"},
		"a stranger":        {"--apply=" + db, "--plan", plan, "--tenant", "x@shop.test"},
		"new API not there": {"--apply=" + db, "--plan", plan, "--all"},
	} {
		if out, err := c.run(args...); err == nil || c.moved() != 0 {
			t.Errorf("%s: not refused\n%s", name, out)
		}
	}

	if err := c.store.EnsureIndexes(context.Background()); err != nil { // as the API does when it starts
		t.Fatal(err)
	}
	if out, err = c.run("--apply="+db, "--plan", plan, "--tenant", "ACC_1@shop.test"); err != nil || c.moved() != 1 {
		t.Fatalf("one client: %v\n%s", err, out)
	}
	if out, err = c.run("--apply="+db, "--plan", plan, "--all", "--limit", "1"); err != nil || c.moved() != 2 {
		t.Fatalf("a batch of one: %v\n%s", err, out)
	}
	if out, err = c.run("--apply="+db, "--plan", plan, "--all"); err != nil || c.moved() != 3 || !strings.Contains(out, "1 moved, 2 were on the new system already") {
		t.Fatalf("the rest: %v\n%s", err, out)
	}

	raw, _ := os.ReadFile(plan)
	var file struct {
		Clients []struct {
			TenantID string `json:"tenant_id"`
		} `json:"clients"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	id := file.Clients[0].TenantID
	now := time.Now().UTC()
	if err := c.store.InsertBranchDevice(context.Background(), &model.BranchDevice{ID: "bdv_new", TenantID: id, MachineID: "new", Status: model.DeviceActive, BoundAt: now}); err != nil {
		t.Fatal(err)
	}
	if out, err = c.read("--rollback="+db, "--tenant", id); err == nil || c.moved() != 3 || !strings.Contains(out, "was activated after the migration") {
		t.Fatalf("a loss without confirmation: %v\n%s", err, out)
	}
	if _, err = c.read("--rollback="+db, "--tenant", id, "--accept-loss", "yes"); err == nil || c.moved() != 3 {
		t.Fatal("a careless confirmation was accepted")
	}
	if out, err = c.read("--rollback="+db, "--tenant", id, "--accept-loss", id); err != nil || c.moved() != 2 {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
}
