package httpapi

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/migrate"
	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// The migration (package migrate) seen from the desktops: every check here goes
// through the real handlers.

// oldShops fills the database with clients of the old system:
//
//	acc_shop    a tenant with cloud, one branch, three PCs and a free license;
//	            only m1 is linked to the branch
//	acc_plain   a license and a PC, no tenant
//	acc_trial   a running trial with a PC, no tenant
func oldShops(t *testing.T) *stack {
	s := newStack(t, false, "")
	now := time.Now().UTC().Truncate(time.Millisecond)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []string{"acc_shop", "acc_plain", "acc_trial", "acc_admin"} {
		must(s.store.InsertAccount(s.ctx, &model.Account{ID: a, Email: a + "@shop.test"}))
	}
	for i, l := range []model.License{
		{AccountID: "acc_shop"}, {AccountID: "acc_shop"}, {AccountID: "acc_shop"}, {AccountID: "acc_shop"}, {AccountID: "acc_plain"},
		{AccountID: "acc_trial", Type: model.LicenseTrial, ExpiresAt: ptr(now.AddDate(0, 0, 3)), UpdatesUntil: ptr(now.AddDate(0, 0, 3))},
	} {
		l.ID, l.Key, l.Status, l.CreatedAt = fmt.Sprintf("lic_%d", i), fmt.Sprintf("ARIB-%d", i), model.LicenseActive, now
		l.Modules = []string{"bills", "users", "customers", "inventory"}
		if l.Type == "" {
			l.Type = model.LicensePaid
		}
		must(s.store.InsertLicense(s.ctx, &l))
	}
	must(s.store.UpsertShard(s.ctx, &model.Shard{ID: "shd_1", GatewayURL: "http://gateway.test", Status: model.ShardActive}))
	must(s.store.InsertTenant(s.ctx, &model.Tenant{ID: "tnt_shop", AccountID: "acc_shop", Name: "متجر", Status: model.TenantActive, DBName: "arib_shop", ShardID: "shd_1", CreatedAt: now, UpdatedAt: now}))
	must(s.store.InsertMember(s.ctx, &model.TenantMember{ID: "mem_1", TenantID: "tnt_shop", AccountID: "acc_shop", Role: model.RoleOwner}))
	must(s.store.UpsertCompany(s.ctx, &model.Company{ID: "11111111-1111-1111-1111-111111111111", TenantID: "tnt_shop", Name: "متجر"}))
	must(s.store.UpsertBranch(s.ctx, &model.Branch{ID: "b1", TenantID: "tnt_shop", CompanyID: "11111111-1111-1111-1111-111111111111", Name: "الرئيسي", Seats: 2, Status: model.BranchActive, CreatedAt: now}))
	must(s.store.InsertBill(s.ctx, &model.Bill{ID: "bil_1", TenantID: "tnt_shop", Amount: 500_00, Currency: "EGP", StartsAt: now.AddDate(0, 0, -10), EndsAt: now.AddDate(0, 0, 20), Status: model.BillPaid, CreatedAt: now.AddDate(0, 0, -10)}))
	must(s.store.InsertBill(s.ctx, &model.Bill{ID: "bil_2", TenantID: "tnt_shop", Amount: 500_00, Currency: "EGP", StartsAt: now, EndsAt: now.AddDate(1, 0, 0), Status: model.BillVoid, VoidReason: "typo", CreatedAt: now.AddDate(0, 0, -9)}))
	for _, pc := range [][2]string{{"acc_shop", "m1"}, {"acc_shop", "m2"}, {"acc_shop", "m3"}, {"acc_plain", "p1"}, {"acc_trial", "t1"}} {
		s.want(200, "", pc[0], "POST", "/v1/devices/bind", v1Bind(pc[1], "2.19.0"))
	}
	s.want(200, "", "acc_shop", "POST", "/v1/tenants/tnt_shop/branches/b1/bind", activateBody("m1"))
	return s
}

var shopPCs = map[string][]string{"acc_shop": {"m1", "m2", "m3"}, "acc_plain": {"p1"}, "acc_trial": {"t1"}}

// planned makes a dry run and returns the file line of an account.
func (s *stack) planned(account string) migrate.PlannedClient {
	s.t.Helper()
	snap, err := migrate.Read(s.ctx, s.store)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, c := range migrate.NewFile(migrate.Build(snap, nil, time.Now()), "", nil, time.Now()).Clients {
		if c.AccountID == account {
			if c.Blocked {
				s.t.Fatalf("%s is blocked", account)
			}
			return c
		}
	}
	s.t.Fatalf("%s is not in the plan", account)
	return migrate.PlannedClient{}
}

func (s *stack) migrator(step func(string) error) *migrate.Migrator {
	return &migrate.Migrator{Store: s.store, By: "test", OnWrite: step}
}

func (s *stack) migrated(tenantID string) *model.Tenant {
	s.t.Helper()
	t, err := s.store.TenantByID(s.ctx, tenantID)
	if err != nil || t.Entitlement == nil {
		return nil
	}
	return t
}

// allWork checks that every PC of an account works, with an old desktop and with
// a new one, whichever system the account is on.
func (s *stack) allWork(account, tenantID, when string) {
	s.t.Helper()
	tn := s.migrated(tenantID)
	for _, m := range shopPCs[account] {
		if code, out := s.call(account, "POST", "/v1/devices/validate", obj{"machine_id": m, "app_version": "2.19.0"}); code != 200 {
			s.t.Fatalf("%s: old desktop on %s: %d %v", when, m, code, out)
		}
		if code, out := s.call(account, "POST", "/v1/devices/bind", v1Bind(m, "2.19.0")); code != 200 {
			s.t.Fatalf("%s: signing in on %s: %d %v", when, m, code, out)
		}
		code, out := s.call(account, "POST", "/v2/activate", activateBody(m))
		if tn == nil && (code != 409 || out["code"] != "not_migrated") {
			s.t.Fatalf("%s: new desktop on %s, old system: %d %v", when, m, code, out)
		}
		if tn != nil && code != 200 {
			s.t.Fatalf("%s: new desktop on %s: %d %v", when, m, code, out)
		}
	}
	if account != "acc_shop" {
		return
	}
	if out := s.want(200, "", account, "GET", "/v1/tenants/tnt_shop/subscription", nil)["summary"].(obj)["state"]; out != "expiring" && out != "active" {
		s.t.Fatalf("%s: cloud is %v", when, out)
	}
	b, err := s.store.ActiveBranchDeviceForMachine(s.ctx, "b1", "m1")
	if err != nil {
		s.t.Fatalf("%s: m1 lost its branch: %v", when, err)
	}
	s.want(200, "", account, "POST", "/v1/tenants/tnt_shop/sync-token", obj{"device_id": b.ID})
	if tn == nil {
		// The old system has as much room for linking PCs as before. While a
		// migration is between two writes it may have more, never less.
		br, _ := s.store.BranchByID(s.ctx, "b1")
		n, _ := s.store.CountActiveBranchDevices(s.ctx, "b1")
		if free := br.Seats - int(n); free < 1 || (free > 1 && !strings.Contains(when, "stopped") && !strings.Contains(when, "during") && !strings.Contains(when, "after")) {
			s.t.Fatalf("%s: %d seats with %d linked, want one free", when, br.Seats, n)
		}
	}
}

// outcome is what the client has, without ids and times that differ per run.
func (s *stack) outcome(tenantID string) string {
	s.t.Helper()
	tn := s.migrated(tenantID)
	if tn == nil {
		return "old system"
	}
	e := tn.Entitlement
	out := fmt.Sprintf("modules %v trial %v cloud %v granted %q", e.Modules, e.TrialEndsAt != nil, e.Cloud != nil, e.GrantedVersion)
	if e.Cloud != nil {
		out += fmt.Sprintf(" %s until %s", e.Cloud.Interval, e.Cloud.PaidUntil.Format(time.DateOnly))
	}
	if e.PendingBranch != nil {
		out += fmt.Sprintf("; pending %d PCs %d AribLink", e.PendingBranch.PCSlots, e.PendingBranch.AribLinkSlots)
	}
	branches, _ := s.store.BranchesByTenant(s.ctx, tenantID)
	for _, b := range branches {
		out += fmt.Sprintf("; branch %s %d PCs %d AribLink", b.ID, b.Seats, entitlement.AribLinkSlots(b))
	}
	var pcs, bills []string
	bound, _ := s.store.ActiveBranchDevicesByTenant(s.ctx, tenantID)
	for _, d := range bound {
		pcs = append(pcs, d.MachineID+"@"+d.BranchID)
	}
	slices.Sort(pcs)
	invoices, _ := s.store.InvoicesByTenant(s.ctx, tenantID)
	for _, i := range invoices {
		bills = append(bills, fmt.Sprintf("%s %s %d applied=%v", i.ExternalRef, i.Status, i.Total, i.AppliedAt != nil))
	}
	slices.Sort(bills)
	members, _ := s.store.MembersByTenant(s.ctx, tenantID)
	return out + fmt.Sprintf("; PCs %v; bills %v; %d members", pcs, bills, len(members))
}

// raw is the documents of some collections, exactly as stored.
func (s *stack) raw(colls ...*mongo.Collection) string {
	s.t.Helper()
	var out strings.Builder
	for _, c := range colls {
		cur, err := c.Find(s.ctx, bson.D{}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}))
		if err != nil {
			s.t.Fatal(err)
		}
		for cur.Next(s.ctx) {
			fmt.Fprintln(&out, cur.Current.String())
		}
	}
	return out.String()
}

func (s *stack) oldDocs() string { return s.raw(s.store.Licenses, s.store.Devices, s.store.Bills) }

func (s *stack) everything() string {
	return s.oldDocs() + s.raw(s.store.Tenants, s.store.Branches, s.store.BranchDevices, s.store.Invoices, s.store.TenantMembers, s.store.Counters, s.store.Audit, s.store.Migrations)
}

var wantOutcome = map[string]string{
	"acc_shop":  "pending=no; branch b1 3 PCs 1 AribLink; PCs [m1@b1 m2@b1 m3@b1]; bills [bil_1 paid 50000 applied=true bil_2 cancelled 50000 applied=true]; 1 members",
	"acc_plain": "pending 1 PCs 1 AribLink; PCs [p1@]; bills []; 1 members",
	"acc_trial": "pending 1 PCs 1 AribLink; PCs [t1@]; bills []; 1 members",
}

func TestMigrate_MovesAClientAndNobodyNotices(t *testing.T) {
	s := oldShops(t)
	for account := range shopPCs {
		c := s.planned(account)
		s.allWork(account, c.TenantID, "before")
		old := s.oldDocs()
		if warnings, err := s.migrator(nil).Migrate(s.ctx, c, nil); err != nil || len(warnings) > 0 {
			t.Fatalf("%s: %v %v", account, warnings, err)
		}
		if s.oldDocs() != old {
			t.Errorf("%s: a License, Device or Bill was changed", account)
		}
		if got, want := s.outcome(c.TenantID), strings.TrimPrefix(wantOutcome[account], "pending=no; "); !strings.HasSuffix(got, want) {
			t.Errorf("%s: %s\nwant …%s", account, got, want)
		}
		s.allWork(account, c.TenantID, "after")

		after := s.everything()
		if _, err := s.migrator(nil).Migrate(s.ctx, c, nil); !errors.Is(err, migrate.ErrAlready) {
			t.Errorf("%s: second run: %v", account, err)
		}
		if s.everything() != after {
			t.Errorf("%s: a second run changed something", account)
		}
	}

	// The plan is exact: a PC that had no slot does not get one.
	s.want(402, "", "acc_shop", "POST", "/v1/devices/bind", v1Bind("m9", "2.19.0"))
	e := s.migrated("tnt_shop").Entitlement
	if d := e.UpdatesUntil.Sub(time.Now().AddDate(1, 0, 0)).Abs(); d > time.Hour {
		t.Errorf("updates until %v, want 12 months from today", e.UpdatesUntil)
	}
	if e := s.migrated(s.tenantOf("acc_trial")).Entitlement; !e.UpdatesUntil.Equal(*e.TrialEndsAt) || e.TrialEndsAt.After(time.Now().AddDate(0, 0, 3)) {
		t.Errorf("the trial changed: %+v", e)
	}
	// The bill is history: retrying it buys nothing a second time.
	cloud := e.Cloud.PaidUntil
	s.admin(200, "", "POST", "/v2/admin/invoices/inv_1/apply", nil)
	if after := s.migrated("tnt_shop").Entitlement; !after.Cloud.PaidUntil.Equal(cloud) {
		t.Errorf("the old bill was applied again: %v", after.Cloud)
	}
	// The first PC of a client without a tenant registers its own branch.
	company := obj{"id": "22222222-2222-2222-2222-222222222222", "name": "محل"}
	s.want(200, "", "acc_plain", "PUT", "/v1/tenants/"+s.tenantOf("acc_plain")+"/company", company)
	branch := s.want(201, "", "acc_plain", "POST", "/v1/tenants/"+s.tenantOf("acc_plain")+"/branches", obj{"id": "33333333-3333-3333-3333-333333333333", "name": "الفرع"})
	if branch["ID"] != "33333333-3333-3333-3333-333333333333" {
		t.Errorf("branch = %v", branch)
	}
	if got := s.outcome(s.tenantOf("acc_plain")); !strings.Contains(got, "p1@33333333") {
		t.Errorf("the PC did not follow its branch: %s", got)
	}
}

func (s *stack) tenantOf(account string) string {
	s.t.Helper()
	owned, err := s.store.TenantsByAccount(s.ctx, account)
	if err != nil || len(owned) != 1 {
		s.t.Fatalf("%s owns %d tenants, %v", account, len(owned), err)
	}
	return owned[0].ID
}

var errStop = errors.New("the server died here")

// stopAt stops after the n-th write.
func stopAt(n int, last *string) func(string) error {
	i := 0
	return func(what string) error {
		if i++; i == n {
			*last = what
			return errStop
		}
		return nil
	}
}

func TestMigrate_StopAfterEveryWriteThenRunAgain(t *testing.T) {
	for account := range shopPCs {
		t.Run(account, func(t *testing.T) {
			t.Parallel()
			sawOld, sawNew := false, false
			for n := 1; ; n++ {
				s := oldShops(t)
				c, where := s.planned(account), ""
				_, err := s.migrator(stopAt(n, &where)).Migrate(s.ctx, c, nil)
				if err == nil {
					if !sawOld || !sawNew {
						t.Fatalf("stopped before the switch: %v, after it: %v", sawOld, sawNew)
					}
					t.Logf("%d places to stop", n-1)
					return
				}
				if !errors.Is(err, errStop) {
					t.Fatal(err)
				}
				when := fmt.Sprintf("stopped after %d (%s)", n, where)
				if s.migrated(c.TenantID) == nil {
					sawOld = true
				} else {
					sawNew = true
				}
				s.allWork(account, c.TenantID, when)

				// The same dry run still counts, and the result is as if it never stopped.
				if _, err := s.migrator(nil).Migrate(s.ctx, c, nil); err != nil && !errors.Is(err, migrate.ErrAlready) {
					t.Fatalf("%s, second run: %v", when, err)
				}
				if got, want := s.outcome(c.TenantID), strings.TrimPrefix(wantOutcome[account], "pending=no; "); !strings.HasSuffix(got, want) {
					t.Errorf("%s, second run: %s\nwant …%s", when, got, want)
				}
				s.allWork(account, c.TenantID, when+", second run")
			}
		})
	}
}

// A desktop signs in and checks, and a bill is recorded, at every moment of the
// migration. Whatever was answered with success must still count afterwards.
func TestMigrate_CallsInTheMiddle(t *testing.T) {
	bill := obj{"amount": 700_00, "starts_at": time.Now().UTC().Format(time.RFC3339), "ends_at": time.Now().UTC().AddDate(0, 3, 0).Format(time.RFC3339)}
	for name, act := range map[string]func(s *stack) (did bool){
		"a new PC signs in": func(s *stack) bool {
			code, _ := s.call("acc_shop", "POST", "/v1/devices/bind", v1Bind("m4", "2.19.0"))
			return code == 200
		},
		"every PC checks": func(s *stack) bool { s.allWork("acc_shop", "tnt_shop", "during"); return false },
		"a bill is recorded": func(s *stack) bool {
			code, out := s.callAdmin("POST", "/v1/admin/tenants/tnt_shop/bills", bill)
			if s.migrated("tnt_shop") != nil && (code != 409 || out["code"] != "entitlement_tenant") {
				s.t.Fatalf("a bill on the new system: %d %v", code, out)
			}
			return code == 201 || code == 200
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for n := 1; ; n++ {
				s := oldShops(t)
				c, i, did, where := s.planned("acc_shop"), 0, false, ""
				_, err := s.migrator(func(what string) error {
					if i++; i == n {
						where = what
						did = act(s)
					}
					return nil
				}).Migrate(s.ctx, c, nil)
				if where == "" {
					return // past the last write
				}
				when := fmt.Sprintf("%s after %d (%s)", name, n, where)
				if errors.Is(err, migrate.ErrChanged) {
					if !did || s.migrated("tnt_shop") != nil {
						t.Fatalf("%s: refused, but nothing changed or it is migrated", when)
					}
					s.allWork("acc_shop", "tnt_shop", when)
					_, err = s.migrator(nil).Migrate(s.ctx, s.planned("acc_shop"), nil) // after a new dry run
				}
				if err != nil {
					t.Fatalf("%s: %v", when, err)
				}
				s.allWorkAfter(did, name, when)
			}
		})
	}
}

// allWorkAfter checks the client and, if the call in the middle succeeded, what
// it did.
func (s *stack) allWorkAfter(did bool, name, when string) {
	s.t.Helper()
	tn := s.migrated("tnt_shop")
	if tn == nil {
		s.t.Fatalf("%s: not migrated", when)
	}
	switch {
	case name == "a new PC signs in" && did:
		s.want(200, "", "acc_shop", "POST", "/v1/devices/validate", obj{"machine_id": "m4", "app_version": "2.19.0"})
	case name == "a bill is recorded" && did:
		if tn.Entitlement.Cloud.PaidUntil.Before(time.Now().AddDate(0, 2, 20)) {
			s.t.Fatalf("%s: the money was taken, but cloud ends %v", when, tn.Entitlement.Cloud.PaidUntil)
		}
		if got := s.outcome("tnt_shop"); !strings.Contains(got, "paid 70000 applied=true") {
			s.t.Fatalf("%s: no invoice for the bill: %s", when, got)
		}
	}
	s.allWork("acc_shop", "tnt_shop", when)
}

// callAdmin is call as an admin, for either outcome.
func (s *stack) callAdmin(method, path string, body any) (int, map[string]any) {
	tok, err := s.tokens.Issue("acc_admin", "admin@arib.test", true)
	if err != nil {
		s.t.Fatal(err)
	}
	return s.send(tok, method, path, body)
}

// A request that read the tenant before the switch may write after it.
func TestMigrate_WritesThatArriveAfterTheSwitch(t *testing.T) {
	s := oldShops(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	_, err := s.migrator(func(what string) error {
		if what != "SWITCH" {
			return nil
		}
		return errors.Join(
			s.store.InsertDevice(s.ctx, &model.Device{ID: "dev_late", LicenseID: "lic_3", AccountID: "acc_shop", MachineID: "m4", Status: model.DeviceActive, BoundAt: now, LastSeenAt: now}),
			s.store.InsertBill(s.ctx, &model.Bill{ID: "bil_late", TenantID: "tnt_shop", Amount: 1, Currency: "EGP", StartsAt: now, EndsAt: now.AddDate(0, 6, 0), Status: model.BillPaid, CreatedAt: now}),
			s.store.SetLicenseUpdatesUntil(s.ctx, "lic_0", ptr(now.AddDate(3, 0, 0))),
		)
	}).Migrate(s.ctx, s.planned("acc_shop"), nil)
	if err != nil {
		t.Fatal(err)
	}
	s.want(200, "", "acc_shop", "POST", "/v1/devices/validate", obj{"machine_id": "m4"})
	e := s.migrated("tnt_shop").Entitlement
	if !e.Cloud.PaidUntil.Equal(now.AddDate(0, 6, 0)) || !e.UpdatesUntil.Equal(now.AddDate(3, 0, 0)) {
		t.Errorf("late bill or updates lost: %+v %+v", e, e.Cloud)
	}
	if got := s.outcome("tnt_shop"); !strings.Contains(got, "branch b1 4 PCs") || !strings.Contains(got, "bil_late paid") {
		t.Errorf("%s", got)
	}
}

func TestMigrate_RefusesWhatTheDryRunDidNotShow(t *testing.T) {
	s := oldShops(t)
	c := s.planned("acc_shop")
	s.want(200, "", "acc_shop", "POST", "/v1/devices/bind", v1Bind("m4", "2.19.0"))
	before := s.everything()
	if _, err := s.migrator(nil).Migrate(s.ctx, c, nil); !errors.Is(err, migrate.ErrChanged) {
		t.Errorf("err = %v, want ErrChanged", err)
	}
	if s.everything() != before {
		t.Error("it wrote something all the same")
	}
}

func TestRollback_RestoresTheOldSystem(t *testing.T) {
	for account := range shopPCs {
		t.Run(account, func(t *testing.T) {
			t.Parallel()
			for n := 1; ; n++ {
				s := oldShops(t)
				c := s.planned(account)
				if _, err := s.migrator(nil).Migrate(s.ctx, c, nil); err != nil {
					t.Fatal(err)
				}
				leases := map[string]string{} // new desktops by now
				for _, m := range shopPCs[account] {
					leases[m] = s.want(200, "", account, "POST", "/v2/activate", activateBody(m))["lease"].(string)
				}
				old, where := s.oldDocs(), ""
				losses, err := s.migrator(stopAt(n, &where)).Rollback(s.ctx, c.TenantID, false)
				if s.oldDocs() != old {
					t.Fatal("a rollback changed old documents")
				}
				if errors.Is(err, errStop) {
					s.allWork(account, c.TenantID, "rollback stopped after "+where)
					losses, err = s.migrator(nil).Rollback(s.ctx, c.TenantID, false)
					if errors.Is(err, migrate.ErrNotMigrated) {
						err = nil // it had finished
					}
				}
				if err != nil || len(losses) > 0 {
					t.Fatalf("after %s: %v %v", where, losses, err)
				}
				if s.migrated(c.TenantID) != nil {
					t.Fatal("still on the new system")
				}
				s.allWork(account, c.TenantID, "rolled back")
				for m, lease := range leases {
					// The new desktop falls back to the old answers.
					s.want(409, "not_migrated", "", "POST", "/v2/lease", s.refresh(lease, m))
				}
				if account == "acc_shop" { // its fourth license is free again
					s.want(200, "", account, "POST", "/v1/devices/bind", v1Bind("m4", "2.19.0"))
					s.admin(200, "", "GET", "/v1/admin/clients/acc_shop", nil)
				}
				if account == "acc_plain" { // old desktops cannot read a null list
					if out := s.want(200, "", account, "GET", "/v1/tenants/"+c.TenantID, nil); out["Branches"] == nil {
						t.Error("Branches is null")
					}
				}
				// And forward again.
				if _, err := s.migrator(nil).Migrate(s.ctx, s.planned(account), nil); err != nil {
					t.Fatalf("again: %v", err)
				}
				s.allWork(account, c.TenantID, "migrated again")
				if where == "" {
					return
				}
			}
		})
	}
}

// Slots an admin gave without an invoice are lost too.
func TestRollback_SaysWhichSlotsAreLost(t *testing.T) {
	s := oldShops(t)
	for _, a := range []string{"acc_shop", "acc_plain"} {
		if _, err := s.migrator(nil).Migrate(s.ctx, s.planned(a), nil); err != nil {
			t.Fatal(err)
		}
	}
	s.admin(200, "", "POST", "/v2/admin/tenants/tnt_shop/slots", obj{"branch_id": "b1", "kind": "pc", "from": 3, "to": 5, "reason": "gift"})
	s.admin(200, "", "POST", "/v2/admin/tenants/tnt_shop/slots", obj{"branch_id": "b1", "kind": "ariblink", "from": 1, "to": 2, "reason": "gift"})
	plain := s.tenantOf("acc_plain")
	s.admin(200, "", "POST", "/v2/admin/tenants/"+plain+"/slots", obj{"kind": "pc", "from": 1, "to": 4, "reason": "gift"})
	for id, want := range map[string][]string{"tnt_shop": {"from 3 to 5 PC", "from 1 to 2 AribLink"}, plain: {"from 1 to 4 PC"}} {
		losses, err := s.migrator(nil).Rollback(s.ctx, id, false)
		if err == nil || s.migrated(id) == nil {
			t.Errorf("%s: rolled back without a question", id)
		}
		for _, w := range want {
			if !strings.Contains(strings.Join(losses, "\n"), w) {
				t.Errorf("%s: losses do not say %q: %q", id, w, losses)
			}
		}
	}
}

// A branch from after the migration keeps its seats, however often the rollback
// is interrupted.
func TestRollback_NewBranchAfterAnInterruption(t *testing.T) {
	for n := 1; ; n++ {
		s, where := oldShops(t), ""
		if _, err := s.migrator(nil).Migrate(s.ctx, s.planned("acc_shop"), nil); err != nil {
			t.Fatal(err)
		}
		if err := s.store.UpsertBranch(s.ctx, &model.Branch{ID: "b2", TenantID: "tnt_shop", Name: "جديد", Seats: 2, Status: model.BranchActive, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		for _, m := range []string{"m8", "m9"} {
			if err := s.store.InsertBranchDevice(s.ctx, &model.BranchDevice{ID: "bdv_" + m, TenantID: "tnt_shop", BranchID: "b2", MachineID: m, Status: model.DeviceActive, BoundAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}
		_, err := s.migrator(stopAt(n, &where)).Rollback(s.ctx, "tnt_shop", true)
		if errors.Is(err, errStop) {
			if _, err = s.migrator(nil).Rollback(s.ctx, "tnt_shop", true); errors.Is(err, migrate.ErrNotMigrated) {
				err = nil
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := s.store.BranchByID(s.ctx, "b2"); b.Seats != 2 {
			t.Errorf("stopped after %d (%s): %d seats, want 2", n, where, b.Seats)
		}
		s.allWork("acc_shop", "tnt_shop", "rolled back")
		if where == "" {
			return
		}
	}
}

func TestRollback_SaysWhatIsLost(t *testing.T) {
	s := oldShops(t)
	c := s.planned("acc_shop")
	if _, err := s.migrator(nil).Migrate(s.ctx, c, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.New(s.store).Seed(s.ctx); err != nil {
		t.Fatal(err)
	}
	buy := func(pay bool, lines ...obj) {
		inv := s.admin(201, "", "POST", "/v2/admin/tenants/tnt_shop/invoices", obj{"lines": lines})["invoice"].(obj)
		if pay {
			s.admin(200, "", "POST", "/v2/admin/invoices/"+inv["ID"].(string)+"/pay", nil)
		}
	}
	buy(true, obj{"code": "extra_pc", "qty": 1, "branch_id": "b1"}, obj{"code": "cloud_branch_month", "qty": 1})
	buy(false, obj{"code": "extra_ariblink", "qty": 1, "branch_id": "b1"})
	lease := s.want(200, "", "acc_shop", "POST", "/v2/activate", activateBody("m2"))["lease"].(string)
	s.want(200, "", "", "POST", "/v2/release", s.refresh(lease, "m2"))
	s.want(200, "", "acc_shop", "POST", "/v2/activate", activateBody("m7"))

	before := s.everything()
	losses, err := s.migrator(nil).Rollback(s.ctx, "tnt_shop", false)
	var loss *migrate.LossError
	if !errors.As(err, &loss) || s.everything() != before {
		t.Fatalf("err = %v, changed = %v; want a refusal that changes nothing", err, s.everything() != before)
	}
	all := strings.Join(losses, "\n")
	for _, want := range []string{"1 x extra_pc, 1 x cloud_branch_month", "was paid", "1 x extra_ariblink", "is waiting", `"POS-m7" was activated`, `"POS-m2" was released`, "cloud changed"} {
		if !strings.Contains(all, want) {
			t.Errorf("losses do not say %q:\n%s", want, all)
		}
	}
	if _, err := s.migrator(nil).Rollback(s.ctx, "tnt_shop", true); err != nil {
		t.Fatal(err)
	}
	s.allWork("acc_shop", "tnt_shop", "rolled back with losses")
	// A tenant that never was on the old system has nothing to go back to.
	if _, err := s.migrator(nil).Rollback(s.ctx, "tnt_other", true); !errors.Is(err, migrate.ErrNotMigrated) {
		t.Errorf("err = %v", err)
	}
}
