package httpapi

import (
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aribpos/license-api/internal/auth"
	"github.com/aribpos/license-api/internal/catalog"
)

func TestAdminCatalogRoutes_AdminOnly(t *testing.T) {
	tokens := auth.NewTokenManager([]byte("test-secret"), time.Hour, time.Hour)
	srv := New(auth.NewService(auth.Deps{Tokens: tokens}), nil, nil, nil, nil, nil, nil, nil, nil,
		slog.New(slog.DiscardHandler), "", false, nil).Router()
	merchant, err := tokens.Issue("acc_1", "m@shop.com", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ method, path string }{
		{"GET", "/v2/admin/catalog"},
		{"PATCH", "/v2/admin/catalog/base_package"},
	} {
		for _, tc := range []struct {
			name, bearer string
			want         int
		}{{"no token", "", 401}, {"merchant", merchant, 403}} {
			req := httptest.NewRequest(route.method, route.path, strings.NewReader(`{"amount":1}`))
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

func TestHandleAdminSetCatalogPrice_InvalidBody400WithoutService(t *testing.T) {
	for _, body := range []string{`not json`, `{"amount":4000.5}`, `{"amount":100,"currency":"USD"}`} {
		req := httptest.NewRequest("PATCH", "/v2/admin/catalog/base_package", strings.NewReader(body))
		rec := httptest.NewRecorder()
		(&Server{}).handleAdminSetCatalogPrice(rec, req)
		if rec.Code != 400 {
			t.Errorf("body %q: status = %d, want 400", body, rec.Code)
		}
	}
}

func TestWriteCatalogError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{catalog.ErrInvalidAmount, 400},
		{catalog.ErrNotFound, 404},
		{errors.New("boom"), 500},
	} {
		rec := httptest.NewRecorder()
		writeCatalogError(rec, tc.err)
		if rec.Code != tc.want {
			t.Errorf("%v: status = %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}
