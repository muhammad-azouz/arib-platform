package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/admin"
	"github.com/aribpos/license-api/internal/auth"
	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/device"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/license"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/aribpos/license-api/internal/tenant"
	"github.com/aribpos/license-api/internal/updates"
	"github.com/aribpos/license-api/pkg/licensetoken"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// stack is the API as main.go wires it, on a throwaway database.
type stack struct {
	t      *testing.T
	ctx    context.Context
	store  *mongostore.Store
	signer *licensetoken.Signer
	tokens *auth.TokenManager
	router http.Handler
}

var stacks atomic.Int64 // tests that run at the same time need names of their own

func newStack(t *testing.T, entitlements bool, updatesDir string) *stack {
	t.Helper()
	uri := os.Getenv("TEST_MONGO_URI")
	if uri == "" {
		t.Skip("TEST_MONGO_URI not set; skipping Mongo integration tests")
	}
	ctx := context.Background()
	store, err := mongostore.Connect(ctx, uri, fmt.Sprintf("arib_http_test_%d_%d", time.Now().UnixNano(), stacks.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.DropDatabase(ctx); _ = store.Close(ctx) })
	if err := store.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	xml, err := os.ReadFile("../../pkg/licensetoken/testdata/lease_v2_test_key.xml")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := licensetoken.NewSigner(string(xml))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	resolver := updates.NewResolver(updatesDir)
	licenses := license.New(store, signer, license.Clocks{
		RevalidateAfter: 14 * 24 * time.Hour, HardExpireAfter: 28 * 24 * time.Hour,
		TrialDuration: 7 * 24 * time.Hour, UpdatesWindow: 150 * 24 * time.Hour,
	})
	syncKey, err := licensetoken.ParsePrivateKeyXML(string(xml))
	if err != nil {
		t.Fatal(err)
	}
	tenants := tenant.New(store, syncKey, time.Hour, nil, nil, log)
	var registrar entitlement.Registrar
	if entitlements {
		tenants.UseTrials(7 * 24 * time.Hour)
		registrar = tenants
	}
	devices := entitlement.NewDevices(store, signer, registrar)
	old := device.New(store, licenses, device.CooldownPolicy{MinInterval: 72 * time.Hour, MaxPerMonth: 3}, resolver)
	tokens := auth.NewTokenManager([]byte("test-secret"), time.Hour, time.Hour)
	srv := New(auth.NewService(auth.Deps{Store: store, Tokens: tokens}), old, admin.New(store, licenses), tenants,
		billing.New(store, tenants), nil, nil, store, nil, log, updatesDir, true, signer)
	srv.UseDevices(devices)
	srv.UseRetention(billing.NewRetention(store, noMail{t}, func(ctx context.Context, actor, tenantID string) error {
		_, err := tenants.DropCentralDB(ctx, actor, tenantID)
		return err
	}, log))
	srv.UseEntitlementAdmin(entitlement.NewAdmin(store, 7*24*time.Hour, func(v string) bool { _, ok := resolver.Release(v); return ok }))
	old.UseEntitlements(devices)
	return &stack{t: t, ctx: ctx, store: store, signer: signer, tokens: tokens, router: srv.Router()}
}

// call sends a request as an account ("" = no session) and decodes the answer.
func (s *stack) call(account, method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	tok := ""
	if account != "" {
		if _, err := s.store.AccountByID(s.ctx, account); err != nil {
			if err := s.store.InsertAccount(s.ctx, &model.Account{ID: account, Email: account + "@shop.test"}); err != nil {
				s.t.Fatal(err)
			}
		}
		var err error
		if tok, err = s.tokens.Issue(account, account+"@shop.test", false); err != nil {
			s.t.Fatal(err)
		}
	}
	return s.send(tok, method, path, body)
}

// send sends a request with a session token and decodes the answer.
func (s *stack) send(tok, method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		r = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest(method, path, r)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			s.t.Fatalf("%s %s: %v in %s", method, path, err, rec.Body)
		}
	}
	return rec.Code, out
}

// want calls and requires a status and code ("" = no code in the body).
func (s *stack) want(status int, code, account, method, path string, body any) map[string]any {
	s.t.Helper()
	got, out := s.call(account, method, path, body)
	if c, _ := out["code"].(string); got != status || c != code {
		s.t.Fatalf("%s %s %v: %d %v, want %d %q", method, path, body, got, out, status, code)
	}
	return out
}

func (s *stack) lease(body map[string]any) licensetoken.Lease {
	s.t.Helper()
	l, err := s.signer.VerifyLease(body["lease"].(string))
	if err != nil {
		s.t.Fatal(err)
	}
	return l
}

func (s *stack) set(tenantID string, set bson.D) {
	s.t.Helper()
	if _, err := s.store.Tenants.UpdateByID(s.ctx, tenantID, bson.D{{Key: "$set", Value: set}}); err != nil {
		s.t.Fatal(err)
	}
}

// noPrice empties the price of items in the price list.
func (s *stack) noPrice(codes ...string) {
	s.t.Helper()
	res, err := s.store.CatalogItems.UpdateMany(s.ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: codes}}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "amount", Value: nil}}}})
	if err != nil || int(res.MatchedCount) != len(codes) {
		s.t.Fatalf("empty the price of %v: %+v, %v", codes, res, err)
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

type obj = map[string]any

func activateBody(machine string) obj {
	return obj{"machine_id": machine, "machine_name": "POS-" + machine, "os": "windows"}
}

func TestV2Activate(t *testing.T) {
	s := newStack(t, true, "")
	s.want(401, "", "", "POST", "/v2/activate", activateBody("m1"))
	s.want(400, "invalid_request", "acc_1", "POST", "/v2/activate", obj{"machine_id": " "})

	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	if want := []string{"binding_id", "branch_id", "lease", "tenant_id"}; !slices.Equal(keys(out), want) {
		t.Errorf("keys = %v, want %v", keys(out), want)
	}
	l := s.lease(out)
	if l.TenantID != out["tenant_id"] || l.BindingID != out["binding_id"] || l.BranchID != "" || out["branch_id"] != "" ||
		l.Fingerprint != "m1" || l.Kind != "pc" || l.AribLinkSlots != 1 || l.TrialEndsAt == nil || l.CloudPaidUntil != nil || l.GrantedVersion != nil {
		t.Errorf("lease = %+v", l)
	}
	if slices.Contains(l.Modules, model.ModuleAribLink) || !slices.Contains(l.Modules, "bills") {
		t.Errorf("modules = %v", l.Modules)
	}

	again := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	if again["binding_id"] != out["binding_id"] {
		t.Error("the same PC got a second slot")
	}
	s.want(409, "slot_limit", "acc_1", "POST", "/v2/activate", activateBody("m2"))
	s.want(403, "trial_used", "acc_2", "POST", "/v2/activate", activateBody("m1"))
	s.want(403, "forbidden", "acc_2", "POST", "/v2/activate", obj{"machine_id": "m3", "tenant_id": l.TenantID})
	s.want(404, "unknown_branch", "acc_2", "POST", "/v2/activate", obj{"machine_id": "m3", "branch_id": "nope"})

	// An invited account without a membership any more cannot start a trial.
	if err := s.store.InsertAccount(s.ctx, &model.Account{ID: "acc_removed", Email: "r@shop.test"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.MarkHasBeenMember(s.ctx, "acc_removed"); err != nil {
		t.Fatal(err)
	}
	s.want(403, "members_cannot_create_tenant", "acc_removed", "POST", "/v2/activate", activateBody("m4"))
}

// A new merchant's first activation sent several times at once, by the new and
// the old route: one tenant, one trial, one slot, and every call succeeds.
func TestV2Activate_FirstActivationRacing(t *testing.T) {
	s := newStack(t, true, "")
	for round := range 10 {
		account, machine := fmt.Sprintf("acc_%d", round), fmt.Sprintf("m%d", round)
		s.want(200, "", account, "GET", "/v1/me", nil) // creates the account
		ids := make([]any, 8)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				path, key := "/v2/activate", "binding_id"
				if i%2 == 1 {
					path, key = "/v1/devices/bind", "device_id"
				}
				if code, out := s.call(account, "POST", path, activateBody(machine)); code != 200 {
					t.Errorf("round %d, %s: %d %v", round, path, code, out)
				} else {
					ids[i] = out[key]
				}
			})
		}
		wg.Wait()
		owned, _ := s.store.TenantsByAccount(s.ctx, account)
		if len(slices.Compact(ids)) != 1 || len(owned) != 1 {
			t.Fatalf("round %d: bindings %v, %d tenants", round, ids, len(owned))
		}
	}
}

func TestV2Activate_OldSystemAnswersNotMigrated(t *testing.T) {
	s := newStack(t, false, "")
	s.want(409, "not_migrated", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	if n, _ := s.store.Tenants.CountDocuments(s.ctx, bson.D{}); n != 0 {
		t.Errorf("%d tenants created with the flag off", n)
	}
}

func TestV2Activate_ChooseABranchAndPermission(t *testing.T) {
	s := newStack(t, true, "")
	at := time.Now().UTC()
	if err := s.store.InsertTenant(s.ctx, &model.Tenant{
		ID: "tnt_1", AccountID: "acc_1", Name: "متجر", Status: model.TenantActive, CreatedAt: at,
		Entitlement: &model.Entitlement{Modules: []string{"pos"}, UpdatesUntil: at.AddDate(1, 0, 0)},
	}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.TenantMember{
		{ID: "mem_1", TenantID: "tnt_1", AccountID: "acc_1", Role: model.RoleOwner},
		{ID: "mem_2", TenantID: "tnt_1", AccountID: "acc_cashier", Role: model.RoleMember, RoleID: "none"},
	} {
		if err := s.store.InsertMember(s.ctx, &m); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"b1", "b2"} {
		if err := s.store.UpsertBranch(s.ctx, &model.Branch{ID: id, TenantID: "tnt_1", Name: "فرع " + id, Seats: 1, Status: model.BranchActive, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	out := s.want(409, "branch_required", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	list, _ := out["branches"].([]any)
	if len(list) != 2 || fmt.Sprint(list[0]) != "map[branch_id:b1 branch_name:فرع b1 tenant_id:tnt_1 tenant_name:متجر]" {
		t.Errorf("branches = %v", list)
	}
	body := activateBody("m1")
	body["branch_id"] = "b2"
	if out := s.want(200, "", "acc_1", "POST", "/v2/activate", body); out["branch_id"] != "b2" {
		t.Errorf("branch = %v", out["branch_id"])
	}
	out = s.want(403, "forbidden_permission", "acc_cashier", "POST", "/v2/activate", activateBody("m2"))
	if out["required"] != "devices.activate" {
		t.Errorf("required = %v", out["required"])
	}
}

func (s *stack) refresh(lease, machine string) obj { return obj{"lease": lease, "machine_id": machine} }

func TestV2Lease_RefusalsAreDistinct(t *testing.T) {
	s := newStack(t, true, "")
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	lease, tenantID := out["lease"].(string), out["tenant_id"].(string)

	for _, path := range []string{"/v2/lease", "/v2/release"} {
		s.want(400, "invalid_request", "", "POST", path, obj{"lease": lease})
		s.want(401, "invalid_lease", "", "POST", path, s.refresh("garbage", "m1"))
		s.want(401, "invalid_lease", "", "POST", path, s.refresh(lease[:len(lease)-8]+"AAAAAAAA", "m1"))
		legacy, err := s.signer.Sign(licensetoken.Payload{MachineID: "m1", HardExpiry: time.Now().Add(time.Hour), RevalidateBy: time.Now(), Features: "Full"})
		if err != nil {
			t.Fatal(err)
		}
		s.want(401, "invalid_lease", "", "POST", path, s.refresh(legacy, "m1"))
		s.want(403, "machine_mismatch", "", "POST", path, s.refresh(lease, "m2"))
	}
	// Everything above left the PC as it was, and no session is needed.
	fresh := s.want(200, "", "", "POST", "/v2/lease", s.refresh(lease, "m1"))
	if !slices.Equal(keys(fresh), keys(out)) || fresh["binding_id"] != out["binding_id"] {
		t.Errorf("refresh = %v", fresh)
	}

	s.set(tenantID, bson.D{{Key: "status", Value: model.TenantSuspended}})
	s.want(403, "suspended", "", "POST", "/v2/lease", s.refresh(lease, "m1"))
	s.set(tenantID, bson.D{{Key: "status", Value: model.TenantActive}})

	if err := s.store.ReleaseBranchDevice(s.ctx, out["binding_id"].(string), time.Now()); err != nil {
		t.Fatal(err)
	}
	s.want(403, "released", "", "POST", "/v2/lease", s.refresh(lease, "m1"))

	if _, err := s.store.DeleteBranchDevicesByTenant(s.ctx, tenantID); err != nil {
		t.Fatal(err)
	}
	s.want(403, "unknown_binding", "", "POST", "/v2/lease", s.refresh(lease, "m1"))
	s.want(403, "unknown_binding", "", "POST", "/v2/release", s.refresh(lease, "m1"))

	// The desktop closes the session on the three codes above, so a database
	// that is down must not look like any of them.
	if err := s.store.Close(s.ctx); err != nil {
		t.Fatal(err)
	}
	s.want(500, "", "", "POST", "/v2/lease", s.refresh(lease, "m1"))
	s.want(500, "", "", "POST", "/v2/release", s.refresh(lease, "m1"))
}

// Whatever changes on the server is in the next lease.
func TestV2Lease_CarriesChanges(t *testing.T) {
	s := newStack(t, true, "")
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	lease, tenantID := out["lease"].(string), out["tenant_id"].(string)
	refresh := func() licensetoken.Lease {
		t.Helper()
		body := s.want(200, "", "", "POST", "/v2/lease", s.refresh(lease, "m1"))
		lease = body["lease"].(string)
		return s.lease(body)
	}

	// A paid invoice: trial over, a year of updates, cloud for a month.
	paid := time.Now().UTC().Truncate(time.Millisecond)
	inv := &model.Invoice{ID: "inv_1", TenantID: tenantID, Status: model.InvoicePaid, PaidAt: &paid, Lines: []model.InvoiceLine{
		{Code: model.ItemBasePackage, Qty: 1}, {Code: model.ItemCloudBranchMonth, Qty: 1},
	}}
	if err := s.store.InsertInvoice(s.ctx, inv); err != nil {
		t.Fatal(err)
	}
	if err := entitlement.New(s.store).ApplyInvoice(s.ctx, *inv); err != nil {
		t.Fatal(err)
	}
	l := refresh()
	if l.TrialEndsAt != nil || !l.UpdatesUntil.Equal(paid.AddDate(0, 12, 0)) || l.CloudPaidUntil == nil {
		t.Errorf("after paying: %+v", l)
	}

	// Admin: a version grant, a module off, more AribLink terminals.
	s.set(tenantID, bson.D{
		{Key: "entitlement.granted_version", Value: "2.4.1"},
		{Key: "entitlement.modules", Value: []string{"pos"}},
		{Key: "entitlement.pending_branch.ariblink_slots", Value: 3},
	})
	l = refresh()
	if l.GrantedVersion == nil || *l.GrantedVersion != "2.4.1" || !slices.Equal(l.Modules, []string{"pos"}) || l.AribLinkSlots != 3 {
		t.Errorf("after admin changes: %+v", l)
	}

	d, err := s.store.BranchDeviceByID(s.ctx, l.BindingID)
	if err != nil || !d.LastSeenAt.After(d.BoundAt) {
		t.Errorf("last seen %v, bound %v, %v", d.LastSeenAt, d.BoundAt, err)
	}
}

func TestV2Lease_FollowsAMoveAndWorksInAClosedBranch(t *testing.T) {
	s := newStack(t, true, "")
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	tenantID := out["tenant_id"].(string)
	for _, id := range []string{"b1", "b2"} {
		if err := s.store.UpsertBranch(s.ctx, &model.Branch{ID: id, TenantID: tenantID, Seats: 1, Status: model.BranchActive}); err != nil {
			t.Fatal(err)
		}
	}
	body := activateBody("m1")
	body["branch_id"] = "b1"
	first := s.want(200, "", "acc_1", "POST", "/v2/activate", body)
	body["branch_id"] = "b2"
	second := s.want(200, "", "acc_1", "POST", "/v2/activate", body)

	// The PC lost the answer and still holds the old lease.
	got := s.want(200, "", "", "POST", "/v2/lease", s.refresh(first["lease"].(string), "m1"))
	if got["binding_id"] != second["binding_id"] || got["branch_id"] != "b2" {
		t.Errorf("after a move: %v", got)
	}
	if err := s.store.SetBranchStatus(s.ctx, "b2", model.BranchDeactivated, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.want(200, "", "", "POST", "/v2/lease", s.refresh(second["lease"].(string), "m1"))

	// Releasing with the old lease frees the slot the PC holds now.
	s.want(200, "", "", "POST", "/v2/release", s.refresh(first["lease"].(string), "m1"))
	s.want(403, "released", "", "POST", "/v2/lease", s.refresh(second["lease"].(string), "m1"))
}

func TestV2Release(t *testing.T) {
	s := newStack(t, true, "")
	var lease string
	for i := range 3 {
		lease = s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))["lease"].(string)
		out := s.want(200, "", "", "POST", "/v2/release", s.refresh(lease, "m1"))
		if len(out) != 1 || out["status"] != "released" {
			t.Fatalf("release %d = %v", i+1, out)
		}
	}
	s.want(200, "", "", "POST", "/v2/release", s.refresh(lease, "m1")) // repeated
	s.want(403, "released", "", "POST", "/v2/lease", s.refresh(lease, "m1"))

	old := lease
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	s.want(200, "", "", "POST", "/v2/release", s.refresh(old, "m1")) // an old lease does not release the new slot
	lease = out["lease"].(string)
	s.want(200, "", "", "POST", "/v2/lease", s.refresh(lease, "m1"))

	limit := s.want(429, "release_limit", "", "POST", "/v2/release", s.refresh(lease, "m1"))
	at, err := time.Parse(time.RFC3339, limit["retry_at"].(string))
	if left := time.Until(at); err != nil || left < 29*24*time.Hour || left > 30*24*time.Hour {
		t.Errorf("retry_at = %v (%v)", limit["retry_at"], err)
	}
	s.want(200, "", "", "POST", "/v2/lease", s.refresh(lease, "m1")) // still working

	// A suspended merchant may still give a PC back; an old release ages out.
	if _, err := s.store.BranchDevices.UpdateMany(s.ctx, bson.D{{Key: "released_by", Value: "app"}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "released_at", Value: time.Now().UTC().AddDate(0, 0, -31)}}}}); err != nil {
		t.Fatal(err)
	}
	s.set(out["tenant_id"].(string), bson.D{{Key: "status", Value: model.TenantSuspended}})
	s.want(200, "", "", "POST", "/v2/release", s.refresh(lease, "m1"))
}

const (
	companyA = "0d5f0c33-9d3a-7b21-a000-0000000000c1"
	companyB = "0d5f0c33-9d3a-7b21-a000-0000000000c2"
	branchA  = "0d5f0c33-9d3a-7b21-a000-0000000000b1"
	branchB  = "0d5f0c33-9d3a-7b21-a000-0000000000b2"
)

func registerBody(lease, machine, company, branch string) obj {
	return obj{"lease": lease, "machine_id": machine,
		"company": obj{"id": company, "name": "شركة النور", "phone": "02", "address": "القاهرة", "tax_number": "123"},
		"branch":  obj{"id": branch, "name": "الرئيسي", "phone1": "010", "phone2": "011", "phone3": "", "address": "ش 1"},
	}
}

func TestV2Lease_ClaimsThePendingBranch(t *testing.T) {
	s := newStack(t, true, "")
	first := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	tenantID := first["tenant_id"].(string)
	s.set(tenantID, bson.D{{Key: "entitlement.pending_branch.pc_slots", Value: 2}, {Key: "entitlement.pending_branch.ariblink_slots", Value: 4}})
	second := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m2"))

	// GUIDs may arrive in upper case; .NET compares them without case.
	body := registerBody(first["lease"].(string), "m1", strings.ToUpper(companyA), strings.ToUpper(branchA))
	out := s.want(200, "", "", "POST", "/v2/lease", body)
	if out["branch_id"] != branchA || out["binding_id"] != first["binding_id"] || s.lease(out).BranchID != branchA || s.lease(out).AribLinkSlots != 4 {
		t.Fatalf("after registering: %v", out)
	}

	snapshot := func() string {
		c, err := s.store.CompanyByTenant(s.ctx, tenantID)
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.store.BranchesByTenant(s.ctx, tenantID)
		if err != nil {
			t.Fatal(err)
		}
		tn, _ := s.store.TenantByID(s.ctx, tenantID)
		raw, _ := json.Marshal([]any{c, b, tn})
		return string(raw)
	}
	before := snapshot()
	c, _ := s.store.CompanyByTenant(s.ctx, tenantID)
	if c.ID != companyA || c.Name != "شركة النور" || c.Phone != "02" || c.Address != "القاهرة" || c.TaxNumber != "123" {
		t.Errorf("company = %+v", c)
	}
	b, _ := s.store.BranchByID(s.ctx, branchA)
	if b.CompanyID != companyA || b.Name != "الرئيسي" || b.Seats != 2 || b.AribLinkSlots != 4 || b.Phone1 != "010" || b.Phone2 != "011" || b.Address != "ش 1" {
		t.Errorf("branch = %+v", b)
	}
	if tn, _ := s.store.TenantByID(s.ctx, tenantID); tn.Name != "شركة النور" || tn.Entitlement.PendingBranch != nil {
		t.Errorf("tenant = %q, pending %+v", tn.Name, tn.Entitlement.PendingBranch)
	}

	// Repeating it changes nothing, whatever the details say now.
	body["company"].(obj)["name"] = "اسم آخر"
	body["branch"].(obj)["name"] = "اسم آخر"
	s.want(200, "", "", "POST", "/v2/lease", body)
	// Nor can a second branch come in this way: the PC is told its real branch.
	out = s.want(200, "", "", "POST", "/v2/lease", registerBody(first["lease"].(string), "m1", companyA, branchB))
	if out["branch_id"] != branchA {
		t.Errorf("branch = %v", out["branch_id"])
	}
	if after := snapshot(); after != before {
		t.Errorf("changed:\n%s\n%s", before, after)
	}

	// The other PC was waiting and is on the branch now.
	out = s.want(200, "", "", "POST", "/v2/lease", s.refresh(second["lease"].(string), "m2"))
	if out["branch_id"] != branchA || out["binding_id"] != second["binding_id"] {
		t.Errorf("second PC = %v", out)
	}
	// Its own local company is another one: refused, with a lease to go on with.
	out = s.want(409, "company_conflict", "", "POST", "/v2/lease", registerBody(second["lease"].(string), "m2", companyB, branchB))
	if l := s.lease(out); l.BranchID != branchA || l.BindingID != second["binding_id"] || out["branch_id"] != branchA {
		t.Errorf("lease with the conflict = %+v", l)
	}
	if after := snapshot(); after != before {
		t.Error("a conflict changed something")
	}
}

func TestV2Lease_RegistrationRefusals(t *testing.T) {
	s := newStack(t, true, "")
	out := s.want(200, "", "acc_1", "POST", "/v2/activate", activateBody("m1"))
	lease := out["lease"].(string)
	missing := registerBody(lease, "m1", companyA, branchA)
	delete(missing, "company")
	unnamed := registerBody(lease, "m1", companyA, branchA)
	unnamed["branch"].(obj)["name"] = " "
	for name, body := range map[string]obj{
		"no company": missing, "no name": unnamed,
		"bad company id": registerBody(lease, "m1", "x", branchA),
		"bad branch id":  registerBody(lease, "m1", companyA, ""),
	} {
		t.Run(name, func(t *testing.T) {
			got := s.want(400, "invalid_registration", "", "POST", "/v2/lease", body)
			if s.lease(got).BindingID != out["binding_id"] {
				t.Error("the PC must still get its lease")
			}
		})
	}
	// Ids that another tenant registered.
	if err := s.store.UpsertCompany(s.ctx, &model.Company{ID: companyB, TenantID: "tnt_other", Name: "غيره"}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.UpsertBranch(s.ctx, &model.Branch{ID: branchB, TenantID: "tnt_other"}); err != nil {
		t.Fatal(err)
	}
	s.want(409, "company_conflict", "", "POST", "/v2/lease", registerBody(lease, "m1", companyB, branchA))
	s.want(409, "company_conflict", "", "POST", "/v2/lease", registerBody(lease, "m1", companyA, branchB))
	if _, err := s.store.CompanyByTenant(s.ctx, out["tenant_id"].(string)); err == nil {
		t.Error("a refused registration left a company behind")
	}
	if c, _ := s.store.CompanyByID(s.ctx, companyB); c.TenantID != "tnt_other" || c.Name != "غيره" {
		t.Errorf("another tenant's company changed: %+v", c)
	}
	s.want(200, "", "", "POST", "/v2/lease", registerBody(lease, "m1", companyA, branchA))
}

// Two PCs of one new merchant, each with its own local company, register at the
// same time: one company, one branch, both PCs on it.
func TestV2Lease_RacingRegistrations(t *testing.T) {
	s := newStack(t, true, "")
	for round := range 8 {
		account := fmt.Sprintf("acc_%d", round)
		m := []string{fmt.Sprintf("m%d-a", round), fmt.Sprintf("m%d-b", round)}
		first := s.want(200, "", account, "POST", "/v2/activate", activateBody(m[0]))
		tenantID := first["tenant_id"].(string)
		s.set(tenantID, bson.D{{Key: "entitlement.pending_branch.pc_slots", Value: 2}})
		second := s.want(200, "", account, "POST", "/v2/activate", activateBody(m[1]))

		leases := []string{first["lease"].(string), second["lease"].(string)}
		codes := make([]int, 2)
		var wg sync.WaitGroup
		for i := range codes {
			id := func(kind string) string {
				return fmt.Sprintf("0d5f0c33-9d3a-7b21-%s-%06d%06d", kind, round, i)
			}
			wg.Go(func() {
				codes[i], _ = s.call("", "POST", "/v2/lease", registerBody(leases[i], m[i], id("a00c"), id("a00b")))
			})
		}
		wg.Wait()
		slices.Sort(codes)
		branches, _ := s.store.BranchesByTenant(s.ctx, tenantID)
		if !slices.Equal(codes, []int{200, 409}) || len(branches) != 1 {
			t.Fatalf("round %d: codes %v, %d branches; want one winner and one branch", round, codes, len(branches))
		}
		for i := range leases {
			out := s.want(200, "", "", "POST", "/v2/lease", s.refresh(leases[i], m[i]))
			if out["branch_id"] != branches[0].ID {
				t.Fatalf("round %d: PC %d on %v", round, i, out["branch_id"])
			}
		}
	}
}

// callList is call for the routes that answer with a list.
func (s *stack) callList(account, path string) []any {
	s.t.Helper()
	tok, err := s.tokens.Issue(account, account+"@shop.test", false)
	if err != nil {
		s.t.Fatal(err)
	}
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	var out []any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		s.t.Fatalf("GET %s: %v in %s", path, err, rec.Body)
	}
	return out
}
