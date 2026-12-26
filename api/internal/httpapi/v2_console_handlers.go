package httpapi

import (
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/model"
	"github.com/go-chi/chi/v5"
)

// The merchant's side of the license redesign, under /v2/tenants/{id}.
// requirePerm has checked the permission; requireAllBranches guards everything
// that is about the whole tenant.

func (s *Server) handleEntitlement(w http.ResponseWriter, r *http.Request) {
	v, err := s.grants.View(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}
	e, now := *v.Tenant.Entitlement, time.Now().UTC()

	type trial struct {
		State    entitlement.TrialState `json:"state"`
		EndsAt   *time.Time             `json:"ends_at"`
		DaysLeft int                    `json:"days_left"` // a started day counts
	}
	tr := trial{State: entitlement.Trial(e, now), EndsAt: e.TrialEndsAt}
	if tr.State == entitlement.TrialActive {
		tr.DaysLeft = int(math.Ceil(e.TrialEndsAt.Sub(now).Hours() / 24))
	}
	type cloud struct {
		billing.Summary
		Free          bool `json:"free"`           // the trial's cloud
		Ready         bool `json:"ready"`          // it has its database
		FreeAvailable bool `json:"free_available"` // POST trial-cloud has something to do

		// After sync stopped: until when the central data is kept, or that it is
		// gone. After a renewal: when it had been deleted, so that every branch
		// must send its data again.
		DataKeptUntil *time.Time `json:"data_kept_until,omitempty"`
		DataDeleted   bool       `json:"data_deleted,omitempty"`
		ResyncSince   *time.Time `json:"resync_since,omitempty"`
	}
	cl := cloud{
		Summary:       billing.Summarize(v.Tenant, nil, now),
		Free:          entitlement.OnTrialCloud(e),
		Ready:         v.Tenant.DBName != "",
		FreeAvailable: billing.CanStartTrialCloud(v.Tenant),
	}
	if kept, ok := billing.RetentionOf(v.Tenant, now); ok {
		if cl.DataDeleted = kept.Deleted; !kept.Deleted {
			cl.DataKeptUntil = &kept.KeptUntil
		}
	}
	if at, ok := billing.NeedsFullResync(v.Tenant, now); ok {
		cl.ResyncSince = &at
	}

	scope := scopeFrom(r.Context())
	branches := []entitlement.BranchView{}
	for _, b := range v.Branches {
		// The pending branch has no id, so a limited member never matches it.
		if scope.AllowsBranch(b.ID) {
			branches = append(branches, b)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tenant_id":              v.Tenant.ID,
		"trial":                  tr,
		"updates_included_until": entitlement.UpdatesIncludedUntil(e),
		"cloud":                  cl,
		"branches":               branches,
	})
}

// handleEntitlementDevices lists the PCs that hold a slot now.
func (s *Server) handleEntitlementDevices(w http.ResponseWriter, r *http.Request) {
	v, err := s.grants.View(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}
	type device struct {
		ID          string    `json:"id"`
		BranchID    string    `json:"branch_id"` // empty while the first branch is not registered
		MachineName string    `json:"machine_name"`
		OS          string    `json:"os"`
		ActivatedAt time.Time `json:"activated_at"`
		LastSeenAt  time.Time `json:"last_seen_at"`
	}
	scope := scopeFrom(r.Context())
	list := []device{}
	for _, d := range v.Devices {
		if d.Status == model.DeviceActive && scope.AllowsBranch(d.BranchID) {
			list = append(list, device{d.ID, d.BranchID, d.MachineName, d.OS, d.BoundAt, d.LastSeenAt})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": list})
}

// invoiceView is an invoice as its merchant sees it, without the admin's notes
// or who issued it.
type invoiceView struct {
	ID        string              `json:"id"`
	Number    int64               `json:"number"`
	Status    model.InvoiceStatus `json:"status"`
	Applied   bool                `json:"applied"` // false on a paid one: not in effect yet
	Lines     []invoiceLineView   `json:"lines"`
	Total     int64               `json:"total"` // minor units
	Currency  string              `json:"currency"`
	CreatedAt time.Time           `json:"created_at"`
	PaidAt    *time.Time          `json:"paid_at,omitempty"`
}

type invoiceLineView struct {
	Code       string `json:"code"`
	Qty        int    `json:"qty"`
	UnitAmount int64  `json:"unit_amount"`
	BranchName string `json:"branch_name"`
	// Set on the cloud of a branch that joins a running period.
	PeriodStart *time.Time `json:"period_start,omitempty"`
	PeriodEnd   *time.Time `json:"period_end,omitempty"`
}

func viewInvoice(inv model.Invoice) invoiceView {
	return invoiceView{
		ID: inv.ID, Number: inv.Number, Status: inv.Status, Applied: inv.AppliedAt != nil, Lines: viewLines(inv.Lines),
		Total: inv.Total, Currency: inv.Currency, CreatedAt: inv.CreatedAt, PaidAt: inv.PaidAt,
	}
}

func viewLines(lines []model.InvoiceLine) []invoiceLineView {
	out := make([]invoiceLineView, 0, len(lines))
	for _, l := range lines {
		out = append(out, invoiceLineView{l.Code, l.Qty, l.UnitAmount, l.BranchName, l.PeriodStart, l.PeriodEnd})
	}
	return out
}

func (s *Server) handleInvoices(w http.ResponseWriter, r *http.Request) {
	invoices, err := s.billing.Invoices(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}
	list := make([]invoiceView, 0, len(invoices))
	for _, inv := range invoices {
		list = append(list, viewInvoice(inv))
	}
	writeJSON(w, http.StatusOK, map[string]any{"invoices": list})
}

// handleOrderable lists what the tenant can order now, with prices.
func (s *Server) handleOrderable(w http.ResponseWriter, r *http.Request) {
	items, err := s.billing.Orderable(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}
	type item struct {
		Code     string `json:"code"`
		Amount   int64  `json:"amount"` // minor units
		Currency string `json:"currency"`
	}
	list := make([]item, 0, len(items))
	for _, it := range items {
		list = append(list, item{it.Code, *it.Amount, it.Currency})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// handlePreviewOrder prices an order without storing anything.
func (s *Server) handlePreviewOrder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Lines orderRequest `json:"lines"`
	}
	if err := decode(r, &req); err != nil {
		writeInvalidRequest(w)
		return
	}
	inv, err := s.billing.PreviewInvoice(r.Context(), chi.URLParam(r, "id"), req.Lines.lines())
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": viewLines(inv.Lines), "total": inv.Total, "currency": inv.Currency})
}

func (s *Server) handlePlaceOrder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Lines orderRequest `json:"lines"`
		// The total the merchant was shown. It is only compared, never stored.
		ExpectedTotal *int64 `json:"expected_total"`
	}
	if err := decode(r, &req); err != nil || req.ExpectedTotal == nil {
		writeInvalidRequest(w)
		return
	}
	inv, err := s.billing.PlaceOrder(r.Context(), chi.URLParam(r, "id"), req.Lines.lines(), *req.ExpectedTotal, claimsFrom(r.Context()).Email)
	if err != nil {
		s.writeConsoleError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"invoice": viewInvoice(*inv)})
}

// handleStartTrialCloud answers like GET entitlement.
func (s *Server) handleStartTrialCloud(w http.ResponseWriter, r *http.Request) {
	if err := s.billing.StartTrialCloud(r.Context(), chi.URLParam(r, "id"), claimsFrom(r.Context()).Email); err != nil {
		s.writeConsoleError(w, err)
		return
	}
	s.handleEntitlement(w, r)
}

var consoleErrors = []struct {
	err    error
	status int
	code   string
	msg    string
}{
	{billing.ErrNotMigrated, http.StatusConflict, "not_migrated", "هذا الحساب ما زال على نظام التراخيص السابق"},
	{billing.ErrInvalidLine, http.StatusBadRequest, "invalid_line", "لا يمكن طلب هذا البند الآن — حدّث الصفحة وحاول مرة أخرى"},
	{billing.ErrNoPrice, http.StatusConflict, "no_price", "هذا البند غير متاح للطلب حاليًا — تواصل معنا"},
	{billing.ErrNoCompany, http.StatusConflict, "no_company", "سجّل بيانات الشركة أولًا قبل طلب فرع جديد"},
	{billing.ErrTotalChanged, http.StatusConflict, "total_changed", "تغيّر الإجمالي — راجع المبلغ الجديد ثم أكّد الطلب"},
	{billing.ErrNoTrial, http.StatusConflict, "no_trial", "المزامنة المجانية متاحة خلال الفترة التجريبية فقط"},
	{billing.ErrCloudExists, http.StatusConflict, "cloud_exists", "لديك اشتراك مزامنة بالفعل"},
	{billing.ErrProvision, http.StatusServiceUnavailable, "provision_failed", "تم تفعيل المزامنة، لكن تجهيزها لم يكتمل — حاول مرة أخرى"},
}

func (s *Server) writeConsoleError(w http.ResponseWriter, err error) {
	var pending *billing.OrderPendingError
	if errors.As(err, &pending) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"code":    "order_pending",
			"error":   "سبق تسجيل هذا الطلب ولم تكتمل فاتورته بعد",
			"invoice": viewInvoice(*pending.Invoice),
		})
		return
	}
	if errors.Is(err, billing.ErrNotFound) && !errors.Is(err, billing.ErrProvision) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	for _, k := range consoleErrors {
		if errors.Is(err, k.err) {
			if k.status >= 500 {
				s.log.Error("console request failed", "err", err)
			}
			writeJSON(w, k.status, map[string]string{"code": k.code, "error": k.msg})
			return
		}
	}
	s.log.Error("console request failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "request failed")
}
