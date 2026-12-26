package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/model"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/aribpos/license-api/internal/tenant"
	"github.com/go-chi/chi/v5"
)

// --- admin: bills (subscription billing) ---

func (s *Server) handleAdminCreateBill(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		Amount   int64     `json:"amount"`
		Currency string    `json:"currency"`
		StartsAt time.Time `json:"starts_at"`
		EndsAt   time.Time `json:"ends_at"`
		Notes    string    `json:"notes"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	res, err := s.billing.Create(r.Context(), chi.URLParam(r, "id"),
		req.Amount, req.Currency, req.StartsAt, req.EndsAt, req.Notes, c.Email)
	if err != nil {
		s.writeBillingError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"bill":          res.Bill,
		"provisioned":   res.Provisioned,
		"provision_err": res.ProvisionErr,
		"summary":       res.Summary,
	})
}

func (s *Server) handleAdminListBills(w http.ResponseWriter, r *http.Request) {
	bills, summary, err := s.billing.ListWithSummary(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeBillingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bills": bills, "summary": summary})
}

func (s *Server) handleAdminVoidBill(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		Reason string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	if err := s.billing.Void(r.Context(), chi.URLParam(r, "id"), req.Reason, c.Email); err != nil {
		s.writeBillingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "voided"})
}

func (s *Server) writeBillingError(w http.ResponseWriter, err error) {
	switch {
	case refusedManaged(w, err):
	case errors.Is(err, billing.ErrInvalidAmount),
		errors.Is(err, billing.ErrInvalidPeriod),
		errors.Is(err, billing.ErrVoidReasonRequired),
		errors.Is(err, billing.ErrBillNotPaid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, mongostore.ErrNotFound), errors.Is(err, billing.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	default:
		writeErr(w, http.StatusInternalServerError, "request failed")
	}
}

// --- admin: central data of clients whose cloud ended ---

func (s *Server) handleAdminLapsedCloudData(w http.ResponseWriter, r *http.Request) {
	list, err := s.retention.Lapsed(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "request failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenants": list})
}

func (s *Server) handleAdminDeleteCloudData(w http.ResponseWriter, r *http.Request) {
	err := s.retention.Delete(r.Context(), claimsFrom(r.Context()).Email, chi.URLParam(r, "id"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	case errors.Is(err, billing.ErrCloudRunning), errors.Is(err, billing.ErrNoCentralData),
		errors.Is(err, billing.ErrStillKept), errors.Is(err, billing.ErrNotWarnedTwice):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, mongostore.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, tenant.ErrNotSubscribed):
		writeErr(w, http.StatusConflict, "this client's central database has no server assigned; nothing was deleted")
	case errors.As(err, new(*tenant.GatewayError)):
		writeErr(w, http.StatusBadGateway, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "request failed")
	}
}

// --- admin: invoices (tenants with an entitlement) ---

// orderRequest is what the invoice is for, before the server prices it.
type orderRequest []struct {
	Code       string `json:"code"`
	Qty        int    `json:"qty"`         // cloud: months or years
	BranchID   string `json:"branch_id"`   // extra_pc, extra_ariblink
	BranchName string `json:"branch_name"` // extra_branch: the new branch
}

func (o orderRequest) lines() []billing.OrderLine {
	out := make([]billing.OrderLine, 0, len(o))
	for _, l := range o {
		out = append(out, billing.OrderLine(l))
	}
	return out
}

// handleAdminPreviewInvoice prices an order without storing anything.
func (s *Server) handleAdminPreviewInvoice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Lines orderRequest `json:"lines"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	inv, err := s.billing.PreviewInvoice(r.Context(), chi.URLParam(r, "id"), req.Lines.lines())
	if err != nil {
		writeInvoiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": inv.Lines, "total": inv.Total, "currency": inv.Currency})
}

func (s *Server) handleAdminIssueInvoice(w http.ResponseWriter, r *http.Request) {
	c := claimsFrom(r.Context())
	var req struct {
		Lines orderRequest `json:"lines"`
		Notes string       `json:"notes"`
		// The total the admin was shown (preview). Optional: when set and no
		// longer right, the invoice is not issued.
		ExpectedTotal *int64 `json:"expected_total"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	var inv *model.Invoice
	var err error
	if tenantID, order := chi.URLParam(r, "id"), req.Lines.lines(); req.ExpectedTotal != nil {
		inv, err = s.billing.IssueInvoiceAt(r.Context(), tenantID, order, *req.ExpectedTotal, req.Notes, c.Email)
	} else {
		inv, err = s.billing.IssueInvoice(r.Context(), tenantID, order, req.Notes, c.Email)
	}
	if err != nil {
		writeInvoiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"invoice": inv})
}

func (s *Server) handleAdminListInvoices(w http.ResponseWriter, r *http.Request) {
	invoices, err := s.billing.Invoices(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeInvoiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invoices": invoices})
}

func (s *Server) handleAdminPayInvoice(w http.ResponseWriter, r *http.Request) {
	res, err := s.billing.PayInvoice(r.Context(), chi.URLParam(r, "id"), claimsFrom(r.Context()).Email)
	writeSettled(w, res, err)
}

// handleAdminApplyInvoice retries a paid invoice that did not fully take effect.
func (s *Server) handleAdminApplyInvoice(w http.ResponseWriter, r *http.Request) {
	res, err := s.billing.RetryInvoice(r.Context(), chi.URLParam(r, "id"), claimsFrom(r.Context()).Email)
	writeSettled(w, res, err)
}

// writeSettled answers 200 even when apply_err or provision_err is set: the
// payment is recorded, and the caller shows what is left to retry.
func writeSettled(w http.ResponseWriter, res *billing.SettleResult, err error) {
	if err != nil {
		writeInvoiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"invoice":       res.Invoice,
		"apply_err":     res.ApplyErr,
		"provisioned":   res.Provisioned,
		"provision_err": res.ProvisionErr,
	})
}

func (s *Server) handleAdminCancelInvoice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid body")
		return
	}
	inv, err := s.billing.CancelInvoice(r.Context(), chi.URLParam(r, "id"), req.Reason, claimsFrom(r.Context()).Email)
	if err != nil {
		writeInvoiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invoice": inv})
}

func writeInvoiceError(w http.ResponseWriter, err error) {
	for _, known := range []struct {
		err    error
		status int
		code   string
	}{
		{billing.ErrInvalidLine, http.StatusBadRequest, "invalid_line"},
		{billing.ErrNoPrice, http.StatusConflict, "no_price"},
		{billing.ErrNoCompany, http.StatusConflict, "no_company"},
		{billing.ErrNotMigrated, http.StatusConflict, "not_migrated"},
		{billing.ErrTotalChanged, http.StatusConflict, "total_changed"},
		{billing.ErrBranchesChanged, http.StatusConflict, "branches_changed"},
		{billing.ErrInvoiceNotPending, http.StatusConflict, "invoice_not_pending"},
		{billing.ErrInvoiceNotPaid, http.StatusConflict, "invoice_not_paid"},
	} {
		if errors.Is(err, known.err) {
			writeJSON(w, known.status, map[string]string{"code": known.code, "error": err.Error()})
			return
		}
	}
	if errors.Is(err, billing.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeErr(w, http.StatusInternalServerError, "request failed")
}
