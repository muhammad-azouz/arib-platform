package entitlement

import (
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
)

func TestAddMonths(t *testing.T) {
	d := func(y int, m time.Month, day int) time.Time { return time.Date(y, m, day, 9, 0, 0, 0, time.UTC) }
	cases := []struct {
		from time.Time
		n    int
		want time.Time
	}{
		{d(2027, 1, 10), 1, d(2027, 2, 10)},
		{d(2027, 1, 31), 1, d(2027, 2, 28)},
		{d(2028, 1, 31), 1, d(2028, 2, 29)},
		{d(2028, 2, 29), 12, d(2029, 2, 28)},
		{d(2027, 12, 31), 2, d(2028, 2, 29)},
	}
	for _, tc := range cases {
		if got := AddMonths(tc.from, tc.n); !got.Equal(tc.want) {
			t.Errorf("AddMonths(%s, %d) = %s, want %s", tc.from, tc.n, got, tc.want)
		}
	}
}

func TestTrialAndPaidCloud(t *testing.T) {
	trialEnds := at.AddDate(0, 0, 7)
	cloud := func(until time.Time) *model.CloudSubscription { return &model.CloudSubscription{PaidUntil: until} }
	free := &model.CloudSubscription{Interval: model.CloudTrial, PaidUntil: trialEnds}
	cases := []struct {
		name        string
		e           model.Entitlement
		trial, paid bool
	}{
		{"no cloud", model.Entitlement{TrialEndsAt: &trialEnds}, false, false},
		{"free with the trial", model.Entitlement{TrialEndsAt: &trialEnds, Cloud: free}, true, false},
		{"still free after the base package is paid", model.Entitlement{Cloud: free}, true, false},
		{"bought during the trial", model.Entitlement{TrialEndsAt: &trialEnds, Cloud: cloud(trialEnds.AddDate(0, 1, 0))}, false, true},
		{"paid, on its last second", model.Entitlement{Cloud: cloud(at)}, false, true},
		{"paid, lapsed", model.Entitlement{Cloud: cloud(at.Add(-time.Second))}, false, false},
	}
	for _, tc := range cases {
		if got := OnTrialCloud(tc.e); got != tc.trial {
			t.Errorf("%s: OnTrialCloud = %v", tc.name, got)
		}
		if got := PaidCloudActive(tc.e, at); got != tc.paid {
			t.Errorf("%s: PaidCloudActive = %v", tc.name, got)
		}
	}
}
