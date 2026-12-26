// Package httpapi wires the HTTP transport: router, middleware and handlers.
package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/aribpos/license-api/internal/admin"
	"github.com/aribpos/license-api/internal/auth"
	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/device"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/hq"
	"github.com/aribpos/license-api/internal/rollout"
	"github.com/aribpos/license-api/internal/tenant"
	"github.com/aribpos/license-api/pkg/licensetoken"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
)

// Server bundles the dependencies the HTTP handlers need.
type Server struct {
	auth      *auth.Service
	device    *device.Service
	admin     *admin.Service
	tenant    *tenant.Service
	billing   *billing.Service
	catalog   *catalog.Service     // set by UseCatalog
	retention *billing.Retention   // set by UseRetention
	devices   *entitlement.Devices // set by UseDevices
	grants    *entitlement.Admin   // set by UseEntitlementAdmin
	rollout   *rollout.Service
	hq        *hq.Service
	events    *hq.EventBus // in-memory: single API instance (see hq.EventBus)
	log       *slog.Logger
	store     scopeResolver // console-RBAC scope resolution only (T104); every other handler goes through a *Service

	corsOrigins []string
	otpLimiter  *keyedLimiter

	updatesDir    string
	updatesAuth   bool
	tokenVerifier *licensetoken.Signer
}

// New builds an HTTP Server. corsOrigins are the browser origins (admin
// dashboard) allowed to call the API; nil disables CORS. updatesDir is the
// root of the Velopack update feed served at /updates/*; empty disables it.
// updatesAuth turns on the feed entitlement gate, verifying license tokens
// with tokenVerifier (the same RSA keypair that signs them).
func New(authSvc *auth.Service, deviceSvc *device.Service, adminSvc *admin.Service, tenantSvc *tenant.Service, billingSvc *billing.Service, rolloutSvc *rollout.Service, hqSvc *hq.Service, store scopeResolver, corsOrigins []string, log *slog.Logger, updatesDir string, updatesAuth bool, tokenVerifier *licensetoken.Signer) *Server {
	return &Server{
		auth:          authSvc,
		device:        deviceSvc,
		admin:         adminSvc,
		tenant:        tenantSvc,
		billing:       billingSvc,
		rollout:       rolloutSvc,
		hq:            hqSvc,
		events:        hq.NewEventBus(),
		log:           log,
		store:         store,
		corsOrigins:   corsOrigins,
		otpLimiter:    newKeyedLimiter(rateEvery(time.Minute), 3),
		updatesDir:    updatesDir,
		updatesAuth:   updatesAuth,
		tokenVerifier: tokenVerifier,
	}
}

// UseCatalog sets the price catalogue behind /v2/admin/catalog. Call it before
// serving requests.
func (s *Server) UseCatalog(c *catalog.Service) { s.catalog = c }

// UseRetention sets the service behind the central data of clients whose cloud
// ended. Call it before serving requests.
func (s *Server) UseRetention(r *billing.Retention) { s.retention = r }

// UseEntitlementAdmin sets the service behind the admin's changes to an
// entitlement. Call it before serving requests.
func (s *Server) UseEntitlementAdmin(a *entitlement.Admin) { s.grants = a }

// Router returns the configured chi router.
func (s *Server) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(requestLogger(s.log))
	if len(s.corsOrigins) > 0 {
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins:   s.corsOrigins,
			AllowedMethods:   []string{"GET", "POST", "PATCH", "OPTIONS"},
			AllowedHeaders:   []string{"Authorization", "Content-Type"},
			AllowCredentials: false,
			MaxAge:           300,
		}))
	}
	// Velopack update feed. Outside the API timeout group: package downloads
	// are ~75 MB and must not be cut off after 30s on slow POS connections.
	r.Group(func(r chi.Router) {
		r.Get("/updates/*", s.handleUpdates)
		r.Head("/updates/*", s.handleUpdates)
	})

	// SSE event stream. Outside the API timeout group like /updates/*: the
	// stream lives for the console tab's lifetime (heartbeats keep it open).
	r.Get("/v1/tenants/{id}/events", s.handleTenantEvents)

	// Everything below (the API proper) keeps the 30s timeout; chi forbids
	// r.Use after routes are registered, so it's applied per-registration.
	apiTimeout := middleware.Timeout(30 * time.Second)

	r.With(apiTimeout).Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r.With(apiTimeout).Get("/v1/sync-public-key", func(w http.ResponseWriter, _ *http.Request) {
		pemStr, err := s.tenant.SyncPublicKeyPEM()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "key unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		_, _ = w.Write([]byte(pemStr))
	})

	r.With(apiTimeout).Route("/v1", func(r chi.Router) {
		// --- Public auth ---
		r.Route("/auth", func(r chi.Router) {
			r.With(s.rateLimitOTP).Post("/email/start", s.handleEmailStart)
			r.Post("/email/verify", s.handleEmailVerify)
			r.Post("/exchange", s.handleExchange)
			r.Post("/refresh", s.handleRefresh)
			r.Post("/logout", s.handleLogout)
			r.Get("/{provider}/start", s.handleOAuthStart)
			r.Get("/{provider}/callback", s.handleOAuthCallback)
		})

		// --- Internal (gateway → control plane): authorised by the client's
		//     forwarded sync token, not an account session. Serves a tenant's
		//     company+branches so the gateway can seed central FK anchors
		//     (E5/D18). ---
		r.Get("/internal/tenant-registry", s.handleInternalTenantRegistry)
		r.Post("/internal/sync-completed", s.handleInternalSyncCompleted)

		// --- Authenticated client ---
		r.Group(func(r chi.Router) {
			r.Use(s.requireAuth)
			r.Get("/me", s.handleMe)
			r.Post("/devices/bind", s.handleBind)
			r.Post("/devices/validate", s.handleValidate)
			r.Post("/devices/release", s.handleRelease)

			// Multi-tenant registry.
			r.Route("/tenants", func(r chi.Router) {
				r.Post("/", s.handleTenantCreate)
				r.Get("/", s.handleTenantList)
				r.Route("/{id}", func(r chi.Router) {
					r.Use(s.requirePerm)
					r.Get("/", s.handleTenantBundle)
					r.Put("/company", s.handleTenantSetCompany)
					r.Post("/branches", s.handleBranchAdd)
					r.Patch("/branches/{branchId}", s.handleBranchUpdate)
					r.Post("/branches/{branchId}/bind", s.handleBranchBind)
					r.Post("/devices/{deviceId}/release", s.handleBranchDeviceRelease)
					r.Post("/sync-token", s.handleSyncToken)
					r.Get("/subscription", s.handleTenantSubscription)

					// Members (T14): who besides the owner can reach this
					// tenant's console. Invite/revoke are owner-only.
					r.Get("/members", s.handleMemberList)
					r.Post("/members", s.handleMemberInvite)
					r.Delete("/members/{memberId}", s.handleMemberRevoke)
					r.Patch("/members/{memberId}", s.handleMemberAssignRole)

					// Roles (console RBAC, spec-console-rbac T107): reads are
					// any member (the members table labels each row with its
					// role name), writes are owner-only.
					r.Get("/roles", s.handleRoleList)
					r.Post("/roles", s.handleRoleCreate)
					r.Put("/roles/{roleId}", s.handleRoleUpdate)
					r.Delete("/roles/{roleId}", s.handleRoleDelete)
					r.Get("/permissions", s.handleRolePermissions)

					// HQ reads: business data from the tenant's central DB,
					// proxied via the sync gateway (freshness-enveloped).
					r.Get("/hq/branch-activity", s.handleHqBranchActivity)
					r.Get("/hq/branches", s.handleHqBranches)
					r.Get("/hq/catalog/groups", s.handleHqCatalogGroups)
					r.Get("/hq/catalog/products", s.handleHqCatalogProducts)
					r.Get("/hq/catalog/products/{productId}", s.handleHqCatalogProduct)
					r.Put("/hq/catalog/products/{productId}/prices", s.handleHqCatalogProductPrices)
					r.Post("/hq/catalog/products", s.handleHqCatalogProductCreate)
					r.Get("/hq/catalog/products/{productId}/movements", s.handleHqProductMovements)
					r.Get("/hq/inventory/branches", s.handleHqInventoryBranches)
					r.Get("/hq/inventory/products", s.handleHqInventoryProducts)
					r.Get("/hq/inventory/attention", s.handleHqInventoryAttention)
					r.Get("/hq/conflicts", s.handleHqConflicts)
					r.Post("/hq/conflicts/ack", s.handleHqConflictsAck)
					r.Get("/hq/reports/sales", s.handleHqReportSales)
					r.Get("/hq/reports/products", s.handleHqReportProducts)
					r.Get("/hq/reports/branches", s.handleHqReportBranches)
					r.Get("/hq/reports/staff", s.handleHqReportStaff)
					r.Get("/hq/reports/shifts", s.handleHqReportShifts)
					r.Get("/hq/reports/shifts/{shiftId}", s.handleHqReportShiftDetail)
					r.Get("/hq/reports/shifts/{shiftId}/transactions", s.handleHqReportShiftTransactions)
					r.Get("/hq/reports/shifts/{shiftId}/invoices/{invoiceId}", s.handleHqReportShiftInvoice)
					r.Get("/hq/customer-groups", s.handleHqCustomerGroups)
					r.Get("/hq/customers", s.handleHqCustomers)
					r.Post("/hq/customers", s.handleHqCustomerCreate)
					r.Put("/hq/customers/bulk", s.handleHqCustomersBulkUpdate)
					r.Get("/hq/customers/export", s.handleHqCustomersExport)
					r.Post("/hq/customers/import", s.handleHqCustomersImport)
					r.Get("/hq/customers/insights", s.handleHqCustomerInsights)
					r.Get("/hq/customers/{customerId}", s.handleHqCustomerDetail)
					r.Put("/hq/customers/{customerId}", s.handleHqCustomerUpdate)
					r.Get("/hq/customers/{customerId}/purchases", s.handleHqCustomerPurchases)
					r.Get("/hq/customers/{customerId}/ledger", s.handleHqCustomerLedger)
					// Suppliers (slice 8): same route shape as Customers above, one
					// prefix over. /hq/customer-groups is reused for suppliers too —
					// groups aren't type-scoped in the schema, no /hq/supplier-groups.
					r.Get("/hq/suppliers", s.handleHqSuppliers)
					r.Post("/hq/suppliers", s.handleHqSupplierCreate)
					r.Put("/hq/suppliers/bulk", s.handleHqSuppliersBulkUpdate)
					r.Get("/hq/suppliers/export", s.handleHqSuppliersExport)
					r.Post("/hq/suppliers/import", s.handleHqSuppliersImport)
					r.Get("/hq/suppliers/insights", s.handleHqSupplierInsights)
					r.Get("/hq/suppliers/{supplierId}", s.handleHqSupplierDetail)
					r.Put("/hq/suppliers/{supplierId}", s.handleHqSupplierUpdate)
					r.Get("/hq/suppliers/{supplierId}/purchases", s.handleHqSupplierPurchases)
					r.Get("/hq/suppliers/{supplierId}/ledger", s.handleHqSupplierLedger)

					// Orders (T19): the six HQ order endpoints (T16 create, T17
					// availability, T18 list/detail/cancel/transfer).
					// /hq/orders/availability is listed ahead of
					// /hq/orders/{orderId} for readability, matching
					// /hq/customers/insights above it — chi already prefers a
					// literal segment over a param at the same depth.
					r.Get("/hq/orders", s.handleHqOrders)
					r.Post("/hq/orders", s.handleHqOrderCreate)
					r.Get("/hq/orders/availability", s.handleHqOrderAvailability)
					// T3b (plan OQ1): a delivery-fee preview, same literal-segment-
					// ahead-of-{orderId} placement as availability above.
					r.Get("/hq/orders/delivery-fee", s.handleHqDeliveryFeePreview)
					r.Get("/hq/orders/{orderId}", s.handleHqOrderDetail)
					r.Post("/hq/orders/{orderId}/cancel", s.handleHqOrderCancel)
					r.Post("/hq/orders/{orderId}/transfer", s.handleHqOrderTransfer)

					// Promotions (T135). /performance sits a segment deeper
					// than {promotionId}, so there is nothing for it to
					// shadow; it is a 501 placeholder until T151.
					r.Get("/hq/promotions", s.handleHqPromotions)
					r.Post("/hq/promotions", s.handleHqPromotionCreate)
					r.Get("/hq/promotions/{promotionId}", s.handleHqPromotionDetail)
					r.Put("/hq/promotions/{promotionId}", s.handleHqPromotionUpdate)
					r.Delete("/hq/promotions/{promotionId}", s.handleHqPromotionDelete)
					r.Get("/hq/promotions/{promotionId}/performance", s.handleHqPromotionPerformance)

					// Branch staff (AribOne POS users) and POS roles.
					r.Get("/hq/staff", s.handleHqStaff)
					r.Post("/hq/staff", s.handleHqStaffCreate)
					r.Get("/hq/staff/{staffId}", s.handleHqStaffDetail)
					r.Put("/hq/staff/{staffId}", s.handleHqStaffUpdate)
					r.Post("/hq/staff/{staffId}/clear-lockout", s.handleHqStaffClearLockout)
					r.Get("/hq/pos-roles", s.handleHqPosRoles)
					r.Post("/hq/pos-roles", s.handleHqPosRoleCreate)
					r.Put("/hq/pos-roles/{roleId}", s.handleHqPosRoleUpdate)
					r.Delete("/hq/pos-roles/{roleId}", s.handleHqPosRoleDelete)
				})
			})
		})

		// --- Admin ---
		r.Route("/admin", func(r chi.Router) {
			r.Use(s.requireAuth)
			r.Use(s.requireAdmin)
			r.Get("/stats", s.handleAdminStats)
			r.Get("/clients", s.handleAdminSearchClients)
			r.Post("/clients", s.handleAdminCreateClient)
			r.Get("/clients/{id}", s.handleAdminGetClient)
			r.Patch("/clients/{id}", s.handleAdminUpdateClient)
			r.Get("/modules", s.handleAdminListModules)
			r.Post("/licenses", s.handleAdminAssignLicenses)
			r.Post("/licenses/{id}/modules", s.handleAdminUpdateLicenseModules)
			r.Post("/licenses/{id}/status", s.handleAdminLicenseStatus)
			r.Post("/licenses/{id}/sign-offline", s.handleAdminSignOffline)
			r.Post("/licenses/{id}/extend-updates", s.handleAdminExtendUpdates)
			r.Post("/devices/{id}/release", s.handleAdminForceRelease)
			r.Get("/audit", s.handleAdminAudit)

			// Multi-tenant registry (subscription & billing levers).
			r.Post("/tenants/{id}/provision-sync", s.handleAdminProvisionSync)
			r.Delete("/tenants/{id}", s.handleAdminDeleteTenant)
			// Repair lever: drop the central DB only — the tenant, its
			// branches and its seats survive, and the gateway rebuilds the
			// DB from scratch on the next sync.
			r.Post("/tenants/{id}/drop-db", s.handleAdminDropTenantDB)
			r.Post("/branches/{id}/seats", s.handleAdminBranchSeats)

			// Bills (Phase 10 billing): amount + period recorded against a
			// tenant; a paid bill auto-provisions sync if not already.
			r.Post("/tenants/{id}/bills", s.handleAdminCreateBill)
			r.Get("/tenants/{id}/bills", s.handleAdminListBills)
			r.Post("/bills/{id}/void", s.handleAdminVoidBill)

			// Fleet schema rollout (E3): migrate sync tenant DBs to the
			// gateway's version; report mixed-version state.
			r.Post("/rollout", s.handleAdminRollout)
			r.Get("/schema-report", s.handleAdminSchemaReport)
		})
	})

	// License redesign (tasks/spec-license-redesign.md).
	r.With(apiTimeout).Route("/v2", func(r chi.Router) {
		// Desktop. Activating takes a signed-in user.
		r.With(s.requireAuth).Post("/activate", s.handleV2Activate)
		// These two carry the PC's lease instead of a session.
		r.Post("/lease", s.handleV2Lease)
		r.Post("/release", s.handleV2Release)

		// Console. The tenant is in the path, as in /v1: an account can be a
		// member of several.
		r.Route("/tenants/{id}", func(r chi.Router) {
			r.Use(s.requireAuth)
			r.Use(s.requirePerm)
			r.Get("/entitlement", s.handleEntitlement)
			r.Get("/devices", s.handleEntitlementDevices)
			r.Group(func(r chi.Router) {
				r.Use(s.requireAllBranches)
				r.Get("/invoices", s.handleInvoices)
				r.Get("/catalog", s.handleOrderable)
				r.Post("/orders/preview", s.handlePreviewOrder)
				r.Post("/orders", s.handlePlaceOrder)
				r.Post("/trial-cloud", s.handleStartTrialCloud)
			})
		})

		r.Route("/admin", func(r chi.Router) {
			r.Use(s.requireAuth)
			r.Use(s.requireAdmin)
			r.Get("/catalog", s.handleAdminListCatalog)
			r.Patch("/catalog/{code}", s.handleAdminSetCatalogPrice)

			// Central data of clients whose cloud ended.
			r.Get("/cloud-data", s.handleAdminLapsedCloudData)
			r.Post("/tenants/{id}/cloud-data/delete", s.handleAdminDeleteCloudData)

			// Changes to an entitlement outside of invoices. Each needs a
			// reason, writes an audit record and answers like the GET.
			r.Get("/tenants/{id}/entitlement", s.handleAdminEntitlement)
			r.Post("/tenants/{id}/slots", s.handleAdminSetSlots)
			r.Post("/tenants/{id}/slots/move", s.handleAdminMoveSlot)
			r.Post("/tenants/{id}/modules", s.handleAdminSetModules)
			r.Post("/tenants/{id}/trial/extend", s.handleAdminExtendTrial)
			r.Post("/tenants/{id}/trial/reset", s.handleAdminResetTrial)
			r.Post("/tenants/{id}/grant", s.handleAdminGrantVersion)
			r.Post("/tenants/{id}/devices/{deviceId}/release", s.handleAdminReleaseDevice)
			r.Get("/releases", s.handleAdminReleases)

			// Invoices: issued pending; paying one grows the entitlement.
			r.Post("/tenants/{id}/invoices/preview", s.handleAdminPreviewInvoice)
			r.Post("/tenants/{id}/invoices", s.handleAdminIssueInvoice)
			r.Get("/tenants/{id}/invoices", s.handleAdminListInvoices)
			r.Post("/invoices/{id}/pay", s.handleAdminPayInvoice)
			r.Post("/invoices/{id}/apply", s.handleAdminApplyInvoice)
			r.Post("/invoices/{id}/cancel", s.handleAdminCancelInvoice)
		})
	})
	return r
}

// --- response helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decode(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
