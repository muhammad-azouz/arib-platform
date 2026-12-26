package httpapi

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/pkg/licensetoken"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func v1Bind(machine, version string) obj {
	b := activateBody(machine)
	if version != "" {
		b["app_version"] = version
	}
	return b
}

func (s *stack) token(body obj) licensetoken.Payload {
	s.t.Helper()
	p, err := s.signer.Verify(body["license"].(string))
	if err != nil {
		s.t.Fatal(err)
	}
	return p
}

// shape replaces every value by its JSON type.
func shape(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := obj{}
		for k, x := range v {
			out[k] = shape(x)
		}
		return out
	case []any:
		if len(v) == 0 {
			return "list"
		}
		return []any{shape(v[0])}
	default:
		return reflect.TypeOf(v)
	}
}

// writeReleases writes a changelog; releases are "version date [critical]".
func writeReleases(t *testing.T, root string, releases ...string) string {
	t.Helper()
	dir := filepath.Join(root, "lts", "win-x64")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var log, assets []string
	for _, r := range releases {
		f := strings.Fields(r)
		critical := ""
		if len(f) > 2 {
			critical = `,"critical":true`
		}
		log = append(log, `{"version":"`+f[0]+`","publishedAtUtc":"`+f[1]+`T00:00:00.5Z"`+critical+`}`)
		name := "AribONE-" + f[0] + "-lts-full.nupkg"
		assets = append(assets, `{"Version":"`+f[0]+`","FileName":"`+name+`"}`)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("pkg"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"changelog.lts.json": "[" + strings.Join(log, ",") + "]",
		"releases.lts.json":  `{"Assets":[` + strings.Join(assets, ",") + `]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// The old desktop must not see any difference: same calls, same JSON, on the
// old system and on an entitlement.
func TestV1Facade_SameShapesAsTheOldSystem(t *testing.T) {
	old, facade := newStack(t, false, ""), newStack(t, true, "")
	expires := time.Now().UTC().Add(7 * 24 * time.Hour)
	if err := old.store.InsertLicense(old.ctx, &model.License{
		ID: "lic_1", Key: "K", AccountID: "acc_1", Type: model.LicenseTrial, Features: "Trial", Modules: model.AllModules,
		Status: model.LicenseActive, ExpiresAt: &expires, UpdatesUntil: &expires, Source: "signup_trial",
	}); err != nil {
		t.Fatal(err)
	}
	var deviceID [2]string
	compare := func(method, path string, body func(i int) obj) [2]obj {
		t.Helper()
		var out [2]obj
		var codes [2]int
		for i, s := range []*stack{old, facade} {
			var b any
			if body != nil {
				b = body(i)
			}
			codes[i], out[i] = s.call("acc_1", method, path, b)
		}
		delete(out[1], "tenants") // the facade's account has a tenant by now
		delete(out[0], "tenants")
		if codes[0] != codes[1] || !reflect.DeepEqual(shape(out[0]), shape(out[1])) {
			t.Fatalf("%s %s:\nold    %d %v\nfacade %d %v", method, path, codes[0], out[0], codes[1], out[1])
		}
		return out
	}
	same := func(b obj) func(int) obj { return func(int) obj { return b } }

	for _, version := range []string{"", "2.3.0"} {
		out := compare("POST", "/v1/devices/bind", same(v1Bind("m1", version)))
		a, b := old.token(out[0]), facade.token(out[1])
		if a.Features != "v1:"+strings.TrimPrefix(b.Features, "v1:") && a.Features != strings.Replace(b.Features, "ariblink=1", "ariblink", 1) {
			t.Errorf("features:\nold    %s\nfacade %s", a.Features, b.Features)
		}
		if !strings.Contains(b.Features, "ariblink=1") || !strings.Contains(b.Features, "sales") || !strings.Contains(b.Features, "purchase") {
			t.Errorf("features = %s", b.Features)
		}
		if (a.UpdatesUntil == nil) != (b.UpdatesUntil == nil) || (b.UpdatesUntil == nil) != (version == "") {
			t.Errorf("version %q: updates until old %v, facade %v", version, a.UpdatesUntil, b.UpdatesUntil)
		}
		if b.MachineID != "m1" || out[1]["features"] != "Trial" || out[1]["license_id"] != b.LicenseID {
			t.Errorf("facade = %+v, %v", b, out[1])
		}
		if !reflect.DeepEqual(out[0]["modules"], out[1]["modules"]) {
			t.Errorf("modules:\nold    %v\nfacade %v", out[0]["modules"], out[1]["modules"])
		}
		deviceID = [2]string{out[0]["device_id"].(string), out[1]["device_id"].(string)}
	}
	compare("POST", "/v1/devices/validate", same(obj{"machine_id": "m1", "app_version": "2.3.0"}))
	compare("POST", "/v1/devices/validate", same(obj{"machine_id": "m2"})) // 404 on both
	compare("POST", "/v1/devices/bind", same(v1Bind("m2", "")))            // 402 on both

	// /v1/me has the old keys, and for these tenants also the ones the desktop's
	// Deactivate button looks for. The old system never sent those.
	codes, me := [2]int{}, [2]obj{}
	for i, s := range []*stack{old, facade} {
		codes[i], me[i] = s.call("acc_1", "GET", "/v1/me", nil)
		delete(me[i], "tenants")
	}
	devices := me[1]["devices"].([]any)
	d := devices[0].(obj)
	if d["_id"] != deviceID[1] || d["machine_id"] != "m1" || d["machine_name"] != "POS-m1" {
		t.Errorf("the desktop cannot find its device in %v", d)
	}
	for _, k := range []string{"_id", "machine_id", "machine_name"} {
		if _, ok := me[0]["devices"].([]any)[0].(obj)[k]; ok {
			t.Errorf("the old system now sends %q", k)
		}
		delete(d, k)
	}
	if codes[0] != codes[1] || !reflect.DeepEqual(shape(me[0]), shape(me[1])) {
		t.Fatalf("/v1/me:\nold    %v\nfacade %v", me[0], me[1])
	}
	if len(devices) != 1 || d["ID"] != deviceID[1] || d["MachineID"] != "m1" || d["Status"] != "active" {
		t.Errorf("devices = %v", devices)
	}
	compare("POST", "/v1/devices/release", func(i int) obj { return obj{"device_id": deviceID[i]} })
	compare("POST", "/v1/devices/release", func(i int) obj { return obj{"device_id": deviceID[i]} })
	compare("POST", "/v1/devices/validate", same(obj{"machine_id": "m1"}))
	compare("POST", "/v1/devices/release", same(obj{"device_id": "nope"}))

	// One deliberate difference: a trial PC that was released may come back to
	// the same trial. The old system answers "already used a free trial".
	old.want(403, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	facade.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
}

func TestV1Facade_TrialPaidSuspended(t *testing.T) {
	s := newStack(t, true, "")
	out := s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", "2.3.0"))
	tenantID := out["license_id"].(string)
	validate := obj{"machine_id": "m1", "app_version": "2.3.0"}
	if p := s.token(out); time.Until(p.HardExpiry) > 7*24*time.Hour {
		t.Errorf("a trial token expires %v", p.HardExpiry)
	}
	// A second PC, and this PC on another account.
	s.want(402, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m2", ""))
	s.want(403, "", "acc_2", "POST", "/v1/devices/bind", v1Bind("m1", ""))

	s.set(tenantID, bson.D{{Key: "status", Value: model.TenantSuspended}})
	s.want(403, "license_inactive", "acc_1", "POST", "/v1/devices/validate", validate)
	s.want(403, "license_inactive", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	s.set(tenantID, bson.D{{Key: "status", Value: model.TenantActive}, {Key: "entitlement.trial_ends_at", Value: time.Now().Add(-time.Minute)}})
	s.want(403, "license_inactive", "acc_1", "POST", "/v1/devices/validate", validate)
	s.want(402, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))

	// Paid: perpetual, and only the granted modules.
	s.set(tenantID, bson.D{{Key: "entitlement.trial_ends_at", Value: nil}, {Key: "entitlement.modules", Value: []string{"pos"}}, {Key: "entitlement.pending_branch.ariblink_slots", Value: 3}})
	out = s.want(200, "", "acc_1", "POST", "/v1/devices/validate", validate)
	if p := s.token(out); time.Until(p.HardExpiry) < 10*365*24*time.Hour || !strings.HasSuffix(p.Features, "ariblink=3") || out["features"] != "" {
		t.Errorf("paid token = %+v, %v", p, out)
	}

	// The release limit applies here as well.
	for range 3 {
		s.want(200, "", "acc_1", "POST", "/v1/devices/release", obj{"device_id": out["device_id"]})
		out = s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	}
	s.want(429, "", "acc_1", "POST", "/v1/devices/release", obj{"device_id": out["device_id"]})
	s.want(200, "", "acc_1", "POST", "/v1/devices/validate", validate)
	s.want(403, "", "acc_2", "POST", "/v1/devices/release", obj{"device_id": out["device_id"]})
}

// A grant or paid cloud reaches old desktops as a later updatesUntil.
func TestV1Facade_VersionGate(t *testing.T) {
	day := func(d int) string { return time.Now().UTC().AddDate(0, 0, d).Format(time.DateOnly) }
	s := newStack(t, true, writeReleases(t, t.TempDir(), "2.0.0 "+day(-90), "2.1.0 "+day(-60), "2.2.0 "+day(-30), "2.3.0 "+day(-10)))
	out := s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", "2.0.0"))
	tenantID := out["license_id"].(string)
	until := time.Now().UTC().AddDate(0, 0, -45)
	s.set(tenantID, bson.D{{Key: "entitlement.trial_ends_at", Value: nil}, {Key: "entitlement.updates_until", Value: until}})
	validate := func(version string) obj { return obj{"machine_id": "m1", "app_version": version} }

	s.want(200, "", "acc_1", "POST", "/v1/devices/validate", validate("2.1.0"))
	s.want(200, "", "acc_1", "POST", "/v1/devices/validate", validate("9.9.9")) // unknown to the changelog
	out = s.want(403, "version_not_entitled", "acc_1", "POST", "/v1/devices/validate", validate("2.2.0"))
	if out["max_entitled_version"] != "2.1.0" || s.token(out).UpdatesUntil == nil {
		t.Errorf("refusal = %v", out)
	}
	s.set(tenantID, bson.D{{Key: "entitlement.granted_version", Value: "2.2.0"}})
	out = s.want(200, "", "acc_1", "POST", "/v1/devices/validate", validate("2.2.0"))
	if p := s.token(out); p.UpdatesUntil.Before(time.Now().UTC().AddDate(0, 0, -31)) || p.UpdatesUntil.After(time.Now().UTC().AddDate(0, 0, -28)) {
		t.Errorf("updates until = %v, want just after 2.2.0", p.UpdatesUntil)
	}
	out = s.want(403, "version_not_entitled", "acc_1", "POST", "/v1/devices/validate", validate("2.3.0"))
	if out["max_entitled_version"] != "2.2.0" {
		t.Errorf("max = %v", out["max_entitled_version"])
	}
	paid := time.Now().UTC().AddDate(0, 1, 0)
	s.set(tenantID, bson.D{{Key: "entitlement.cloud", Value: model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: paid}}})
	out = s.want(200, "", "acc_1", "POST", "/v1/devices/validate", validate("2.3.0"))
	if p := s.token(out); p.UpdatesUntil.Before(paid.Add(-time.Second)) {
		t.Errorf("updates until = %v, want %v", p.UpdatesUntil, paid)
	}
}

// Members bind into the tenant that invited them.
func TestV1Facade_Members(t *testing.T) {
	s := newStack(t, true, "")
	at := time.Now().UTC()
	tn := &model.Tenant{
		ID: "tnt_1", AccountID: "acc_1", Name: "متجر", Status: model.TenantActive, CreatedAt: at,
		Entitlement: &model.Entitlement{Modules: []string{"pos"}, UpdatesUntil: at.AddDate(1, 0, 0)},
		Roles:       []model.TenantRole{{ID: "rol_a", Permissions: []string{"devices.activate"}}, {ID: "rol_b", Permissions: []string{"orders.view"}}},
	}
	if err := s.store.InsertTenant(s.ctx, tn); err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.TenantMember{
		{ID: "mem_1", TenantID: "tnt_1", AccountID: "acc_1", Role: model.RoleOwner},
		{ID: "mem_2", TenantID: "tnt_1", AccountID: "acc_tech", Role: model.RoleMember, RoleID: "rol_a", BranchIDs: []string{"b2"}},
		{ID: "mem_3", TenantID: "tnt_1", AccountID: "acc_cashier", Role: model.RoleMember, RoleID: "rol_b"},
	} {
		if err := s.store.InsertMember(s.ctx, &m); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"b1", "b2"} {
		if err := s.store.UpsertBranch(s.ctx, &model.Branch{ID: id, TenantID: "tnt_1", Name: id, Seats: 1, Status: model.BranchActive, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	owner := s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	tech := s.want(200, "", "acc_tech", "POST", "/v1/devices/bind", v1Bind("m2", ""))
	if d, _ := s.store.BranchDeviceByID(s.ctx, tech["device_id"].(string)); d.BranchID != "b2" {
		t.Errorf("the member's PC is in %q, want their branch b2", d.BranchID)
	}
	s.want(403, "forbidden_permission", "acc_cashier", "POST", "/v1/devices/bind", v1Bind("m3", ""))
	s.want(403, "forbidden_scope", "acc_tech", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	s.want(403, "forbidden_scope", "acc_tech", "POST", "/v1/devices/release", obj{"device_id": owner["device_id"]})
	s.want(403, "forbidden_permission", "acc_cashier", "POST", "/v1/devices/release", obj{"device_id": owner["device_id"]})

	var got []string
	for _, account := range []string{"acc_1", "acc_tech", "acc_cashier"} {
		me := s.want(200, "", account, "GET", "/v1/me", nil)
		for _, d := range me["devices"].([]any) {
			got = append(got, account+":"+d.(obj)["MachineID"].(string))
		}
	}
	slices.Sort(got)
	if want := []string{"acc_1:m1", "acc_1:m2", "acc_tech:m2"}; !slices.Equal(got, want) {
		t.Errorf("devices seen = %v, want %v", got, want)
	}
	// Renewing needs no permission: the PC is activated already.
	s.want(200, "", "acc_tech", "POST", "/v1/devices/validate", obj{"machine_id": "m2"})
}

// After migration the old License and Device rows are still there. They must
// not keep a PC running that was released under the new system.
func TestV1Facade_NoWayBackToTheOldLicense(t *testing.T) {
	s := newStack(t, false, "")
	if err := s.store.InsertLicense(s.ctx, &model.License{ID: "lic_1", Key: "K", AccountID: "acc_1", Type: model.LicensePaid, Status: model.LicenseActive}); err != nil {
		t.Fatal(err)
	}
	s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	tn := s.want(201, "", "acc_1", "POST", "/v1/tenants", obj{"name": "متجر"})
	id := tn["ID"].(string)
	s.set(id, bson.D{{Key: "entitlement", Value: model.Entitlement{Modules: []string{"pos"}, UpdatesUntil: time.Now(), PendingBranch: &model.PendingBranch{PCSlots: 1}}}})

	s.want(404, "", "acc_1", "POST", "/v1/devices/validate", obj{"machine_id": "m1"})
	out := s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	if out["license_id"] != id {
		t.Errorf("license = %v, want the tenant", out["license_id"])
	}
	me := s.want(200, "", "acc_1", "GET", "/v1/me", nil)
	if l := me["licenses"].([]any); len(l) != 1 || l[0].(obj)["ID"] != id {
		t.Errorf("licenses = %v", l)
	}
	s.want(200, "", "acc_1", "POST", "/v1/devices/release", obj{"device_id": out["device_id"]})
	s.want(404, "", "acc_1", "POST", "/v1/devices/validate", obj{"machine_id": "m1"})
}

// The whole first day of an old desktop: bind before any tenant exists,
// register its own company and branch, link the branch. One PC, one slot.
func TestV1Facade_OldDesktopFirstRun(t *testing.T) {
	s := newStack(t, true, "")
	bound := s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", "2.3.0"))
	list := s.callList("acc_1", "/v1/tenants")
	if len(list) != 1 || list[0].(obj)["Status"] != "active" {
		t.Fatalf("tenants = %v", list)
	}
	id := list[0].(obj)["ID"].(string)
	base := "/v1/tenants/" + id
	// The desktop reads the list without checking for null.
	if b, ok := s.want(200, "", "acc_1", "GET", base, nil)["Branches"].([]any); !ok || len(b) != 0 {
		t.Fatalf("branches of a new tenant = %v, want an empty list", b)
	}
	s.want(200, "", "acc_1", "PUT", base+"/company", obj{"id": companyA, "name": "شركة النور", "phone": "", "address": "", "tax_number": ""})
	add := obj{"id": branchA, "company_id": companyA, "name": "الرئيسي", "seats": 1, "phone1": "010"}
	s.want(201, "", "acc_1", "POST", base+"/branches", add)
	s.want(201, "", "acc_1", "POST", base+"/branches", add) // it repeats this freely
	second := obj{"id": branchB, "company_id": companyA, "name": "ثان", "seats": 1}
	s.want(409, "branch_limit", "acc_1", "POST", base+"/branches", second)

	linked := s.want(200, "", "acc_1", "POST", base+"/branches/"+branchA+"/bind", activateBody("m1"))
	if linked["ID"] != bound["device_id"] || linked["BranchID"] != branchA {
		t.Errorf("linked = %v, want the binding from the start", linked)
	}
	s.want(409, "", "acc_1", "POST", base+"/branches/"+branchA+"/bind", activateBody("m2"))
	bundle := s.want(200, "", "acc_1", "GET", base, nil)
	if bundle["Tenant"].(obj)["Name"] != "شركة النور" {
		t.Errorf("tenant name = %v", bundle["Tenant"].(obj)["Name"])
	}
	if b := bundle["Branches"].([]any)[0].(obj); b["ActiveDevices"] != float64(1) || b["Seats"] != float64(1) {
		t.Errorf("branch = %v", b)
	}
	out := s.want(200, "", "acc_1", "POST", "/v1/devices/validate", obj{"machine_id": "m1", "app_version": "2.3.0"})
	if out["device_id"] != bound["device_id"] {
		t.Error("validate sees another binding")
	}
}

func oldPaidLicense(account string, updatesUntil time.Time) *model.License {
	return &model.License{ID: "lic_1", Key: "K", AccountID: account, Type: model.LicensePaid, Status: model.LicenseActive, UpdatesUntil: &updatesUntil}
}

// Installed desktops show an error as it is, unless it contains one of these
// words (ValidateLicenseViewModel.TranslateError). "invalid or expired code"
// was shown as an expired license.
func TestDesktopMessages_SayWhatHappened(t *testing.T) {
	s := newStack(t, true, "")
	shown := func(out obj, about string) {
		t.Helper()
		msg, _ := out["error"].(string)
		for _, w := range []string{"trial", "no available license", "suspended", "expired"} {
			if strings.Contains(msg, w) {
				t.Errorf("the desktop replaces %q because of %q", msg, w)
			}
		}
		if !strings.Contains(msg, about) {
			t.Errorf("message %q does not mention %q", msg, about)
		}
	}
	shown(s.want(401, "", "", "POST", "/v1/auth/email/verify", obj{"email": "a@shop.test", "code": "000000"}), "رمز التحقق")

	out := s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", ""))
	s.set(out["license_id"].(string), bson.D{{Key: "entitlement.trial_ends_at", Value: time.Now().Add(-time.Minute)}})
	shown(s.want(402, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", "")), "الفترة التجريبية")
}
