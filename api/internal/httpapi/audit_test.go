package httpapi

import (
	"slices"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
)

// Records point at a tenant, license, device, bill, invoice or account. Whatever
// it is, the log names the client, and one client's log has all of its records
// and nobody else's.
func TestAdminAudit_NamesAndFiltersClients(t *testing.T) {
	s := newStack(t, true, "")
	at := time.Now().UTC().Truncate(time.Millisecond)
	const branch = "0d5f0c33-9d3a-7b21-a000-0000000000b1"
	for _, id := range []string{"a", "b"} {
		for _, err := range []error{
			s.store.InsertAccount(s.ctx, &model.Account{ID: "acc_" + id, Email: id + "@shop.test", FirstName: "Sara", LastName: id}),
			s.store.InsertTenant(s.ctx, &model.Tenant{ID: "tnt_" + id, AccountID: "acc_" + id, Name: "Shop " + id, Status: model.TenantActive}),
			s.store.InsertLicense(s.ctx, &model.License{ID: "lic_" + id, Key: id, AccountID: "acc_" + id}),
			s.store.InsertDevice(s.ctx, &model.Device{ID: "dev_" + id, AccountID: "acc_" + id, LicenseID: "lic_" + id, MachineID: id}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.store.UpsertBranch(s.ctx, &model.Branch{ID: branch, TenantID: "tnt_a", Name: "Main", Seats: 1, Status: model.BranchActive}); err != nil {
		t.Fatal(err)
	}
	for i, r := range []model.AuditLog{
		{ID: "slots", Target: "tnt_a", Meta: map[string]any{"tenant_id": "tnt_a", "branch_id": branch, "old": 1, "new": 2, "reason": "why"}},
		{ID: "trial", Target: "tnt_a", Meta: map[string]any{"tenant_id": "tnt_a", "old_trial_tenant": "tnt_b", "new_trial_ends_at": at}},
		{ID: "invoice", Target: "inv_1", Meta: map[string]any{"tenant_id": "tnt_a"}},
		{ID: "license", Target: "lic_a"},
		{ID: "device", Target: "dev_a"},
		{ID: "account", Target: "acc_a"},
		{ID: "deleted", Target: "tnt_gone", Meta: map[string]any{"account_id": "acc_a", "name": "Closed shop"}},
		{ID: "other", Target: "lic_b"},
		{ID: "price", Target: "extra_pc"},
	} {
		r.Actor, r.Action, r.CreatedAt = "admin@arib.test", "x", at.Add(-time.Duration(i)*time.Second)
		if err := s.store.InsertAudit(s.ctx, &r); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) (ids []string, byID map[string]map[string]any) {
		t.Helper()
		byID = map[string]map[string]any{}
		for _, e := range s.admin(200, "", "GET", path, nil)["audit"].([]any) {
			e := e.(map[string]any)
			ids = append(ids, e["ID"].(string))
			byID[e["ID"].(string)] = e
		}
		return ids, byID
	}

	all, entries := read("/v1/admin/audit")
	if want := []string{"slots", "trial", "invoice", "license", "device", "account", "deleted", "other", "price"}; !slices.Equal(all, want) {
		t.Errorf("all = %v, want %v", all, want)
	}
	for id, want := range map[string][3]string{
		"slots":   {"acc_a", "Shop a", "a@shop.test"},
		"invoice": {"acc_a", "Shop a", "a@shop.test"},
		"license": {"acc_a", "Sara a", "a@shop.test"},
		"device":  {"acc_a", "Sara a", "a@shop.test"},
		"account": {"acc_a", "Sara a", "a@shop.test"},
		"deleted": {"acc_a", "Closed shop", "a@shop.test"},
		"other":   {"acc_b", "Sara b", "b@shop.test"},
		"price":   {"", "", ""},
	} {
		e := entries[id]
		if got := [3]string{e["ClientID"].(string), e["ClientName"].(string), e["ClientEmail"].(string)}; got != want {
			t.Errorf("%s = %v, want %v", id, got, want)
		}
	}
	if n := entries["slots"]["Names"].(map[string]any); n[branch] != "Main" {
		t.Errorf("names = %v", n)
	}
	if n := entries["trial"]["Names"].(map[string]any); n["tnt_b"] != "Shop b" {
		t.Errorf("names = %v", n)
	}
	if got := entries["trial"]["Meta"].(map[string]any)["new_trial_ends_at"]; got == nil || mustTime(t, got) != at {
		t.Errorf("a date in meta = %v, want %v", got, at)
	}

	one, _ := read("/v1/admin/audit?account=acc_a")
	if want := all[:7]; !slices.Equal(one, want) {
		t.Errorf("client a = %v, want %v", one, want)
	}
	s.admin(404, "", "GET", "/v1/admin/audit?account=nobody", nil)
	s.want(403, "", "acc_1", "GET", "/v1/admin/audit?account=acc_a", nil)
}

func mustTime(t *testing.T, v any) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, v.(string))
	if err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}
