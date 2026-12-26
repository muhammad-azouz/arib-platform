package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// admin calls a route as an administrator and requires a status and code.
func (s *stack) admin(status int, code, method, path string, body any) map[string]any {
	s.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	tok, err := s.tokens.Issue("acc_admin", "admin@arib.test", true)
	if err != nil {
		s.t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		s.t.Fatalf("%s %s: %v in %s", method, path, err, rec.Body)
	}
	if c, _ := out["code"].(string); rec.Code != status || c != code {
		s.t.Fatalf("%s %s %s: %d %v, want %d %q", method, path, raw, rec.Code, out, status, code)
	}
	return out
}

func changelog(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for channel, body := range map[string]string{
		"lts":    `[{"version":"2.10.0","publishedAtUtc":"2030-02-01T00:00:00Z"},{"version":"2.9.0","publishedAtUtc":"2030-01-01T00:00:00Z","critical":true}]`,
		"canary": `[{"version":"2.11.0","publishedAtUtc":"2030-03-01T00:00:00Z"},{"version":"2.10.0","publishedAtUtc":"2030-02-01T00:00:00Z"}]`,
	} {
		if err := os.MkdirAll(filepath.Join(dir, channel, "win-x64"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, channel, "win-x64", "changelog."+channel+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const localCompany, localBranch, secondBranch = "0d5f0c33-9d3a-7b21-a000-0000000000c1", "0d5f0c33-9d3a-7b21-a000-0000000000b1", "0d5f0c33-9d3a-7b21-a000-0000000000b2"

var entitlementActions = []struct {
	path string
	body obj
}{
	{"/slots", obj{"branch_id": localBranch, "kind": "pc", "from": 1, "to": 2}},
	{"/slots/move", obj{"kind": "pc", "from_branch_id": localBranch, "to_branch_id": secondBranch, "from_slots": 2}},
	{"/modules", obj{"modules": []string{"inventory"}}},
	{"/trial/extend", obj{"trial_ends_at": time.Now().Add(20 * 24 * time.Hour)}},
	{"/trial/reset", obj{}},
	{"/grant", obj{"version": "2.10.0"}},
	{"/devices/DEVICE/release", obj{}},
}

func with(body obj, extra obj) obj {
	out := obj{}
	for _, m := range []obj{body, extra} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func TestV2AdminEntitlement_WhoMayCallIt(t *testing.T) {
	s := newStack(t, true, "")
	routes := []string{"GET /tenants/tnt_1/entitlement", "GET /releases", "POST /tenants/tnt_1/invoices/preview"}
	for _, a := range entitlementActions {
		routes = append(routes, "POST /tenants/tnt_1"+a.path)
	}
	for _, route := range routes {
		method, path, _ := strings.Cut(route, " ")
		s.want(401, "", "", method, "/v2/admin"+path, obj{})
		s.want(403, "", "acc_1", method, "/v2/admin"+path, obj{})
	}
}

func TestV2AdminEntitlement_EveryAction(t *testing.T) {
	s := newStack(t, true, changelog(t))
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	lease, tenantID := out["lease"].(string), out["tenant_id"].(string)
	s.want(200, "", "acc_1", "POST", "/v2/lease", registerBody(lease, "m1", localCompany, localBranch))
	if err := s.store.UpsertBranch(s.ctx, &model.Branch{ID: secondBranch, TenantID: tenantID, CompanyID: localCompany, Name: "B2", Seats: 1, Status: model.BranchActive, CreatedAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	base := "/v2/admin/tenants/" + tenantID

	for _, a := range entitlementActions {
		path := base + strings.Replace(a.path, "DEVICE", out["binding_id"].(string), 1)
		s.admin(400, "reason_required", "POST", path, with(a.body, obj{"reason": " "}))
		s.admin(400, "invalid_request", "POST", path, obj{"surprise": 1})
		got := s.admin(200, "", "POST", path, with(a.body, obj{"reason": "asked by phone"}))
		if want := []string{"branches", "cloud", "devices", "entitlement", "tenant_id", "trial", "updates_included_until"}; !slices.Equal(keys(got), want) {
			t.Errorf("%s: keys = %v, want %v", a.path, keys(got), want)
		}
		if strings.HasSuffix(a.path, "/release") {
			s.want(403, "released", "", "POST", "/v2/lease", s.refresh(lease, "m1"))
			continue
		}
		// What an admin changes reaches the PC with its next refresh.
		l := s.lease(s.want(200, "", "", "POST", "/v2/lease", s.refresh(lease, "m1")))
		switch a.path {
		case "/modules":
			if !slices.Equal(l.Modules, []string{"bills", "inventory", "users"}) {
				t.Errorf("modules on the PC = %v", l.Modules)
			}
		case "/trial/extend":
			if l.TrialEndsAt == nil || time.Until(*l.TrialEndsAt) < 19*24*time.Hour {
				t.Errorf("trial on the PC ends %v", l.TrialEndsAt)
			}
		case "/grant":
			if l.GrantedVersion == nil || *l.GrantedVersion != "2.10.0" {
				t.Errorf("grant on the PC = %v", l.GrantedVersion)
			}
		}
	}

	got := s.admin(200, "", "GET", base+"/entitlement", nil)
	if got["trial"] != "active" || got["cloud"].(map[string]any)["state"] != "none" {
		t.Errorf("view = %v", got)
	}
	branches := got["branches"].([]any)
	for i, b := range branches { // both had one, one was added and moved
		if want := []float64{1, 2}[i]; b.(map[string]any)["pc_slots"] != want {
			t.Errorf("branch %d = %v", i, b)
		}
	}
	if d := got["devices"].([]any)[0].(map[string]any); d["Status"] != "released" || d["ReleasedBy"] != "admin" {
		t.Errorf("device = %v", d)
	}

	var logs []model.AuditLog
	cur, err := s.store.Audit.Find(s.ctx, bson.D{})
	if err != nil {
		t.Fatal(err)
	}
	if err := cur.All(s.ctx, &logs); err != nil {
		t.Fatal(err)
	}
	if len(logs) != len(entitlementActions) {
		t.Errorf("%d audit records for %d actions", len(logs), len(entitlementActions))
	}
	for _, l := range logs {
		if l.Actor != "admin@arib.test" || l.Meta["reason"] != "asked by phone" {
			t.Errorf("audit = %+v", l)
		}
	}
}

func TestV2AdminEntitlement_Refusals(t *testing.T) {
	s := newStack(t, true, changelog(t))
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	base := "/v2/admin/tenants/" + out["tenant_id"].(string)
	why := obj{"reason": "r"}
	for _, tc := range []struct {
		status     int
		code, path string
		body       obj
	}{
		{409, "slots_changed", "/slots", obj{"kind": "pc", "from": 5, "to": 6}},
		{400, "invalid_slots", "/slots", obj{"kind": "pc", "from": 1, "to": 0}},
		{404, "unknown_branch", "/slots", obj{"branch_id": "x", "kind": "pc", "from": 1, "to": 2}},
		{409, "branch_pending", "/slots/move", obj{"kind": "pc", "to_branch_id": "x", "from_slots": 2}},
		{400, "invalid_module", "/modules", obj{"modules": []string{"ariblink"}}},
		{400, "invalid_trial_end", "/trial/extend", obj{"trial_ends_at": time.Now()}},
		{404, "no_trial_record", "/trial/reset", obj{"machine_id": "typo"}},
		{400, "unknown_version", "/grant", obj{"version": "9.9.9"}},
		{404, "unknown_device", "/devices/nope/release", obj{}},
	} {
		if out := s.admin(tc.status, tc.code, "POST", base+tc.path, with(tc.body, why)); out["error"] == "" {
			t.Errorf("%s has no message", tc.code)
		}
	}
	s.admin(200, "", "POST", base+"/slots", obj{"kind": "pc", "from": 1, "to": 2, "reason": "r"})
	s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m2"))
	if out := s.admin(409, "slots_in_use", "POST", base+"/slots", obj{"kind": "pc", "from": 2, "to": 1, "reason": "r"}); out["in_use"] != 2.0 {
		t.Errorf("in_use = %v", out)
	}
	s.admin(200, "", "POST", base+"/grant", obj{"version": "2.10.0", "reason": "r"})
	s.admin(409, "lower_grant", "POST", base+"/grant", obj{"version": "2.9.0", "reason": "r"})

	s.admin(404, "", "GET", "/v2/admin/tenants/nope/entitlement", nil)
	old := &model.Tenant{ID: "tnt_old", AccountID: "acc_old", Name: "Old", Status: model.TenantActive}
	if err := s.store.InsertTenant(s.ctx, old); err != nil {
		t.Fatal(err)
	}
	s.admin(409, "not_migrated", "GET", "/v2/admin/tenants/tnt_old/entitlement", nil)
	for _, a := range entitlementActions {
		s.admin(409, "not_migrated", "POST", "/v2/admin/tenants/tnt_old"+a.path, with(a.body, why))
	}
	if after, _ := s.store.TenantByID(s.ctx, "tnt_old"); after.Entitlement != nil {
		t.Error("an action put an old tenant on the new system")
	}
}

func TestV2AdminReleases(t *testing.T) {
	s := newStack(t, true, changelog(t))
	var got []string
	for _, r := range s.admin(200, "", "GET", "/v2/admin/releases", nil)["releases"].([]any) {
		r := r.(map[string]any)
		got = append(got, fmt.Sprint(r["version"], r["critical"]))
	}
	if want := []string{"2.11.0false", "2.10.0false", "2.9.0true"}; !slices.Equal(got, want) {
		t.Errorf("releases = %v, want %v", got, want)
	}
	if list, ok := newStack(t, true, "").admin(200, "", "GET", "/v2/admin/releases", nil)["releases"].([]any); !ok || len(list) != 0 {
		t.Errorf("without a feed = %v", list)
	}
}

// The old license, device and bill actions of a client on the new system would
// either do nothing or go around the entitlement. All of them are refused, and
// all of them still work for everyone else.
func TestV1AdminActions_RefusedForEntitlementClients(t *testing.T) {
	s := newStack(t, true, "")
	out := s.want(200, "", "acc_new", "POST", "/v2/activate", activateBody("m1"))
	newTenant := out["tenant_id"].(string)
	if err := s.store.InsertTenant(s.ctx, &model.Tenant{ID: "tnt_old", AccountID: "acc_old", Name: "Old", Status: model.TenantActive, DBName: "db", ShardID: "s"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.InsertAccount(s.ctx, &model.Account{ID: "acc_old", Email: "acc_old@shop.test"}); err != nil {
		t.Fatal(err)
	}
	for id, tenantID := range map[string]string{"new": newTenant, "old": "tnt_old"} {
		at := time.Now().UTC()
		for _, err := range []error{
			s.store.UpsertBranch(s.ctx, &model.Branch{ID: "br_" + id, TenantID: tenantID, Seats: 1, Status: model.BranchActive}),
			s.store.InsertLicense(s.ctx, &model.License{ID: "lic_" + id, Key: "K-" + id, AccountID: "acc_" + id, Type: model.LicensePaid, Status: model.LicenseActive, Modules: []string{"bills"}}),
			s.store.InsertDevice(s.ctx, &model.Device{ID: "dev_" + id, LicenseID: "lic_" + id, AccountID: "acc_" + id, MachineID: "x" + id, Status: model.DeviceActive, BoundAt: at}),
			s.store.InsertBill(s.ctx, &model.Bill{ID: "bil_" + id, TenantID: tenantID, Amount: 100, Currency: "EGP", StartsAt: at, EndsAt: at.Add(time.Hour), Status: model.BillPaid}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, a := range []struct {
		path string // N is new or old, T the tenant
		body obj
		ok   int
	}{
		{"/v1/admin/branches/br_N/seats", obj{"seats": 9}, 200},
		{"/v1/admin/tenants/T/bills", obj{"amount": 500, "starts_at": time.Now(), "ends_at": time.Now().Add(time.Hour)}, 201},
		{"/v1/admin/bills/bil_N/void", obj{"reason": "r"}, 200},
		{"/v1/admin/licenses", obj{"email": "acc_N@shop.test", "modules": []string{"inventory"}, "count": 1}, 200},
		{"/v1/admin/licenses/lic_N/modules", obj{"modules": []string{"inventory"}}, 200},
		{"/v1/admin/licenses/lic_N/extend-updates", obj{}, 200},
		{"/v1/admin/licenses/lic_N/sign-offline", obj{"machine_id": "zz"}, 200},
		{"/v1/admin/licenses/lic_N/status", obj{"status": "suspended"}, 200},
		{"/v1/admin/devices/dev_N/release", obj{}, 200},
	} {
		body := func(id string) obj {
			b := with(a.body, nil)
			if email, ok := b["email"].(string); ok {
				b["email"] = strings.Replace(email, "N", id, 1)
			}
			return b
		}
		s.admin(409, "entitlement_tenant", "POST", strings.NewReplacer("N", "new", "T", newTenant).Replace(a.path), body("new"))
		s.admin(a.ok, "", "POST", strings.NewReplacer("N", "old", "T", "tnt_old").Replace(a.path), body("old"))
	}
	b, _ := s.store.BranchByID(s.ctx, "br_new")
	l, _ := s.store.LicenseByID(s.ctx, "lic_new")
	bills, _ := s.store.BillsByTenant(s.ctx, newTenant)
	lics, _ := s.store.LicensesByAccount(s.ctx, "acc_new")
	if b.Seats != 1 || l.Status != model.LicenseActive || len(bills) != 1 || bills[0].Status != model.BillPaid || len(lics) != 1 {
		t.Errorf("a refused action changed something: %+v %+v %+v %+v", b, l, bills, lics)
	}
}

// What the preview shows is what is stored, or nothing is stored.
func TestV2AdminInvoicePreview(t *testing.T) {
	s := newStack(t, true, "")
	prices := catalog.New(s.store)
	if _, err := prices.Seed(s.ctx); err != nil {
		t.Fatal(err)
	}
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	tenantID := out["tenant_id"].(string)
	s.want(200, "", "acc_1", "POST", "/v2/lease", registerBody(out["lease"].(string), "m1", localCompany, localBranch))
	base := "/v2/admin/tenants/" + tenantID + "/invoices"

	line := func(code string, extra obj) obj { return with(obj{"code": code, "qty": 1}, extra) }
	branch := line("extra_branch", obj{"branch_name": "B2"})
	s.noPrice("extra_ariblink")
	s.admin(409, "no_price", "POST", base+"/preview", obj{"lines": []obj{line("extra_ariblink", obj{"branch_id": localBranch})}})
	s.admin(400, "invalid_line", "POST", base+"/preview", obj{"lines": []obj{}})

	// Paid cloud runs: a new branch costs its remaining days too.
	if _, err := prices.SetPrice(s.ctx, "cloud_branch_month", 333_33, "a"); err != nil {
		t.Fatal(err)
	}
	s.set(tenantID, bson.D{{Key: "entitlement.cloud", Value: model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: time.Now().Add(17 * 24 * time.Hour)}}})
	order := obj{"lines": []obj{line("base_package", nil), branch, line("extra_pc", obj{"branch_id": localBranch, "qty": 3})}}
	quote := s.admin(200, "", "POST", base+"/preview", order)
	if want := []string{"currency", "lines", "total"}; !slices.Equal(keys(quote), want) {
		t.Errorf("keys = %v", keys(quote))
	}
	if n := len(quote["lines"].([]any)); n != 4 {
		t.Errorf("%d lines, want the remaining days as a fourth", n)
	}
	if list := s.admin(200, "", "GET", base, nil)["invoices"].([]any); len(list) != 0 {
		t.Fatalf("a preview was stored: %v", list)
	}

	if _, err := prices.SetPrice(s.ctx, "extra_pc", 1999_99, "a"); err != nil {
		t.Fatal(err)
	}
	s.admin(409, "total_changed", "POST", base, with(order, obj{"expected_total": quote["total"]}))
	quote = s.admin(200, "", "POST", base+"/preview", order)
	inv := s.admin(201, "", "POST", base, with(order, obj{"expected_total": quote["total"]}))["invoice"].(map[string]any)
	if inv["Total"] != quote["total"] {
		t.Errorf("stored %v, shown %v", inv["Total"], quote["total"])
	}
	if list := s.admin(200, "", "GET", base, nil)["invoices"].([]any); len(list) != 1 {
		t.Errorf("%d invoices, want only the accepted one", len(list))
	}
	s.admin(201, "", "POST", base, order) // the total is optional
}
