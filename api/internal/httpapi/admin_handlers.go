package httpapi

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/aribpos/license-api/internal/updates"
	"github.com/go-chi/chi/v5"
)

func (s *Server) handleAdminSearchClients(w http.ResponseWriter, r *http.Request) {
	clients, err := s.admin.SearchClients(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "search failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"clients": clients})
}

func (s *Server) handleAdminCreateClient(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email     string `json:"email"`
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Notes     string `json:"notes"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	acc, err := s.admin.FindOrCreateClient(r.Context(), req.Email, req.FirstName, req.LastName, req.Notes)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) handleAdminGetClient(w http.ResponseWriter, r *http.Request) {
	view, err := s.admin.GetClient(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "client not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "load failed")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleAdminUpdateClient(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		FirstName string `json:"first_name"`
		LastName  string `json:"last_name"`
		Notes     string `json:"notes"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	acc, err := s.admin.UpdateClient(r.Context(), c.Email, chi.URLParam(r, "id"), req.FirstName, req.LastName, req.Notes)
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "client not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update failed")
		return
	}
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.admin.Stats(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "stats failed")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleAdminAssignLicenses(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		Email     string     `json:"email"`
		Modules   []string   `json:"modules"`
		Seats     int        `json:"seats"`
		ExpiresAt *time.Time `json:"expires_at"` // nil/omitted = perpetual
		Count     int        `json:"count"`
		Notes     string     `json:"notes"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	modules, err := model.NormalizeModules(req.Modules)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Seats < 0 {
		writeErr(w, http.StatusBadRequest, "seats must not be negative")
		return
	}
	lics, err := s.admin.AssignLicenses(r.Context(), req.Email, modules, req.Seats, req.ExpiresAt, req.Count, c.Email, req.Notes)
	if refusedManaged(w, err) {
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"licenses": lics})
}

// handleAdminListModules returns the module catalog so the admin panel can
// render the module tree from data rather than a hardcoded list.
func (s *Server) handleAdminListModules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"modules": model.Catalog})
}

// handleAdminUpdateLicenseModules replaces an existing license's modules and
// terminal seat count (upgrade or downgrade). Returns the updated license.
func (s *Server) handleAdminUpdateLicenseModules(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		Modules []string `json:"modules"`
		Seats   int      `json:"seats"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	modules, err := model.NormalizeModules(req.Modules)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Seats < 0 {
		writeErr(w, http.StatusBadRequest, "seats must not be negative")
		return
	}
	l, err := s.admin.UpdateLicenseModules(r.Context(), c.Email, chi.URLParam(r, "id"), modules, req.Seats)
	if refusedManaged(w, err) {
		return
	}
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "license not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update failed")
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) handleAdminLicenseStatus(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		Status string `json:"status"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	status := model.LicenseStatus(req.Status)
	if status != model.LicenseActive && status != model.LicenseSuspended && status != model.LicenseExpired {
		writeErr(w, http.StatusBadRequest, "invalid status")
		return
	}
	if err := s.admin.SetLicenseStatus(r.Context(), c.Email, chi.URLParam(r, "id"), status); err != nil {
		if refusedManaged(w, err) {
			return
		}
		writeErr(w, http.StatusInternalServerError, "update failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleAdminSignOffline(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		MachineID string `json:"machine_id"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if req.MachineID == "" {
		writeErr(w, http.StatusBadRequest, "machine_id is required")
		return
	}
	token, err := s.admin.SignOffline(r.Context(), c.Email, chi.URLParam(r, "id"), req.MachineID)
	if refusedManaged(w, err) {
		return
	}
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "license not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "sign failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"license": token})
}

// handleAdminExtendUpdates moves a license's update-entitlement window (the
// renewal lever — desktop/tasks/spec-app-updates.md). null/omitted clears it
// to unlimited (grandfathered). Returns the updated license.
func (s *Server) handleAdminExtendUpdates(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		UpdatesUntil *time.Time `json:"updates_until"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	l, err := s.admin.ExtendUpdates(r.Context(), c.Email, chi.URLParam(r, "id"), req.UpdatesUntil)
	if refusedManaged(w, err) {
		return
	}
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "license not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "update failed")
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (s *Server) handleAdminForceRelease(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	err := s.admin.ForceRelease(r.Context(), c.Email, chi.URLParam(r, "id"))
	if refusedManaged(w, err) {
		return
	}
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "device not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "release failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "released"})
}

// handleAdminRollout migrates the sync tenant DBs up to the gateway's current
// schema version (retrying behind/failed tenants) and returns a mixed-version
// report (E3).
func (s *Server) handleAdminRollout(w http.ResponseWriter, r *http.Request) {
	rep, err := s.rollout.Rollout(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// handleAdminSchemaReport returns the current mixed-version view without
// migrating anything (E3).
func (s *Server) handleAdminSchemaReport(w http.ResponseWriter, r *http.Request) {
	rep, err := s.rollout.SchemaReport(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	// ?account= narrows it to one client.
	entries, err := s.admin.ListAudit(r.Context(), r.URL.Query().Get("account"), 200)
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "client not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "load failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": entries})
}

// --- price catalogue ---

func (s *Server) handleAdminListCatalog(w http.ResponseWriter, r *http.Request) {
	items, err := s.catalog.List(r.Context())
	if err != nil {
		writeCatalogError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleAdminSetCatalogPrice(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		Amount int64 `json:"amount"` // minor units
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	item, err := s.catalog.SetPrice(r.Context(), chi.URLParam(r, "code"), req.Amount, c.Email)
	if err != nil {
		writeCatalogError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func writeCatalogError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, catalog.ErrInvalidAmount):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, catalog.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	default:
		writeErr(w, http.StatusInternalServerError, "request failed")
	}
}

// --- entitlement (tenants on the new license system) ---

// refusedManaged answers an action of the old license system for a client that
// is no longer on it, and reports whether it did.
func refusedManaged(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, entitlement.ErrManaged) {
		return false
	}
	writeJSON(w, http.StatusConflict, map[string]string{"code": "entitlement_tenant", "error": err.Error()})
	return true
}

func (s *Server) handleAdminEntitlement(w http.ResponseWriter, r *http.Request) {
	s.writeEntitlement(w, r, nil)
}

// writeEntitlement answers with the tenant's entitlement as it is now, or with
// the reason a change was refused.
func (s *Server) writeEntitlement(w http.ResponseWriter, r *http.Request, err error) {
	var v *entitlement.TenantView
	if err == nil {
		v, err = s.grants.View(r.Context(), chi.URLParam(r, "id"))
	}
	if err != nil {
		s.writeEntitlementError(w, err)
		return
	}
	e, now := *v.Tenant.Entitlement, time.Now().UTC()
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":              v.Tenant.ID,
		"entitlement":            e,
		"trial":                  entitlement.Trial(e, now),
		"updates_included_until": entitlement.UpdatesIncludedUntil(e),
		"cloud":                  billing.Summarize(v.Tenant, nil, now),
		"branches":               v.Branches,
		"devices":                v.Devices,
	})
}

func adminBy(r *http.Request, reason string) entitlement.By {
	return entitlement.By{Actor: claimsFrom(r.Context()).Email, Reason: reason}
}

func (s *Server) handleAdminSetSlots(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BranchID string `json:"branch_id"` // empty: the first branch, not registered yet
		Kind     string `json:"kind"`      // pc | ariblink
		From     int    `json:"from"`      // the number the admin saw
		To       int    `json:"to"`
		Reason   string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	s.writeEntitlement(w, r, s.grants.SetSlots(r.Context(), adminBy(r, req.Reason), chi.URLParam(r, "id"), entitlement.SlotChange{
		BranchID: strings.ToLower(req.BranchID), Kind: entitlement.SlotKind(req.Kind), From: req.From, To: req.To,
	}))
}

func (s *Server) handleAdminMoveSlot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind         string `json:"kind"` // pc | ariblink
		FromBranchID string `json:"from_branch_id"`
		ToBranchID   string `json:"to_branch_id"`
		FromSlots    int    `json:"from_slots"` // the number the admin saw there
		Reason       string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	s.writeEntitlement(w, r, s.grants.MoveSlot(r.Context(), adminBy(r, req.Reason), chi.URLParam(r, "id"), entitlement.SlotMove{
		Kind: entitlement.SlotKind(req.Kind), FromBranch: strings.ToLower(req.FromBranchID), ToBranch: strings.ToLower(req.ToBranchID), FromSlots: req.FromSlots,
	}))
}

func (s *Server) handleAdminSetModules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Modules []string `json:"modules"`
		Reason  string   `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	s.writeEntitlement(w, r, s.grants.SetModules(r.Context(), adminBy(r, req.Reason), chi.URLParam(r, "id"), req.Modules))
}

func (s *Server) handleAdminExtendTrial(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TrialEndsAt time.Time `json:"trial_ends_at"`
		Reason      string    `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	s.writeEntitlement(w, r, s.grants.ExtendTrial(r.Context(), adminBy(r, req.Reason), chi.URLParam(r, "id"), req.TrialEndsAt))
}

func (s *Server) handleAdminResetTrial(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Optional: a PC that is refused because it used its trial elsewhere.
		MachineID string `json:"machine_id"`
		Reason    string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	s.writeEntitlement(w, r, s.grants.ResetTrial(r.Context(), adminBy(r, req.Reason), chi.URLParam(r, "id"), req.MachineID))
}

func (s *Server) handleAdminGrantVersion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Version string `json:"version"`
		Reason  string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	s.writeEntitlement(w, r, s.grants.GrantVersion(r.Context(), adminBy(r, req.Reason), chi.URLParam(r, "id"), req.Version))
}

func (s *Server) handleAdminReleaseDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	s.writeEntitlement(w, r, s.grants.ReleaseDevice(r.Context(), adminBy(r, req.Reason), chi.URLParam(r, "id"), chi.URLParam(r, "deviceId")))
}

// handleAdminReleases lists the versions that can be granted, newest first. A
// version that several channels carry is listed once.
func (s *Server) handleAdminReleases(w http.ResponseWriter, r *http.Request) {
	list := []updates.Release{}
	seen := map[string]bool{}
	for _, rel := range updates.NewResolver(s.updatesDir).Releases() {
		if !seen[rel.Version] {
			seen[rel.Version] = true
			list = append(list, rel)
		}
	}
	slices.SortStableFunc(list, func(a, b updates.Release) int { return b.PublishedAt.Compare(a.PublishedAt) })
	writeJSON(w, http.StatusOK, map[string]any{"releases": list})
}

func (s *Server) writeEntitlementError(w http.ResponseWriter, err error) {
	var inUse *entitlement.SlotsInUseError
	if errors.As(err, &inUse) {
		writeJSON(w, http.StatusConflict, map[string]any{"code": "slots_in_use", "error": err.Error(), "in_use": inUse.InUse})
		return
	}
	for _, known := range []struct {
		err    error
		status int
		code   string
	}{
		{entitlement.ErrReasonRequired, http.StatusBadRequest, "reason_required"},
		{entitlement.ErrInvalidSlots, http.StatusBadRequest, "invalid_slots"},
		{entitlement.ErrInvalidModule, http.StatusBadRequest, "invalid_module"},
		{entitlement.ErrInvalidTrialEnd, http.StatusBadRequest, "invalid_trial_end"},
		{entitlement.ErrUnknownVersion, http.StatusBadRequest, "unknown_version"},
		{entitlement.ErrUnknownBranch, http.StatusNotFound, "unknown_branch"},
		{entitlement.ErrUnknownBinding, http.StatusNotFound, "unknown_device"},
		{entitlement.ErrNoTrialRecord, http.StatusNotFound, "no_trial_record"},
		{entitlement.ErrNotMigrated, http.StatusConflict, "not_migrated"},
		{entitlement.ErrSlotsChanged, http.StatusConflict, "slots_changed"},
		{entitlement.ErrBranchPending, http.StatusConflict, "branch_pending"},
		{entitlement.ErrBranchInactive, http.StatusConflict, "branch_inactive"},
		{entitlement.ErrTrialPaid, http.StatusConflict, "trial_paid"},
		{entitlement.ErrInvoiceNotApplied, http.StatusConflict, "invoice_not_applied"},
		{entitlement.ErrLowerGrant, http.StatusConflict, "lower_grant"},
	} {
		if errors.Is(err, known.err) {
			writeJSON(w, known.status, map[string]string{"code": known.code, "error": err.Error()})
			return
		}
	}
	if errors.Is(err, mongostore.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	s.log.Error("entitlement change failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "request failed")
}
