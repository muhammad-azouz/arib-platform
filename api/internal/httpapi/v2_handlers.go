package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/internal/perm"
)

// UseDevices sets the service behind /v2/activate, /v2/lease and /v2/release.
// Call it before serving requests.
func (s *Server) UseDevices(d *entitlement.Devices) { s.devices = d }

func (s *Server) handleV2Activate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MachineID   string `json:"machine_id"`
		MachineName string `json:"machine_name"`
		OS          string `json:"os"`
		// Optional: which tenant or branch, when the account can use several.
		TenantID string `json:"tenant_id"`
		BranchID string `json:"branch_id"`
	}
	if err := decode(r, &req); err != nil || strings.TrimSpace(req.MachineID) == "" {
		writeInvalidRequest(w)
		return
	}
	b, err := s.devices.Bind(r.Context(), claimsFrom(r.Context()).Subject, entitlement.BindRequest{
		PC:       entitlement.PC{MachineID: req.MachineID, MachineName: req.MachineName, OS: req.OS},
		TenantID: req.TenantID,
		BranchID: strings.ToLower(req.BranchID), // ids are stored in lower case
	})
	if err != nil {
		s.writeV2Error(w, err, nil)
		return
	}
	body, err := s.leaseBody(b)
	if err != nil {
		s.writeV2Error(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// handleV2Lease refreshes a lease. The lease itself is the credential.
func (s *Server) handleV2Lease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Lease     string `json:"lease"`
		MachineID string `json:"machine_id"`
		// Sent once the PC has created its company and branch locally. The
		// first PC of a tenant registers them; for the others nothing changes.
		Company *struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Phone     string `json:"phone"`
			Address   string `json:"address"`
			TaxNumber string `json:"tax_number"`
		} `json:"company"`
		Branch *struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Phone1  string `json:"phone1"`
			Phone2  string `json:"phone2"`
			Phone3  string `json:"phone3"`
			Address string `json:"address"`
		} `json:"branch"`
	}
	if err := decode(r, &req); err != nil || req.Lease == "" || req.MachineID == "" {
		writeInvalidRequest(w)
		return
	}
	var reg *entitlement.Registration
	if req.Company != nil || req.Branch != nil {
		reg = &entitlement.Registration{}
		if c := req.Company; c != nil {
			reg.Company = model.Company{ID: c.ID, Name: c.Name, Phone: c.Phone, Address: c.Address, TaxNumber: c.TaxNumber}
		}
		if b := req.Branch; b != nil {
			reg.Branch = model.Branch{ID: b.ID, Name: b.Name, Phone1: b.Phone1, Phone2: b.Phone2, Phone3: b.Phone3, Address: b.Address}
		}
	}
	b, refused := s.devices.Refresh(r.Context(), req.Lease, req.MachineID, reg)
	if b == nil {
		s.writeV2Error(w, refused, nil)
		return
	}
	body, err := s.leaseBody(b)
	if err != nil {
		s.writeV2Error(w, err, nil)
		return
	}
	if refused != nil {
		s.writeV2Error(w, refused, body) // the PC still gets its lease
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// handleV2Release frees the PC's slot. Only the PC itself can, with its lease.
func (s *Server) handleV2Release(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Lease     string `json:"lease"`
		MachineID string `json:"machine_id"`
	}
	if err := decode(r, &req); err != nil || req.Lease == "" || req.MachineID == "" {
		writeInvalidRequest(w)
		return
	}
	if err := s.devices.Release(r.Context(), req.Lease, req.MachineID); err != nil {
		s.writeV2Error(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "released"})
}

// leaseBody is the answer to a successful activate or refresh.
func (s *Server) leaseBody(b *entitlement.Binding) (map[string]any, error) {
	lease, err := s.devices.Lease(*b)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"lease":      lease,
		"tenant_id":  b.Tenant.ID,
		"binding_id": b.Device.ID,
		"branch_id":  b.Device.BranchID, // empty while the PC waits for its branch
	}, nil
}

func writeInvalidRequest(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "invalid body"})
}

// v2Errors gives every refusal of the device routes its own code. A failure
// that is not listed answers 500 without a code: the desktop must treat that,
// like a lost connection, as temporary.
var v2Errors = []struct {
	err    error
	status int
	code   string
	msg    string
}{
	// The desktop ends its session on these three, and on nothing else.
	{entitlement.ErrReleased, http.StatusForbidden, "released", "تم إلغاء تفعيل هذا الجهاز"},
	{entitlement.ErrSuspended, http.StatusForbidden, "suspended", "تم إيقاف هذه المنشأة — تواصل معنا"},
	{entitlement.ErrUnknownBinding, http.StatusForbidden, "unknown_binding", "هذا الجهاز غير مسجل"},

	{entitlement.ErrInvalidLease, http.StatusUnauthorized, "invalid_lease", "ترخيص غير صالح — سجّل الدخول لتفعيل الجهاز"},
	{entitlement.ErrMachineMismatch, http.StatusForbidden, "machine_mismatch", "هذا الترخيص يخص جهازًا آخر"},
	{entitlement.ErrCompanyConflict, http.StatusConflict, "company_conflict", "هذه المنشأة مسجلة بشركة أخرى غير المسجلة على هذا الجهاز"},
	{entitlement.ErrInvalidRegistration, http.StatusBadRequest, "invalid_registration", "بيانات الشركة أو الفرع غير مكتملة"},
	{entitlement.ErrNotMigrated, http.StatusConflict, "not_migrated", "هذا الحساب ما زال على نظام التراخيص السابق"},
	{entitlement.ErrSlotLimit, http.StatusConflict, "slot_limit", "كل أجهزة هذا الفرع مستخدمة — حرّر جهازًا أو تواصل معنا لإضافة جهاز"},
	{entitlement.ErrTrialUsed, http.StatusForbidden, "trial_used", "استُخدمت الفترة التجريبية على هذا الجهاز من قبل"},
	{entitlement.ErrBranchNotAllowed, http.StatusForbidden, "forbidden_scope", "هذا الفرع خارج نطاق صلاحياتك"},
	{entitlement.ErrForbidden, http.StatusForbidden, "forbidden", "هذه المنشأة لا تتبع حسابك"},
	{entitlement.ErrUnknownBranch, http.StatusNotFound, "unknown_branch", "الفرع غير موجود"},
	{entitlement.ErrBranchInactive, http.StatusForbidden, "branch_inactive", "هذا الفرع متوقف"},
	{entitlement.ErrMembersCannotCreateTenant, http.StatusForbidden, "members_cannot_create_tenant", "هذا الحساب مدعو كعضو ولا يمكنه بدء فترة تجريبية"},
}

// writeV2Error writes a refusal. extra is added to the body when not nil.
func (s *Server) writeV2Error(w http.ResponseWriter, err error, extra map[string]any) {
	body := map[string]any{}
	for k, v := range extra {
		body[k] = v
	}
	var choose *entitlement.BranchRequiredError
	var limit *entitlement.ReleaseLimitError
	switch {
	case errors.Is(err, entitlement.ErrNotPermitted):
		writeForbiddenPermission(w, perm.DevicesActivate)
		return
	case errors.As(err, &choose):
		body["code"], body["error"] = "branch_required", "اختر الفرع"
		body["branches"] = choose.Choices
		writeJSON(w, http.StatusConflict, body)
		return
	case errors.As(err, &limit):
		body["code"], body["error"] = "release_limit", "تم تحرير هذا الجهاز عدة مرات خلال الشهر — تواصل معنا"
		body["retry_at"] = limit.RetryAt
		writeJSON(w, http.StatusTooManyRequests, body)
		return
	}
	for _, e := range v2Errors {
		if errors.Is(err, e.err) {
			body["code"], body["error"] = e.code, e.msg
			writeJSON(w, e.status, body)
			return
		}
	}
	s.log.Error("device request failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "request failed")
}
