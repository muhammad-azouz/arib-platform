package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aribpos/license-api/pkg/licensetoken"
)

// The feed decides per release: the manifest and the package download must
// agree, for a lease and for an old token.
func TestUpdatesFeed_GateRules(t *testing.T) {
	xml, err := os.ReadFile("../../pkg/licensetoken/testdata/lease_v2_test_key.xml")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := licensetoken.NewSigner(string(xml))
	if err != nil {
		t.Fatal(err)
	}
	feed := writeReleases(t, t.TempDir(),
		"2.0.0 2026-01-01", "2.1.0 2026-03-01", "2.2.0 2026-05-01", "2.2.1 2026-05-10 critical", "2.3.0 2026-07-01")
	// A release the changelog does not know is never blocked.
	const unknown = "1.9.0"
	manifest := filepath.Join(feed, "lts", "win-x64", "releases.lts.json")
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw[:len(raw)-2], []byte(`,{"Version":"`+unknown+`"}]}`)...)
	if err := os.WriteFile(manifest, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	router := New(nil, nil, nil, nil, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler), feed, true, signer).Router()
	get := func(token, file string) *httptest.ResponseRecorder {
		// Velopack says which version the PC has.
		req := httptest.NewRequest("GET", "/updates/lts/win-x64/"+file+"?id=AribONE&localVersion=1.0.0", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	lapsed := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	cloud := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	grant, badGrant := "2.1.0", "x"
	lease := func(l licensetoken.Lease) string {
		tok, err := signer.SignLease(l)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	legacy := func(until *time.Time) string {
		tok, err := signer.Sign(licensetoken.Payload{MachineID: "m1", Features: "v1:", HardExpiry: lapsed, RevalidateBy: lapsed, UpdatesUntil: until})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	all := []string{"2.0.0", "2.1.0", "2.2.0", "2.2.1", "2.3.0"}
	for _, tc := range []struct {
		name, token string
		want        []string
	}{
		{"lapsed: only the critical one is new", lease(licensetoken.Lease{UpdatesUntil: lapsed}), []string{"2.0.0", "2.2.1"}},
		{"granted: up to the grant", lease(licensetoken.Lease{UpdatesUntil: lapsed, GrantedVersion: &grant}), []string{"2.0.0", "2.1.0", "2.2.1"}},
		{"unreadable grant gives nothing", lease(licensetoken.Lease{UpdatesUntil: lapsed, GrantedVersion: &badGrant}), []string{"2.0.0", "2.2.1"}},
		{"cloud that lapsed keeps what it covered", lease(licensetoken.Lease{UpdatesUntil: lapsed, CloudPaidUntil: &cloud}), []string{"2.0.0", "2.1.0", "2.2.0", "2.2.1"}},
		{"paid cloud: everything", lease(licensetoken.Lease{UpdatesUntil: lapsed, CloudPaidUntil: ptr(time.Now().AddDate(1, 0, 0))}), all},
		{"old token, lapsed", legacy(&lapsed), []string{"2.0.0", "2.2.1"}},
		{"old token without a date: everything", legacy(nil), all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(tc.token, "releases.lts.json")
			var doc struct{ Assets []struct{ Version string } }
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); rec.Code != 200 || err != nil {
				t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
			}
			var got []string
			for _, a := range doc.Assets {
				got = append(got, a.Version)
			}
			if want := append(slices.Clone(tc.want), unknown); !slices.Equal(got, want) {
				t.Errorf("manifest = %v, want %v", got, want)
			}
			for _, v := range all {
				want := 403
				if slices.Contains(tc.want, v) {
					want = 200
				}
				if rec := get(tc.token, "AribONE-"+v+"-lts-full.nupkg"); rec.Code != want {
					t.Errorf("download %s: %d, want %d", v, rec.Code, want)
				}
			}
		})
	}
	for _, token := range []string{"", "garbage"} {
		if rec := get(token, "releases.lts.json"); rec.Code != 401 {
			t.Errorf("token %q: %d, want 401", token, rec.Code)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// Older releases stay in the manifest, and the app takes the newest version it is shown, older or
// not. So the feed shows a PC nothing older than what it has, with two exceptions: the newest
// release itself (a bad one was pulled, or the PC changed channel), and a build the lease does not
// include, which refuses to start until an included one is installed.
func TestUpdatesFeed_NeverOffersADowngrade(t *testing.T) {
	xml, err := os.ReadFile("../../pkg/licensetoken/testdata/lease_v2_test_key.xml")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := licensetoken.NewSigner(string(xml))
	if err != nil {
		t.Fatal(err)
	}
	feed := writeReleases(t, t.TempDir(),
		"2.3.0 2026-07-01", "2.2.1 2026-05-10 critical", "2.2.0 2026-05-01", "2.1.0 2026-03-01", "2.0.0 2026-01-01")
	if err := os.MkdirAll(filepath.Join(feed, "canary", "win-x64"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(feed, "canary", "win-x64", "changelog.canary.json"), []byte(
		`[{"version":"2.4.0-canary.1","publishedAtUtc":"2026-07-10T00:00:00Z"},{"version":"2.4.0-canary.0","publishedAtUtc":"2026-03-10T00:00:00Z"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	router := New(nil, nil, nil, nil, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler), feed, true, signer).Router()

	march, april, never := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC), "2.1.0", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	all := time.Now().AddDate(1, 0, 0)
	lease := func(l licensetoken.Lease) string { tok, _ := signer.SignLease(l); return tok }
	legacy := func(until time.Time) string {
		tok, _ := signer.Sign(licensetoken.Payload{MachineID: "m1", Features: "v1:", HardExpiry: all, RevalidateBy: all, UpdatesUntil: &until})
		return tok
	}
	for _, tc := range []struct {
		name, token, local string
		want               []string
	}{
		{"lapsed lease goes up to the critical release", lease(licensetoken.Lease{UpdatesUntil: march}), "2.0.0", []string{"2.2.1", "2.1.0", "2.0.0"}},
		{"lapsed lease on the newest it includes", lease(licensetoken.Lease{UpdatesUntil: march}), "2.2.1", []string{"2.2.1"}},
		{"refused build: back to the newest included", lease(licensetoken.Lease{UpdatesUntil: march}), "2.3.0", []string{"2.2.1", "2.1.0", "2.0.0"}},
		{"refused build: back to the granted or critical one", lease(licensetoken.Lease{UpdatesUntil: never, GrantedVersion: &april}), "2.2.0", []string{"2.2.1", "2.1.0", "2.0.0"}},
		{"lease with updates", lease(licensetoken.Lease{UpdatesUntil: all}), "2.2.0", []string{"2.3.0", "2.2.1", "2.2.0"}},
		{"lease on a version the feed does not know", lease(licensetoken.Lease{UpdatesUntil: march}), "2.2.5", nil},
		{"old app, lapsed, keeps what it runs", legacy(march), "2.3.0", nil},
		{"old app, lapsed, on an included version", legacy(march), "2.2.1", []string{"2.2.1"}},
		{"old app with updates", legacy(all), "2.2.1", []string{"2.3.0", "2.2.1"}},
		{"newest release was pulled: as before", legacy(all), "2.4.0", []string{"2.3.0"}},
		{"refused build from another channel: back to the newest included", lease(licensetoken.Lease{UpdatesUntil: march}), "2.4.0-canary.1", []string{"2.2.1", "2.1.0", "2.0.0"}},
		{"included build from another channel stays", lease(licensetoken.Lease{UpdatesUntil: march}), "2.4.0-canary.0", nil},
		{"no version sent (not a Velopack install): only the newest, as before", legacy(all), "", []string{"2.3.0"}},
		{"no version sent, lapsed", lease(licensetoken.Lease{UpdatesUntil: march}), "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/updates/lts/win-x64/releases.lts.json?localVersion="+tc.local, nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			var doc struct{ Assets []struct{ Version string } }
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); rec.Code != 200 || err != nil {
				t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
			}
			var got []string
			for _, a := range doc.Assets {
				got = append(got, a.Version)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("manifest = %v, want %v", got, tc.want)
			}
		})
	}
}

// Old licenses follow the same rule: a critical release is free for them too.
func TestV1Validate_CriticalReleaseOnAnOldLicense(t *testing.T) {
	s := newStack(t, false, writeReleases(t, t.TempDir(), "2.0.0 2026-01-01", "2.2.0 2026-05-01", "2.2.1 2026-05-10 critical"))
	until := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := s.store.InsertLicense(s.ctx, oldPaidLicense("acc_1", until)); err != nil {
		t.Fatal(err)
	}
	s.want(200, "", "acc_1", "POST", "/v1/devices/bind", v1Bind("m1", "2.0.0"))
	s.want(200, "", "acc_1", "POST", "/v1/devices/validate", obj{"machine_id": "m1", "app_version": "2.2.1"})
	out := s.want(403, "version_not_entitled", "acc_1", "POST", "/v1/devices/validate", obj{"machine_id": "m1", "app_version": "2.2.0"})
	if out["max_entitled_version"] != "2.2.1" {
		t.Errorf("max = %v, want the critical release", out["max_entitled_version"])
	}
}
