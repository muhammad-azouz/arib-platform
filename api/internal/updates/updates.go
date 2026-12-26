// Package updates resolves app versions against the Velopack feed's
// changelogs — the version → publish-date source of truth for update
// entitlement (desktop/tasks/spec-app-updates.md).
package updates

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
)

// Resolver looks up release publish dates from the on-disk update feed
// (updatesDir/{channel}/{rid}/changelog.{channel}.json), searching the union
// of every channel. A nil Resolver, a missing feed or a malformed changelog
// all report "unknown" — callers must fail open (only a known, post-window
// version may ever be refused).
type Resolver struct {
	dir string
}

// NewResolver builds a Resolver over the feed root. Empty dir yields nil,
// which disables every lookup.
func NewResolver(dir string) *Resolver {
	if dir == "" {
		return nil
	}
	return &Resolver{dir: dir}
}

// Release is one version in a changelog.
type Release struct {
	Version     string    `json:"version"`
	PublishedAt time.Time `json:"publishedAtUtc"`
	Critical    bool      `json:"critical"` // free for everyone; absent = false
}

// CoveredBy reports whether a tenant may install and run the release. The feed
// and the version check on validate both decide with it.
func (r Release) CoveredBy(e model.Entitlement) bool {
	return entitlement.MayRun(e, entitlement.Build{Version: r.Version, ReleasedAt: r.PublishedAt, Critical: r.Critical})
}

// PublishDate returns the publish date of version, if any changelog knows it.
func (r *Resolver) PublishDate(version string) (time.Time, bool) {
	e, ok := r.Release(version)
	return e.PublishedAt, ok
}

// Release returns a version's changelog entry, if any changelog knows it.
func (r *Resolver) Release(version string) (Release, bool) {
	for _, e := range r.Releases() {
		if e.Version == version {
			return e, true
		}
	}
	return Release{}, false
}

// MaxEntitledVersion returns the latest-published version whose publish date
// is not after until — the "reinstall this or older" hint in the
// version_not_entitled refusal.
func (r *Resolver) MaxEntitledVersion(until time.Time) (string, bool) {
	best, found := r.Newest(func(e Release) bool { return !e.PublishedAt.After(until) })
	return best.Version, found
}

// Newest returns the latest-published release that ok accepts.
func (r *Resolver) Newest(ok func(Release) bool) (Release, bool) {
	var best Release
	found := false
	for _, e := range r.Releases() {
		if ok(e) && (!found || e.PublishedAt.After(best.PublishedAt)) {
			best, found = e, true
		}
	}
	return best, found
}

// Releases reads every channel changelog fresh on each call — the files are a
// few KB and bind/validate traffic is low, so no cache invalidation to get
// wrong when the release script rewrites them.
func (r *Resolver) Releases() []Release {
	if r == nil {
		return nil
	}
	matches, _ := filepath.Glob(filepath.Join(r.dir, "*", "*", "changelog.*.json"))
	var out []Release
	for _, m := range matches {
		out = append(out, ReadChangelog(m)...)
	}
	return out
}

// ReadChangelog reads one changelog file. A missing or malformed file has no
// releases, so every version in it counts as unknown.
func ReadChangelog(path string) []Release {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []Release
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}
