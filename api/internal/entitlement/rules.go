// Package entitlement holds the rules for what a tenant has paid for
// (tasks/spec-license-redesign.md): trial, updates, slots and releases. The
// rules are pure; a tenant without a model.Entitlement never reaches them.
package entitlement

import (
	"time"

	"github.com/aribpos/license-api/internal/model"
	"golang.org/x/mod/semver"
)

const (
	// defaultAribLinkSlots is what every branch gets, old or new.
	defaultAribLinkSlots = 1

	// A PC may release the same slot releaseLimit times per releaseWindow.
	releaseLimit  = 3
	releaseWindow = 30 * 24 * time.Hour
)

// TrialState is where a tenant is in its free trial.
type TrialState string

const (
	TrialNone   TrialState = "none"   // paid
	TrialActive TrialState = "active" // full use
	TrialEnded  TrialState = "ended"  // read-only until a base package is paid
)

// Trial returns the trial state as of now.
func Trial(e model.Entitlement, now time.Time) TrialState {
	switch {
	case e.TrialEndsAt == nil:
		return TrialNone
	case now.After(*e.TrialEndsAt):
		return TrialEnded
	default:
		return TrialActive
	}
}

// NewTrial is what a merchant who has not paid yet gets: every module, updates
// for as long as the trial lasts, one PC, and no cloud until they turn it on.
func NewTrial(ends time.Time) *model.Entitlement {
	var modules []string
	for _, m := range model.AllModules {
		if m != model.ModuleAribLink { // sold as slots
			modules = append(modules, m)
		}
	}
	return &model.Entitlement{
		Modules: modules, UpdatesUntil: ends, TrialEndsAt: &ends,
		PendingBranch: &model.PendingBranch{PCSlots: 1, AribLinkSlots: defaultAribLinkSlots},
	}
}

// Build is one released version of the desktop app.
type Build struct {
	Version    string
	ReleasedAt time.Time // zero for dev builds, which carry no release date
	Critical   bool      // free for every tenant
}

// MayRun is the update gate: a build runs if any one rule allows it. The
// desktop applies the same rules offline (T177); both sides are tested with
// testdata/update_gate.json.
func MayRun(e model.Entitlement, b Build) bool {
	switch {
	case b.ReleasedAt.IsZero(), b.Critical:
		return true
	case !b.ReleasedAt.After(e.UpdatesUntil):
		return true
	case e.Cloud != nil && !b.ReleasedAt.After(e.Cloud.PaidUntil):
		return true
	default:
		return coveredByGrant(b.Version, e.GrantedVersion)
	}
}

// UpdatesIncludedUntil is the date to show for updates: cloud includes them, so
// it is the later of the two.
func UpdatesIncludedUntil(e model.Entitlement) time.Time {
	if e.Cloud != nil && e.Cloud.PaidUntil.After(e.UpdatesUntil) {
		return e.Cloud.PaidUntil
	}
	return e.UpdatesUntil
}

// coveredByGrant reports whether version is granted or older. A version that
// cannot be parsed is never covered: semver.Compare sorts it before every
// valid one, which would let it through.
func coveredByGrant(version, granted string) bool {
	version, granted = "v"+version, "v"+granted
	return semver.IsValid(version) && semver.IsValid(granted) && semver.Compare(version, granted) <= 0
}

// HasFreeSlot reports whether one more device fits.
func HasFreeSlot(slots, active int) bool { return active < slots }

// AribLinkSlots returns the branch's AribLink slot count. Branches saved
// before the count existed have the default.
func AribLinkSlots(b model.Branch) int {
	if b.AribLinkSlots == 0 {
		return defaultAribLinkSlots
	}
	return b.AribLinkSlots
}

// CanRelease reports whether a PC may release its slot itself, given when that
// slot was released before. Admin releases are not limited and skip this check.
func CanRelease(releases []time.Time, now time.Time) bool {
	recent := 0
	for _, at := range releases {
		if now.Sub(at) < releaseWindow {
			recent++
		}
	}
	return recent < releaseLimit
}
