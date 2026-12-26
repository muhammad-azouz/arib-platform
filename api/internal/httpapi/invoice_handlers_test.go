package httpapi

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/auth"
	"github.com/aribpos/license-api/internal/billing"
)

func TestAdminInvoiceRoutes_AdminOnly(t *testing.T) {
	tokens := auth.NewTokenManager([]byte("test-secret"), time.Hour, time.Hour)
	srv := New(auth.NewService(auth.Deps{Tokens: tokens}), nil, nil, nil, nil, nil, nil, nil, nil,
		slog.New(slog.DiscardHandler), "", false, nil).Router()
	merchant, err := tokens.Issue("acc_1", "m@shop.com", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ method, path string }{
		{"POST", "/v2/admin/tenants/tnt_1/invoices"},
		{"GET", "/v2/admin/tenants/tnt_1/invoices"},
		{"POST", "/v2/admin/invoices/inv_1/pay"},
		{"POST", "/v2/admin/invoices/inv_1/apply"},
		{"POST", "/v2/admin/invoices/inv_1/cancel"},
	} {
		for _, tc := range []struct {
			name, bearer string
			want         int
		}{{"no token", "", 401}, {"merchant", merchant, 403}} {
			req := httptest.NewRequest(route.method, route.path, strings.NewReader(`{}`))
			if tc.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("%s %s, %s: status = %d, want %d", route.method, route.path, tc.name, rec.Code, tc.want)
			}
		}
	}
}

func TestInvoiceHandlers_InvalidBody400WithoutService(t *testing.T) {
	for _, body := range []string{`not json`, `{"lines":[{"code":"extra_pc","qty":1.5}]}`, `{"lines":[{"code":"extra_pc","qty":1,"unit_amount":1}]}`} {
		rec := httptest.NewRecorder()
		(&Server{}).handleAdminIssueInvoice(rec, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if rec.Code != 400 {
			t.Errorf("issue %q: status = %d, want 400", body, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	(&Server{}).handleAdminCancelInvoice(rec, httptest.NewRequest("POST", "/", strings.NewReader(`not json`)))
	if rec.Code != 400 {
		t.Errorf("cancel: status = %d, want 400", rec.Code)
	}
}

func TestWriteInvoiceError(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{fmt.Errorf("%w: why", billing.ErrInvalidLine), 400, "invalid_line"},
		{billing.ErrNoPrice, 409, "no_price"},
		{billing.ErrNoCompany, 409, "no_company"},
		{billing.ErrNotMigrated, 409, "not_migrated"},
		{billing.ErrBranchesChanged, 409, "branches_changed"},
		{billing.ErrInvoiceNotPending, 409, "invoice_not_pending"},
		{billing.ErrInvoiceNotPaid, 409, "invoice_not_paid"},
		{billing.ErrNotFound, 404, ""},
		{errors.New("boom"), 500, ""},
	} {
		rec := httptest.NewRecorder()
		writeInvoiceError(rec, tc.err)
		if rec.Code != tc.status || (tc.code != "" && !strings.Contains(rec.Body.String(), `"code":"`+tc.code+`"`)) {
			t.Errorf("%v: %d %s, want %d %s", tc.err, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
}
