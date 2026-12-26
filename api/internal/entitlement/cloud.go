package entitlement

import (
	"time"

	"github.com/aribpos/license-api/internal/model"
)

// OnTrialCloud reports whether the tenant's cloud is the free one from the
// trial, and not one it paid for. It has no grace week and is never charged
// for, also after the base package has ended the trial itself.
func OnTrialCloud(e model.Entitlement) bool {
	return e.Cloud != nil && e.Cloud.Interval == model.CloudTrial
}

// TrialCloudActive reports whether the free cloud of the trial is running.
func TrialCloudActive(e model.Entitlement, now time.Time) bool {
	return OnTrialCloud(e) && !now.After(e.Cloud.PaidUntil)
}

// PaidCloudActive reports whether a paid cloud period is running. The grace
// week does not count: nobody has paid for it.
func PaidCloudActive(e model.Entitlement, now time.Time) bool {
	return e.Cloud != nil && !OnTrialCloud(e) && !now.After(e.Cloud.PaidUntil)
}

// AddMonths moves t by n months and stays inside the target month: 31 January
// plus one month is the end of February, where time.AddDate gives 3 March.
// MongoDB's $dateAdd, which extends cloud periods, does the same.
func AddMonths(t time.Time, n int) time.Time {
	out := t.AddDate(0, n, 0)
	if out.Day() != t.Day() {
		out = out.AddDate(0, 0, -out.Day())
	}
	return out
}
