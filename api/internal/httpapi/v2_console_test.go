package httpapi

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/model"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// shop is a merchant on trial with two branches (2 PC slots in A, 1 in B) and
// these accounts besides the owner acc_1:
//
//	reader    branches.view
//	manager   branches.view, branches.manage, company.manage
//	limited   the manager's role, in branch A only
//	stranger  a member whose role has none of these
func (s *stack) shop() (tenantID string) {
	s.t.Helper()
	if _, err := catalog.New(s.store).Seed(s.ctx); err != nil {
		s.t.Fatal(err)
	}
	must := func(err error) {
		s.t.Helper()
		if err != nil {
			s.t.Fatal(err)
		}
	}
	tenantID = s.want(201, "", "acc_1", "POST", "/v1/tenants", obj{"name": "متجر"})["ID"].(string)
	base := "/v1/tenants/" + tenantID
	s.want(200, "", "acc_1", "PUT", base+"/company", obj{"name": "شركة"})
	s.want(201, "", "acc_1", "POST", base+"/branches", obj{"id": branchA, "name": "فرع أ"})
	at := time.Now().UTC()
	must(s.store.SetBranchSeats(s.ctx, branchA, 2, at))
	must(s.store.UpsertBranch(s.ctx, &model.Branch{
		ID: branchB, TenantID: tenantID, Name: "فرع ب", Seats: 1, AribLinkSlots: 1, Status: model.BranchActive, CreatedAt: at,
	}))
	for role, codes := range map[string][]string{
		"reader":   {"branches.view"},
		"manager":  {"branches.view", "branches.manage", "company.manage", "devices.activate"},
		"stranger": {"catalog.view"},
	} {
		must(s.store.AddTenantRole(s.ctx, tenantID, model.TenantRole{ID: "rol_" + role, Name: role, Permissions: codes}))
	}
	for account, m := range map[string]model.TenantMember{
		"reader":   {RoleID: "rol_reader"},
		"manager":  {RoleID: "rol_manager"},
		"limited":  {RoleID: "rol_manager", BranchIDs: []string{branchA}},
		"stranger": {RoleID: "rol_stranger"},
	} {
		m.ID, m.TenantID, m.AccountID, m.Role = "mem_"+account, tenantID, account, model.RoleMember
		must(s.store.InsertMember(s.ctx, &m))
	}
	return tenantID
}

// A deployed desktop that moves to another branch binds the new one and then
// releases the old binding. The bind has freed the old slot by then, so refusing
// to release an active PC costs it nothing.
func TestConsoleRelease_AfterAnOldDesktopMovedBranch(t *testing.T) {
	s := newStack(t, true, "")
	base := "/v1/tenants/" + s.shop()
	bind := func(branch, machine string) string {
		t.Helper()
		return s.want(200, "", "acc_1", "POST", base+"/branches/"+branch+"/bind", activateBody(machine))["ID"].(string)
	}
	old := bind(branchB, "m1") // B has one slot
	moved := bind(branchA, "m1")

	if d, err := s.store.BranchDeviceByID(s.ctx, old); err != nil || d.Status != model.DeviceReleased || d.ReleasedBy != model.ReleasedByMove {
		t.Fatalf("the old binding after the move: %+v, %v", d, err)
	}
	bind(branchB, "m2") // its slot is free for another PC
	for range 2 {
		out := s.want(200, "", "acc_1", "POST", base+"/devices/"+old+"/release", obj{})
		if out["status"] != "released" {
			t.Errorf("answer = %v", out)
		}
	}
	if d, err := s.store.BranchDeviceByID(s.ctx, moved); err != nil || d.Status != model.DeviceActive {
		t.Errorf("the PC in its new branch: %+v, %v", d, err)
	}
}

// Only the PC itself, or the admin, frees a slot that is in use.
func TestConsoleRelease_RefusedForAnActivePC(t *testing.T) {
	s := newStack(t, true, "")
	base := "/v1/tenants/" + s.shop()
	id := s.want(200, "", "acc_1", "POST", base+"/branches/"+branchA+"/bind", activateBody("m1"))["ID"].(string)
	for _, account := range []string{"acc_1", "manager", "limited"} {
		s.want(409, "release_in_app", account, "POST", base+"/devices/"+id+"/release", obj{})
	}
	if d, err := s.store.BranchDeviceByID(s.ctx, id); err != nil || d.Status != model.DeviceActive {
		t.Fatalf("after the refusals: %+v, %v", d, err)
	}

	// The old system keeps its release.
	old := newStack(t, false, "")
	base = "/v1/tenants/" + old.want(201, "", "acc_1", "POST", "/v1/tenants", obj{"name": "متجر"})["ID"].(string)
	old.want(200, "", "acc_1", "PUT", base+"/company", obj{"name": "شركة"})
	old.want(201, "", "acc_1", "POST", base+"/branches", obj{"id": branchA, "name": "فرع أ"})
	id = old.want(200, "", "acc_1", "POST", base+"/branches/"+branchA+"/bind", activateBody("m1"))["ID"].(string)
	old.want(200, "", "acc_1", "POST", base+"/devices/"+id+"/release", obj{})
	if d, err := old.store.BranchDeviceByID(old.ctx, id); err != nil || d.Status != model.DeviceReleased {
		t.Fatalf("old system: %+v, %v", d, err)
	}
}

func pcOrder(branch string, qty int) []obj {
	return []obj{{"code": "extra_pc", "qty": qty, "branch_id": branch}}
}

const pricePC = 2000_00 // the seeded price of one extra PC

func TestConsoleRoutes_WhoMayCallThem(t *testing.T) {
	s := newStack(t, true, "")
	base := "/v2/tenants/" + s.shop()
	order := obj{"lines": pcOrder(branchA, 1), "expected_total": pricePC}
	const ok, view, manage, allBranches = "", "branches.view", "company.manage", "forbidden_unscoped"
	for _, tc := range []struct {
		method, path             string
		body                     any
		reader, limited, missing string // missing: what the stranger lacks
	}{
		{"GET", "/entitlement", nil, ok, ok, view},
		{"GET", "/devices", nil, ok, ok, view},
		{"GET", "/invoices", nil, ok, allBranches, view},
		{"GET", "/catalog", nil, manage, allBranches, manage},
		{"POST", "/orders/preview", obj{"lines": pcOrder(branchA, 1)}, manage, allBranches, manage},
		{"POST", "/orders", order, manage, allBranches, manage},
		{"POST", "/trial-cloud", nil, manage, allBranches, manage},
	} {
		s.want(401, "", "", tc.method, base+tc.path, tc.body)
		s.want(403, "", "acc_other", tc.method, base+tc.path, tc.body)
		if out := s.want(403, "forbidden_permission", "stranger", tc.method, base+tc.path, tc.body); out["required"] != tc.missing {
			t.Errorf("%s: stranger lacks %v, want %s", tc.path, out["required"], tc.missing)
		}
		if tc.reader == ok {
			s.want(200, "", "reader", tc.method, base+tc.path, tc.body)
		} else {
			s.want(403, "forbidden_permission", "reader", tc.method, base+tc.path, tc.body)
		}
		if tc.limited == ok {
			s.want(200, "", "limited", tc.method, base+tc.path, tc.body)
		} else {
			s.want(403, tc.limited, "limited", tc.method, base+tc.path, tc.body)
		}
	}
	if list, err := s.store.InvoicesByTenant(s.ctx, base[len("/v2/tenants/"):]); err != nil || len(list) != 0 {
		t.Errorf("a refused order was stored: %v, %v", list, err)
	}
	s.want(200, "", "manager", "GET", base+"/catalog", nil)
}

func TestConsoleRoutes_OldSystemAnswersNotMigrated(t *testing.T) {
	s := newStack(t, false, "")
	base := "/v2/tenants/" + s.want(201, "", "acc_1", "POST", "/v1/tenants", obj{"name": "متجر"})["ID"].(string)
	s.want(409, "not_migrated", "acc_1", "GET", base+"/entitlement", nil)
	s.want(409, "not_migrated", "acc_1", "GET", base+"/devices", nil)
	s.want(409, "not_migrated", "acc_1", "GET", base+"/catalog", nil)
	s.want(409, "not_migrated", "acc_1", "POST", base+"/orders", obj{"lines": pcOrder(branchA, 1), "expected_total": 1})
	s.want(409, "not_migrated", "acc_1", "POST", base+"/trial-cloud", nil)
}

func names(list any, key string) []string {
	out := []string{}
	for _, x := range list.([]any) {
		out = append(out, x.(map[string]any)[key].(string))
	}
	slices.Sort(out)
	return out
}

func TestConsoleEntitlement_BranchLimitedMember(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.shop()
	base := "/v2/tenants/" + tenantID
	for branch, machine := range map[string]string{branchA: "m1", branchB: "m2"} {
		s.want(200, "", "acc_1", "POST", "/v1/tenants/"+tenantID+"/branches/"+branch+"/bind", activateBody(machine))
	}

	out := s.want(200, "", "acc_1", "GET", base+"/entitlement", nil)
	if want := []string{"branches", "cloud", "tenant_id", "trial", "updates_included_until"}; !slices.Equal(keys(out), want) {
		t.Errorf("keys = %v, want %v", keys(out), want)
	}
	if got := names(out["branches"], "name"); !slices.Equal(got, []string{"فرع أ", "فرع ب"}) {
		t.Errorf("owner's branches = %v", got)
	}
	a := out["branches"].([]any)[0].(map[string]any)
	if a["pc_slots"] != 2.0 || a["pcs_in_use"] != 1.0 || a["ariblink_slots"] != 1.0 {
		t.Errorf("branch A = %v", a)
	}
	if trial := out["trial"].(map[string]any); trial["state"] != "active" || trial["days_left"] != 7.0 {
		t.Errorf("trial = %v", trial)
	}
	if cloud := out["cloud"].(map[string]any); cloud["state"] != "none" || cloud["free_available"] != true || cloud["ready"] != false {
		t.Errorf("cloud = %v", cloud)
	}
	devices := s.want(200, "", "acc_1", "GET", base+"/devices", nil)["devices"]
	if got := names(devices, "machine_name"); !slices.Equal(got, []string{"POS-m1", "POS-m2"}) {
		t.Errorf("owner's devices = %v", got)
	}
	if got, want := keys(devices.([]any)[0].(map[string]any)), []string{"activated_at", "branch_id", "id", "last_seen_at", "machine_name", "os"}; !slices.Equal(got, want) {
		t.Errorf("device keys = %v, want %v", got, want)
	}

	if got := names(s.want(200, "", "limited", "GET", base+"/entitlement", nil)["branches"], "id"); !slices.Equal(got, []string{branchA}) {
		t.Errorf("limited member's branches = %v", got)
	}
	if got := names(s.want(200, "", "limited", "GET", base+"/devices", nil)["devices"], "branch_id"); !slices.Equal(got, []string{branchA}) {
		t.Errorf("limited member's devices are in %v", got)
	}

	// Released PCs are the admin's business.
	list, err := s.store.ActiveBranchDevicesByTenant(s.ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if _, err := s.store.FreeBranchDevice(s.ctx, d.ID, model.ReleasedByApp, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if left := s.want(200, "", "acc_1", "GET", base+"/devices", nil)["devices"].([]any); len(left) != 0 {
		t.Errorf("released PCs are listed: %v", left)
	}
}

// The first branch waits without a name or id. It is none of the branches a
// limited member may see.
func TestConsoleEntitlement_PendingBranch(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))["tenant_id"].(string)
	base := "/v2/tenants/" + tenantID
	if err := s.store.AddTenantRole(s.ctx, tenantID, model.TenantRole{ID: "rol_reader", Name: "reader", Permissions: []string{"branches.view"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.InsertMember(s.ctx, &model.TenantMember{ID: "mem_1", TenantID: tenantID, AccountID: "limited", Role: model.RoleMember, RoleID: "rol_reader", BranchIDs: []string{branchB}}); err != nil {
		t.Fatal(err)
	}
	owner := s.want(200, "", "acc_1", "GET", base+"/entitlement", nil)["branches"].([]any)
	if len(owner) != 1 || owner[0].(map[string]any)["pending"] != true || owner[0].(map[string]any)["pcs_in_use"] != 1.0 {
		t.Errorf("owner sees %v", owner)
	}
	if list := s.want(200, "", "limited", "GET", base+"/entitlement", nil)["branches"].([]any); len(list) != 0 {
		t.Errorf("limited member sees %v", list)
	}
	if list := s.want(200, "", "limited", "GET", base+"/devices", nil)["devices"].([]any); len(list) != 0 {
		t.Errorf("limited member sees %v", list)
	}
}

func TestConsoleOrder_ChangesNothingUntilPaid(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.shop()
	base := "/v2/tenants/" + tenantID
	owned := func() (model.Entitlement, int) {
		t.Helper()
		tn, err := s.store.TenantByID(s.ctx, tenantID)
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.store.BranchByID(s.ctx, branchA)
		if err != nil {
			t.Fatal(err)
		}
		return *tn.Entitlement, b.Seats
	}
	before, _ := owned()

	quote := s.want(200, "", "acc_1", "POST", base+"/orders/preview", obj{"lines": pcOrder(branchA, 2)})
	if want := []string{"currency", "lines", "total"}; !slices.Equal(keys(quote), want) || quote["total"] != 2.0*pricePC {
		t.Errorf("preview = %v", quote)
	}
	inv := s.want(201, "", "acc_1", "POST", base+"/orders", obj{"lines": pcOrder(branchA, 2), "expected_total": quote["total"]})["invoice"].(map[string]any)
	if want := []string{"applied", "created_at", "currency", "id", "lines", "number", "status", "total"}; !slices.Equal(keys(inv), want) {
		t.Errorf("invoice keys = %v, want %v", keys(inv), want)
	}
	if inv["number"] != 1.0 || inv["status"] != "pending" || inv["total"] != quote["total"] {
		t.Errorf("invoice = %v", inv)
	}
	if after, seats := owned(); seats != 2 || !after.UpdatesUntil.Equal(before.UpdatesUntil) || !after.TrialEndsAt.Equal(*before.TrialEndsAt) {
		t.Error("an unpaid order changed what the tenant owns")
	}

	s.admin(200, "", "POST", "/v2/admin/invoices/"+inv["id"].(string)+"/pay", nil)
	if _, seats := owned(); seats != 4 {
		t.Errorf("slots after paying = %d, want 4", seats)
	}
	list := s.want(200, "", "reader", "GET", base+"/invoices", nil)["invoices"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["status"] != "paid" || list[0].(map[string]any)["applied"] != true || list[0].(map[string]any)["paid_at"] == nil {
		t.Errorf("invoices = %v", list)
	}
}

func TestConsoleOrder_Refusals(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.shop()
	base := "/v2/tenants/" + tenantID
	line := func(code string) []obj {
		return []obj{{"code": code, "qty": 1, "branch_id": branchA, "branch_name": "ج"}}
	}
	place := func(status int, code string, lines []obj, total int) {
		t.Helper()
		s.want(status, code, "acc_1", "POST", base+"/orders", obj{"lines": lines, "expected_total": total})
	}
	for _, code := range []string{"extra_ariblink", "cloud_branch_month", "cloud_branch_year"} {
		s.noPrice(code)
		place(409, "no_price", line(code), 1)
	}
	place(400, "invalid_line", line("updates_year"), 1000_00) // the trial has none to extend
	place(400, "invalid_line", line("gold"), 1)
	place(400, "invalid_line", []obj{}, 0)
	place(400, "invalid_line", pcOrder("0d5f0c33-9d3a-7b21-a000-0000000000ff", 1), pricePC)
	place(400, "invalid_line", pcOrder(branchA, 0), 0)
	place(409, "total_changed", pcOrder(branchA, 1), 1)
	s.want(400, "invalid_request", "acc_1", "POST", base+"/orders", obj{"lines": pcOrder(branchA, 1)})
	s.want(400, "invalid_request", "acc_1", "POST", base+"/orders", obj{"lines": []obj{{"code": "extra_pc", "qty": 1, "branch_id": branchA, "unit_amount": 1}}, "expected_total": 1})
	s.want(400, "invalid_request", "acc_1", "POST", base+"/orders", obj{"lines": pcOrder(branchA, 1), "expected_total": pricePC, "notes": "x"})

	// Cloud includes updates.
	s.set(tenantID, bson.D{
		{Key: "entitlement.trial_ends_at", Value: nil},
		{Key: "entitlement.cloud", Value: model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: time.Now().Add(24 * time.Hour)}},
	})
	place(400, "invalid_line", line("updates_year"), 1000_00)
	place(400, "invalid_line", line("base_package"), 4000_00)
	if list := s.want(200, "", "acc_1", "GET", base+"/invoices", nil)["invoices"].([]any); len(list) != 0 {
		t.Errorf("refused orders were stored: %v", list)
	}
}

func TestConsoleCatalog_OffersOnlyWhatCanBeOrdered(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.shop()
	base := "/v2/tenants/" + tenantID
	offers := func(want ...string) {
		t.Helper()
		var got []string
		for _, it := range s.want(200, "", "acc_1", "GET", base+"/catalog", nil)["items"].([]any) {
			got = append(got, it.(map[string]any)["code"].(string))
		}
		if !slices.Equal(got, want) {
			t.Errorf("offered %v, want %v", got, want)
		}
	}
	paid := bson.E{Key: "entitlement.trial_ends_at", Value: nil}
	cloud := func(until time.Duration) bson.E {
		return bson.E{Key: "entitlement.cloud", Value: model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: time.Now().Add(until)}}
	}

	offers("base_package", "extra_branch", "extra_pc", "extra_ariblink", "cloud_branch_month", "cloud_branch_year")
	s.set(tenantID, bson.D{paid})
	offers("extra_branch", "extra_pc", "extra_ariblink", "updates_year", "cloud_branch_month", "cloud_branch_year")
	s.set(tenantID, bson.D{paid, cloud(-time.Hour)})
	offers("extra_branch", "extra_pc", "extra_ariblink", "updates_year", "cloud_branch_month", "cloud_branch_year")
	s.set(tenantID, bson.D{paid, cloud(time.Hour)})
	offers("extra_branch", "extra_pc", "extra_ariblink", "cloud_branch_month", "cloud_branch_year")

	// An item without a price is not offered. Neither is a new branch when it
	// would owe its share of a cloud period that has no price.
	s.noPrice("extra_ariblink", "cloud_branch_month", "cloud_branch_year")
	offers("extra_pc")
	s.set(tenantID, bson.D{paid, cloud(-time.Hour)})
	offers("extra_branch", "extra_pc", "updates_year")
	s.set(tenantID, bson.D{paid, cloud(time.Hour)})
	if _, err := catalog.New(s.store).SetPrice(s.ctx, "cloud_branch_month", 300_00, "a"); err != nil {
		t.Fatal(err)
	}
	offers("extra_branch", "extra_pc", "cloud_branch_month")

	item := s.want(200, "", "acc_1", "GET", base+"/catalog", nil)["items"].([]any)[1].(map[string]any)
	if want := []string{"amount", "code", "currency"}; !slices.Equal(keys(item), want) || item["amount"] != float64(pricePC) {
		t.Errorf("item = %v", item)
	}
}

// Clicking twice, or ordering again while the first invoice waits, leads to the
// invoice that is there already.
func TestConsoleOrder_TheSameOrderTwice(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.shop()
	base := "/v2/tenants/" + tenantID
	order := func(lines []obj, total int) (int, map[string]any) {
		t.Helper()
		return s.call("acc_1", "POST", base+"/orders", obj{"lines": lines, "expected_total": total})
	}
	stored := func(want int) {
		t.Helper()
		if list, err := s.store.InvoicesByTenant(s.ctx, tenantID); err != nil || len(list) != want {
			t.Fatalf("%d invoices, want %d (%v)", len(list), want, err)
		}
	}
	number := func(out map[string]any) any { return out["invoice"].(map[string]any)["number"] }

	created, answers := 0, make([]map[string]any, 8)
	var mu sync.Mutex
	var wg sync.WaitGroup
	s.call("acc_1", "GET", base+"/invoices", nil) // stores the account before the race
	for i := range answers {
		wg.Go(func() {
			status, out := order(pcOrder(branchA, 1), pricePC)
			mu.Lock()
			defer mu.Unlock()
			answers[i] = out
			if status == http.StatusCreated {
				created++
			} else if status != http.StatusConflict || out["code"] != "order_pending" {
				t.Errorf("%d %v", status, out)
			}
		})
	}
	wg.Wait()
	stored(1)
	if created != 1 {
		t.Errorf("%d orders were created, want 1", created)
	}
	for _, out := range answers {
		if number(out) != number(answers[0]) {
			t.Errorf("invoice %v and %v for one order", number(out), number(answers[0]))
		}
	}
	first := answers[0]["invoice"].(map[string]any)["id"].(string)

	// Another branch or quantity is another order.
	for _, lines := range [][]obj{pcOrder(branchB, 1), pcOrder(branchA, 2)} {
		if status, out := order(lines, pricePC*lines[0]["qty"].(int)); status != 201 {
			t.Fatalf("%d %v", status, out)
		}
	}
	stored(3)

	// A changed price does not make it a new order either.
	if _, err := catalog.New(s.store).SetPrice(s.ctx, "extra_pc", 2500_00, "a"); err != nil {
		t.Fatal(err)
	}
	if status, out := order(pcOrder(branchA, 1), 2500_00); status != 409 || out["code"] != "order_pending" || out["invoice"].(map[string]any)["total"] != float64(pricePC) {
		t.Fatalf("%d %v", status, out)
	}

	// Paid or cancelled, the same thing can be ordered again.
	s.admin(200, "", "POST", "/v2/admin/invoices/"+first+"/pay", nil)
	status, out := order(pcOrder(branchA, 1), 2500_00)
	if status != 201 {
		t.Fatalf("after paying: %d %v", status, out)
	}
	s.admin(200, "", "POST", "/v2/admin/invoices/"+out["invoice"].(map[string]any)["id"].(string)+"/cancel", obj{"reason": "x"})
	if status, out := order(pcOrder(branchA, 1), 2500_00); status != 201 {
		t.Fatalf("after cancelling: %d %v", status, out)
	}
}

// The base package is sold once, so any open invoice for it counts: with other
// lines, issued by the admin, or paid and not applied yet.
func TestConsoleOrder_BasePackageOnce(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.shop()
	base := "/v2/tenants/" + tenantID
	pkg := obj{"code": "base_package", "qty": 1}
	inv := s.admin(201, "", "POST", "/v2/admin/tenants/"+tenantID+"/invoices", obj{"lines": []obj{pkg}, "notes": "خصم خاص"})["invoice"].(map[string]any)

	pending := func() map[string]any {
		t.Helper()
		alone := s.want(409, "order_pending", "acc_1", "POST", base+"/orders", obj{"lines": []obj{pkg}, "expected_total": 4000_00})
		s.want(409, "order_pending", "acc_1", "POST", base+"/orders", obj{"lines": append(pcOrder(branchA, 1), pkg), "expected_total": 6000_00})
		return alone["invoice"].(map[string]any)
	}
	got := pending()
	if got["id"] != inv["ID"] {
		t.Errorf("answered with %v, want the admin's invoice", got)
	}
	for _, private := range []string{"notes", "created_by", "source"} {
		if _, ok := got[private]; ok {
			t.Errorf("the merchant sees %s", private)
		}
	}
	if _, err := s.store.MarkInvoicePaid(s.ctx, inv["ID"].(string), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := pending(); got["status"] != "paid" || got["applied"] != false {
		t.Errorf("paid and not applied: %v", got)
	}
	s.admin(200, "", "POST", "/v2/admin/invoices/"+inv["ID"].(string)+"/apply", nil)
	s.want(400, "invalid_line", "acc_1", "POST", base+"/orders", obj{"lines": []obj{pkg}, "expected_total": 4000_00})
}

func (s *stack) shard() {
	s.t.Helper()
	at := time.Now().UTC()
	if err := s.store.UpsertShard(s.ctx, &model.Shard{ID: "shd_1", GatewayURL: "http://127.0.0.1:1", Status: model.ShardActive, CreatedAt: at, UpdatedAt: at}); err != nil {
		s.t.Fatal(err)
	}
}

func TestConsoleTrialCloud(t *testing.T) {
	s := newStack(t, true, "")
	tenantID := s.shop()
	base := "/v2/tenants/" + tenantID
	tenant := func() *model.Tenant {
		t.Helper()
		tn, err := s.store.TenantByID(s.ctx, tenantID)
		if err != nil {
			t.Fatal(err)
		}
		return tn
	}
	audits := func() int64 {
		t.Helper()
		n, err := s.store.Audit.CountDocuments(s.ctx, bson.D{{Key: "action", Value: "trial.start_cloud"}, {Key: "target", Value: tenantID}})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// No shard yet: the cloud starts, its database does not. Trying again finishes.
	s.want(503, "provision_failed", "manager", "POST", base+"/trial-cloud", nil)
	cloud := s.want(200, "", "acc_1", "GET", base+"/entitlement", nil)["cloud"].(map[string]any)
	if cloud["free"] != true || cloud["ready"] != false || cloud["free_available"] != true {
		t.Errorf("not provisioned yet: %v", cloud)
	}
	s.shard()
	cloud = s.want(200, "", "manager", "POST", base+"/trial-cloud", nil)["cloud"].(map[string]any)
	if cloud["free"] != true || cloud["ready"] != true || cloud["free_available"] != false {
		t.Errorf("started: %v", cloud)
	}
	tn := tenant()
	if e := tn.Entitlement; e.Cloud == nil || e.Cloud.Interval != model.CloudTrial || !e.Cloud.PaidUntil.Equal(*e.TrialEndsAt) || tn.DBName == "" || tn.ShardID != "shd_1" {
		t.Fatalf("tenant = %+v, cloud %+v", tn, e.Cloud)
	}
	s.want(200, "", "acc_1", "POST", base+"/trial-cloud", nil)
	if again := tenant(); !again.UpdatedAt.Equal(tn.UpdatedAt) || *again.Entitlement.Cloud != *tn.Entitlement.Cloud {
		t.Error("repeating it changed the tenant")
	}
	if n := audits(); n != 1 {
		t.Errorf("%d audit records, want 1", n)
	}
	if list := s.want(200, "", "acc_1", "GET", base+"/invoices", nil)["invoices"].([]any); len(list) != 0 {
		t.Errorf("free cloud has an invoice: %v", list)
	}
}

func TestConsoleTrialCloud_Refusals(t *testing.T) {
	s := newStack(t, true, "")
	s.shard()
	tenantID := s.shop()
	soon, past := time.Now().Add(time.Hour), time.Now().Add(-time.Minute)
	for name, tc := range map[string]struct {
		trialEnds any
		cloud     any
		code      string
	}{
		"trial over":             {past, nil, "no_trial"},
		"paid the base package":  {nil, nil, "no_trial"},
		"free cloud over":        {past, model.CloudSubscription{Interval: model.CloudTrial, PaidUntil: past}, "no_trial"},
		"paid cloud":             {soon, model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: soon}, "cloud_exists"},
		"paid cloud that lapsed": {soon, model.CloudSubscription{Interval: model.CloudYearly, PaidUntil: past}, "cloud_exists"},
	} {
		s.set(tenantID, bson.D{{Key: "entitlement.trial_ends_at", Value: tc.trialEnds}, {Key: "entitlement.cloud", Value: tc.cloud}})
		before, _ := s.store.TenantByID(s.ctx, tenantID)
		out := s.want(200, "", "acc_1", "GET", "/v2/tenants/"+tenantID+"/entitlement", nil)
		if out["cloud"].(map[string]any)["free_available"] != false {
			t.Errorf("%s: offered", name)
		}
		s.want(409, tc.code, "acc_1", "POST", "/v2/tenants/"+tenantID+"/trial-cloud", nil)
		if after, _ := s.store.TenantByID(s.ctx, tenantID); !after.UpdatedAt.Equal(before.UpdatedAt) || after.DBName != "" {
			t.Errorf("%s: the refusal changed the tenant", name)
		}
	}
}

// There are no transactions, so whatever happens at the same moment must leave a
// state that one order of events could have given.
func TestConsoleTrialCloud_Races(t *testing.T) {
	s := newStack(t, true, "")
	s.shard()
	tenantID := s.shop()
	pay := func() {
		inv := s.admin(201, "", "POST", "/v2/admin/tenants/"+tenantID+"/invoices", obj{"lines": []obj{{"code": "base_package", "qty": 1}}})["invoice"].(map[string]any)
		s.admin(200, "", "POST", "/v2/admin/invoices/"+inv["ID"].(string)+"/pay", nil)
	}
	for name, tc := range map[string]struct {
		other func(ends time.Time)
		check func(e model.Entitlement, ends time.Time, status int) bool
	}{
		"base package paid": {
			func(time.Time) { pay() },
			// Started first, it stays free until the trial's date. Otherwise refused.
			func(e model.Entitlement, ends time.Time, status int) bool {
				if e.TrialEndsAt != nil {
					return false
				}
				if status == 409 {
					return e.Cloud == nil
				}
				return status == 200 && e.Cloud != nil && e.Cloud.Interval == model.CloudTrial && e.Cloud.PaidUntil.Equal(ends)
			},
		},
		"trial extended": {
			func(ends time.Time) {
				s.admin(200, "", "POST", "/v2/admin/tenants/"+tenantID+"/trial/extend", obj{"trial_ends_at": ends.Add(48 * time.Hour), "reason": "x"})
			},
			func(e model.Entitlement, ends time.Time, status int) bool {
				return status == 200 && e.TrialEndsAt.Equal(ends.Add(48*time.Hour)) && e.Cloud != nil && e.Cloud.PaidUntil.Equal(*e.TrialEndsAt)
			},
		},
	} {
		s.call("acc_1", "GET", "/v2/tenants/"+tenantID+"/invoices", nil)
		for range 15 {
			ends := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Millisecond)
			s.set(tenantID, bson.D{{Key: "entitlement.trial_ends_at", Value: ends}, {Key: "entitlement.cloud", Value: nil}, {Key: "db_name", Value: ""}, {Key: "shard_id", Value: ""}})
			var status int
			var wg sync.WaitGroup
			wg.Go(func() { status, _ = s.call("acc_1", "POST", "/v2/tenants/"+tenantID+"/trial-cloud", nil) })
			wg.Go(func() { tc.other(ends) })
			wg.Wait()
			tn, err := s.store.TenantByID(s.ctx, tenantID)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.check(*tn.Entitlement, ends, status) {
				t.Fatalf("%s: answered %d, trial %v, cloud %+v", name, status, tn.Entitlement.TrialEndsAt, tn.Entitlement.Cloud)
			}
		}
	}
}
