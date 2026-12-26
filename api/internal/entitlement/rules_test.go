package entitlement

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
)

var at = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

func TestTrial(t *testing.T) {
	ends := at
	cases := []struct {
		name string
		ends *time.Time
		now  time.Time
		want TrialState
	}{
		{"no end date means paid", nil, at, TrialNone},
		{"running", &ends, at.Add(-time.Second), TrialActive},
		{"last instant still counts", &ends, at, TrialActive},
		{"over", &ends, at.Add(time.Second), TrialEnded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Trial(model.Entitlement{TrialEndsAt: tc.ends}, tc.now); got != tc.want {
				t.Fatalf("Trial = %s, want %s", got, tc.want)
			}
		})
	}
}

// The case table is a JSON file because the desktop runs the same rules
// (T177) and must pass the same cases.
func TestMayRun(t *testing.T) {
	raw, err := os.ReadFile("testdata/update_gate.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name           string     `json:"name"`
		UpdatesUntil   time.Time  `json:"updates_until"`
		CloudPaidUntil *time.Time `json:"cloud_paid_until"`
		GrantedVersion string     `json:"granted_version"`
		Version        string     `json:"version"`
		ReleasedAt     time.Time  `json:"released_at"`
		Critical       bool       `json:"critical"`
		Allowed        bool       `json:"allowed"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("empty case table")
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			e := model.Entitlement{UpdatesUntil: tc.UpdatesUntil, GrantedVersion: tc.GrantedVersion}
			if tc.CloudPaidUntil != nil {
				e.Cloud = &model.CloudSubscription{PaidUntil: *tc.CloudPaidUntil}
			}
			b := Build{Version: tc.Version, ReleasedAt: tc.ReleasedAt, Critical: tc.Critical}
			if got := MayRun(e, b); got != tc.Allowed {
				t.Fatalf("MayRun = %v, want %v", got, tc.Allowed)
			}
		})
	}
}

func TestHasFreeSlot(t *testing.T) {
	cases := []struct {
		name          string
		slots, active int
		want          bool
	}{
		{"empty branch", 1, 0, true},
		{"one left", 3, 2, true},
		{"full", 3, 3, false},
		{"over the limit", 1, 2, false},
		{"no slots", 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := HasFreeSlot(tc.slots, tc.active); got != tc.want {
				t.Fatalf("HasFreeSlot(%d, %d) = %v, want %v", tc.slots, tc.active, got, tc.want)
			}
		})
	}
}

func TestAribLinkSlots(t *testing.T) {
	if got := AribLinkSlots(model.Branch{}); got != 1 {
		t.Fatalf("branch without a stored count = %d, want the default 1", got)
	}
	if got := AribLinkSlots(model.Branch{AribLinkSlots: 4}); got != 4 {
		t.Fatalf("stored count = %d, want 4", got)
	}
}

func TestCanRelease(t *testing.T) {
	ago := func(d time.Duration) time.Time { return at.Add(-d) }
	const day = 24 * time.Hour
	cases := []struct {
		name     string
		releases []time.Time
		want     bool
	}{
		{"never released", nil, true},
		{"third release", []time.Time{ago(day), ago(2 * day)}, true},
		{"fourth release", []time.Time{ago(day), ago(2 * day), ago(3 * day)}, false},
		{"oldest is one second inside the window", []time.Time{ago(day), ago(2 * day), ago(30*day - time.Second)}, false},
		{"oldest is exactly 30 days old", []time.Time{ago(day), ago(2 * day), ago(30 * day)}, true},
		{"old releases do not count", []time.Time{ago(40 * day), ago(50 * day), ago(60 * day), ago(day)}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanRelease(tc.releases, at); got != tc.want {
				t.Fatalf("CanRelease = %v, want %v", got, tc.want)
			}
		})
	}
}
