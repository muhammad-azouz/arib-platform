package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/internal/updates"
	"github.com/go-chi/chi/v5"
	"golang.org/x/mod/semver"
)

// The Velopack update feed with the entitlement gate
// (desktop/tasks/spec-app-updates.md). Static files under updatesDir, laid out
// {channel}/{rid}/<file>. Per file class, when the gate is on:
//
//   - changelog.{channel}.json — free. The upsell surface: every machine can
//     always see what exists; it also doubles as the version→publish-date map.
//   - Setup.exe / Portable.zip — free, same as changelog. A browser download
//     (in-app "download installer" handoff, or a website link) can't attach a
//     token, and gating them added nothing: the actual entitlement boundary is
//     the auto-update feed below (which stays gated) plus version_not_entitled
//     on validate/bind — an installer of the head is no more of a bypass than
//     any commercial installer being downloadable without a license.
//   - releases.{channel}.json — requires a valid license token; the served
//     manifest is FILTERED to releases published inside the token's
//     updatesUntil window, or free for it (updates.Release.CoveredBy), so the
//     client's Velopack naturally targets the newest entitled version. It also
//     lists older releases, and hides those that would be a downgrade
//     (wouldDowngrade).
//   - *.nupkg — requires a token; 403 for a release the manifest would hide
//     (defense in depth behind the filtered manifest).
//   - anything else (RELEASES-*, assets.*.json) — requires a token; metadata
//     only, no date check.
//
// Fail-open rule: a version absent from the changelog (pre-changelog fleet,
// odd filenames) is never blocked, and a token without updatesUntil
// (grandfathered) sees everything. Directory listings stay disabled.
func (s *Server) handleUpdates(w http.ResponseWriter, r *http.Request) {
	// releases.{channel}.json is filtered per-license (serveFilteredManifest) —
	// a shared cache (Cloudflare et al.) sitting in front of this route must
	// never cache any response from it, or one client's entitlement-filtered
	// view can leak to another. Set unconditionally, before any branch below.
	w.Header().Set("Cache-Control", "no-store")

	if s.updatesDir == "" {
		writeErr(w, http.StatusNotFound, "updates feed not configured")
		return
	}

	rel := chi.URLParam(r, "*")
	// path.Clean on a rooted copy collapses any ".." before it can escape;
	// the prefix check below is defense in depth (symlinks, odd separators).
	fp := filepath.Join(s.updatesDir, filepath.FromSlash(path.Clean("/"+rel)))
	root := filepath.Clean(s.updatesDir) + string(os.PathSeparator)
	if !strings.HasPrefix(fp, root) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	st, err := os.Stat(fp)
	if err != nil || st.IsDir() {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	base := filepath.Base(fp)
	channel := strings.SplitN(path.Clean("/"+rel), "/", 3)[1] // {channel}/{rid}/file

	gateOff := !s.updatesAuth || s.tokenVerifier == nil
	isChangelog := base == "changelog."+channel+".json"
	isInstaller := strings.HasSuffix(base, "Setup.exe") || strings.HasSuffix(base, "Portable.zip")

	if gateOff || isChangelog || isInstaller {
		http.ServeFile(w, r, fp)
		return
	}

	e, isLease, ok := s.verifyFeedToken(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "license token required")
		return
	}

	// Grandfathered (no updatesUntil in the token) ⇒ unlimited entitlement.
	if e == nil {
		http.ServeFile(w, r, fp)
		return
	}

	switch {
	case base == "releases."+channel+".json":
		s.serveFilteredManifest(w, fp, channel, *e, isLease, r.URL.Query().Get("localVersion"))
	case strings.HasSuffix(base, ".nupkg"):
		if v, found := nupkgVersion(base, channel); found {
			if rel, known := channelReleases(fp, channel)[v]; known && !rel.CoveredBy(*e) {
				writeErr(w, http.StatusForbidden, "version not covered by this license's update plan")
				return
			}
		}
		http.ServeFile(w, r, fp)
	default:
		// Metadata (RELEASES-*, assets.*.json): token was enough.
		http.ServeFile(w, r, fp)
	}
}

// verifyFeedToken checks the Authorization header carries a validly signed
// license token, a v2 lease or an old one, and returns what it says about
// updates. nil means unlimited. Only the signature is checked — entitlement is independent
// of license validity (an expired license may still reinstall in-window
// releases), so hardExpiry/machine binding are deliberately not enforced here.
func (s *Server) verifyFeedToken(r *http.Request) (e *model.Entitlement, isLease, ok bool) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	h = strings.TrimPrefix(h, "Bearer ")
	if h == "" {
		return nil, false, false
	}
	if l, err := s.tokenVerifier.VerifyLease(h); err == nil {
		e := &model.Entitlement{UpdatesUntil: l.UpdatesUntil}
		if l.GrantedVersion != nil {
			e.GrantedVersion = *l.GrantedVersion
		}
		if l.CloudPaidUntil != nil {
			e.Cloud = &model.CloudSubscription{PaidUntil: *l.CloudPaidUntil}
		}
		return e, true, true
	}
	p, err := s.tokenVerifier.Verify(h)
	if err != nil {
		return nil, false, false
	}
	if p.UpdatesUntil == nil {
		return nil, false, true
	}
	return &model.Entitlement{UpdatesUntil: *p.UpdatesUntil}, false, true
}

// serveFilteredManifest rewrites releases.{channel}.json to only the assets
// whose release the entitlement covers and the PC may be offered. Versions
// unknown to the changelog are not blocked by the entitlement.
func (s *Server) serveFilteredManifest(w http.ResponseWriter, fp, channel string, e model.Entitlement, isLease bool, local string) {
	raw, err := os.ReadFile(fp)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		writeErr(w, http.StatusInternalServerError, "malformed manifest")
		return
	}
	var assets []json.RawMessage
	_ = json.Unmarshal(doc["Assets"], &assets)

	releases := channelReleases(fp, channel)
	versions := make([]string, len(assets))
	newest := ""
	for i, a := range assets {
		var meta struct {
			Version string `json:"Version"`
		}
		_ = json.Unmarshal(a, &meta)
		versions[i] = meta.Version
		if newest == "" || semver.Compare("v"+meta.Version, "v"+newest) > 0 {
			newest = meta.Version
		}
	}
	running, known := releases[local]
	if !known { // maybe a build from another channel
		running, known = updates.NewResolver(s.updatesDir).Release(local)
	}
	refused := isLease && known && !running.CoveredBy(e)
	kept := make([]json.RawMessage, 0, len(assets))
	for i, a := range assets {
		v := versions[i]
		if rel, known := releases[v]; known && !rel.CoveredBy(e) {
			continue
		}
		if v != newest && !refused && wouldDowngrade(local, v) {
			continue
		}
		kept = append(kept, a)
	}
	filtered, err := json.Marshal(kept)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "filter failed")
		return
	}
	doc["Assets"] = filtered
	out, err := json.Marshal(doc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "filter failed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

// wouldDowngrade reports whether offering v would move a PC on version local
// back. The apps install the newest version the manifest shows even when it is
// older than theirs, so older releases must not reach them. Two are let through
// by the caller: the newest release, because pulling a bad one or changing
// channel moves PCs back on purpose, and anything for a build the lease does
// not include, which cannot run at all. Velopack sends its version; an app that
// does not can only download the newest installer, so it sees no older release.
func wouldDowngrade(local, v string) bool {
	return local == "" || semver.Compare("v"+v, "v"+local) < 0
}

// channelReleases loads the changelog beside a feed file, by version.
// Missing/malformed changelog yields an empty map — every lookup then fails
// open, which is the required behavior for pre-changelog feeds.
func channelReleases(fp, channel string) map[string]updates.Release {
	list := updates.ReadChangelog(filepath.Join(filepath.Dir(fp), "changelog."+channel+".json"))
	m := make(map[string]updates.Release, len(list))
	for _, r := range list {
		m[r.Version] = r
	}
	return m
}

// nupkgVersion extracts the semver from a Velopack package filename:
// {PackId}-{version}-{channel}-{full|delta}.nupkg. Unparseable names report
// not-found and fail open.
func nupkgVersion(base, channel string) (string, bool) {
	name := strings.TrimSuffix(base, ".nupkg")
	for _, suffix := range []string{"-" + channel + "-full", "-" + channel + "-delta"} {
		if strings.HasSuffix(name, suffix) {
			v := strings.TrimSuffix(name, suffix)
			if i := strings.IndexByte(v, '-'); i > 0 {
				return v[i+1:], true
			}
		}
	}
	return "", false
}
