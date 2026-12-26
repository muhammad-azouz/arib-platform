package billing

import (
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/model"
)

func cloudTenant(until time.Time, trialEnds *time.Time) *model.Tenant {
	return &model.Tenant{Entitlement: &model.Entitlement{
		TrialEndsAt: trialEnds,
		Cloud:       &model.CloudSubscription{Interval: model.CloudMonthly, PaidUntil: until},
	}}
}

// The boundary dates of TestDeriveBoundaries: paid cloud and a paid bill that
// end on the same date must give the same summary.
func TestSummarize_CloudMatchesBillsOnEveryBoundary(t *testing.T) {
	end := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	bills := []model.Bill{paidBill(end.AddDate(0, -1, 0), end)}
	tests := []struct {
		now  time.Time
		want State
	}{
		{end.Add(-60 * 24 * time.Hour), StateActive},
		{end.Add(-warnBefore), StateActive},
		{end.Add(-warnBefore + time.Second), StateExpiring},
		{end, StateExpiring},
		{end.Add(time.Second), StateGrace},
		{end.Add(graceAfter), StateGrace},
		{end.Add(graceAfter + time.Second), StateExpired},
		{end.Add(60 * 24 * time.Hour), StateExpired},
	}
	for _, tt := range tests {
		fromBills := Summarize(&model.Tenant{}, bills, tt.now)
		fromCloud := Summarize(cloudTenant(end, nil), nil, tt.now)
		if fromBills != fromCloud || fromCloud.State != tt.want {
			t.Errorf("at %s: bills %+v, cloud %+v, want state %s", tt.now, fromBills, fromCloud, tt.want)
		}
		if fromBills != Derive(bills, tt.now) {
			t.Errorf("at %s: a tenant without an entitlement no longer matches Derive", tt.now)
		}
	}
}

func TestSummarize_EntitlementIgnoresBills(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	covering := []model.Bill{paidBill(now.AddDate(0, -1, 0), now.AddDate(1, 0, 0))}

	got := Summarize(&model.Tenant{Entitlement: &model.Entitlement{}}, covering, now)
	if got != (Summary{State: StateNone}) {
		t.Errorf("never had cloud: %+v, want none", got)
	}
	if got := Summarize(cloudTenant(now.AddDate(0, 0, -8), nil), covering, now); got.State != StateExpired {
		t.Errorf("lapsed cloud: %s, want expired", got.State)
	}
}

func TestSummarize_TrialCloudHasNoGraceWeek(t *testing.T) {
	end := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	onTrial, paidBase := cloudTenant(end, &end), cloudTenant(end, nil)
	onTrial.Entitlement.Cloud.Interval = model.CloudTrial
	paidBase.Entitlement.Cloud.Interval = model.CloudTrial
	for _, tt := range []struct {
		now  time.Time
		sync bool
	}{
		{end.Add(-7 * 24 * time.Hour), true},
		{end, true},
		{end.Add(time.Second), false},
	} {
		for name, tn := range map[string]*model.Tenant{"on trial": onTrial, "base package paid": paidBase} {
			got := Summarize(tn, nil, tt.now)
			if SyncAllowed(got) != tt.sync || !got.EndsAt.Equal(end) || !got.GraceUntil.Equal(end) {
				t.Errorf("%s, at %s: %+v, want sync allowed = %v and no grace", name, tt.now, got, tt.sync)
			}
		}
	}

	longer := end.AddDate(0, 0, 7)
	// Cloud bought during the trial is a paid period and keeps its grace week.
	if got := Summarize(cloudTenant(longer, &end), nil, longer.Add(time.Hour)); got.State != StateGrace {
		t.Errorf("bought during the trial: %s, want grace", got.State)
	}
}
