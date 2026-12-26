// Command api runs the Arib license management HTTP server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aribpos/license-api/internal/admin"
	"github.com/aribpos/license-api/internal/auth"
	"github.com/aribpos/license-api/internal/billing"
	"github.com/aribpos/license-api/internal/catalog"
	"github.com/aribpos/license-api/internal/config"
	"github.com/aribpos/license-api/internal/device"
	"github.com/aribpos/license-api/internal/entitlement"
	"github.com/aribpos/license-api/internal/hq"
	"github.com/aribpos/license-api/internal/httpapi"
	"github.com/aribpos/license-api/internal/license"
	"github.com/aribpos/license-api/internal/mail"
	"github.com/aribpos/license-api/internal/model"
	"github.com/aribpos/license-api/internal/rollout"
	mongostore "github.com/aribpos/license-api/internal/store/mongo"
	"github.com/aribpos/license-api/internal/tenant"
	"github.com/aribpos/license-api/internal/updates"
	"github.com/aribpos/license-api/pkg/licensetoken"
	"github.com/joho/godotenv"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// Load .env for local development (ignored if absent).
	_ = godotenv.Load()

	cfg, err := config.Load()
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(1)
	}

	signer, err := licensetoken.NewSigner(cfg.PrivateKeyXML)
	if err != nil {
		log.Error("load signing key", "err", err)
		os.Exit(1)
	}

	ctx := context.Background()
	store, err := mongostore.Connect(ctx, cfg.MongoURI, cfg.MongoDB)
	if err != nil {
		log.Error("mongo connect", "err", err)
		os.Exit(1)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = store.Close(shutdownCtx)
	}()
	if err := store.EnsureIndexes(ctx); err != nil {
		log.Error("ensure indexes", "err", err)
		os.Exit(1)
	}

	// --- services ---
	licenseSvc := license.New(store, signer, license.Clocks{
		RevalidateAfter: cfg.RevalidateAfter,
		HardExpireAfter: cfg.HardExpireAfter,
		TrialDuration:   cfg.TrialDuration,
		UpdatesWindow:   cfg.UpdatesWindow,
	})
	releases := updates.NewResolver(cfg.UpdatesDir)
	deviceSvc := device.New(store, licenseSvc, device.CooldownPolicy{
		MinInterval: cfg.ReleaseCooldown,
		MaxPerMonth: cfg.ReleaseMaxPerMonth,
	}, releases)
	adminSvc := admin.New(store, licenseSvc)
	syncKey, err := licensetoken.ParsePrivateKeyXML(cfg.PrivateKeyXML)
	if err != nil {
		log.Error("parse sync signing key", "err", err)
		os.Exit(1)
	}

	// Seed the configured shards into Mongo so the shard registry is authoritative
	// at runtime. Existing shards are updated in place; new ones are inserted.
	now := time.Now().UTC()
	for _, sc := range cfg.Shards {
		sh := &model.Shard{
			ID:         sc.ID,
			GatewayURL: sc.GatewayURL,
			Status:     model.ShardActive,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if err := store.UpsertShard(ctx, sh); err != nil {
			log.Error("upsert shard", "id", sc.ID, "err", err)
			os.Exit(1)
		}
	}

	mailer := mail.New(mail.Config{
		Host: cfg.SMTPHost, Port: cfg.SMTPPort,
		Username: cfg.SMTPUsername, Password: cfg.SMTPPassword, From: cfg.SMTPFrom,
	}, log)

	tenantSvc := tenant.New(store, syncKey, cfg.SyncTokenTTL, nil, mailer, log)
	signupTrials := auth.TrialProvisioner(licenseSvc)
	var registrar entitlement.Registrar
	if cfg.EntitlementsForNewTenants {
		tenantSvc.UseTrials(cfg.TrialDuration)
		registrar = tenantSvc
		signupTrials = nil // the trial starts with the tenant instead
	}
	devicesSvc := entitlement.NewDevices(store, signer, registrar)
	deviceSvc.UseEntitlements(devicesSvc)
	// T13: backfill owner TenantMember rows for tenants registered before the
	// membership model existed. Idempotent — cheap to run on every boot.
	if n, err := tenantSvc.BackfillOwnerMembers(ctx); err != nil {
		log.Error("backfill tenant owner members", "err", err)
		os.Exit(1)
	} else if n > 0 {
		log.Info("backfilled tenant owner members", "count", n)
	}
	// T14 fix: backfill HasBeenMember for accounts invited before that flag
	// existed. Idempotent — cheap to run on every boot.
	if n, err := tenantSvc.BackfillHasBeenMember(ctx); err != nil {
		log.Error("backfill has-been-member", "err", err)
		os.Exit(1)
	} else if n > 0 {
		log.Info("backfilled has-been-member", "count", n)
	}
	// T103: seed the default console-RBAC roles on every tenant and point
	// every pre-existing member row at «وصول كامل» so access is preserved,
	// not narrowed. Idempotent — cheap to run on every boot.
	if roles, members, err := store.BackfillRolesAndMembers(ctx); err != nil {
		log.Error("backfill roles and members", "err", err)
		os.Exit(1)
	} else if roles > 0 || members > 0 {
		log.Info("backfilled console roles", "roles_seeded", roles, "members_updated", members)
	}
	// License modules catalog: licenses issued before the catalog get every
	// module (their owners always had full access). Idempotent — cheap to
	// run on every boot.
	if n, err := store.BackfillCatalogModules(ctx); err != nil {
		log.Error("backfill catalog modules", "err", err)
		os.Exit(1)
	} else if n > 0 {
		log.Info("backfilled catalog modules", "count", n)
	}
	// Price list: adds items that are missing and never touches existing ones.
	catalogSvc := catalog.New(store)
	if n, err := catalogSvc.Seed(ctx); err != nil {
		log.Error("seed price catalogue", "err", err)
		os.Exit(1)
	} else if n > 0 {
		log.Info("seeded price catalogue", "count", n)
	}
	billingSvc := billing.New(store, tenantSvc)
	rolloutSvc := rollout.New(store, tenantSvc, nil)
	hqSvc := hq.New(store, tenantSvc, nil)

	tokenMgr := auth.NewTokenManager(cfg.JWTSecret, cfg.AccessTokenTTL, cfg.RefreshTokenTTL)
	oauth := auth.NewOAuth(cfg.PublicBaseURL, cfg.JWTSecret,
		cfg.GoogleClientID, cfg.GoogleClientSecret,
		cfg.FacebookClientID, cfg.FacebookClientSecret)

	authSvc := auth.NewService(auth.Deps{
		Store: store, Tokens: tokenMgr, OAuth: oauth, Mail: mailer,
		Trials: signupTrials, IsAdmin: cfg.IsAdmin,
		OTPTTL: cfg.OTPTTL, OTPMaxAttempts: cfg.OTPMaxAttempts,
	})

	srv := httpapi.New(authSvc, deviceSvc, adminSvc, tenantSvc, billingSvc, rolloutSvc, hqSvc, store, cfg.DashboardOrigins, log, cfg.UpdatesDir, cfg.UpdatesAuth, signer)
	srv.UseCatalog(catalogSvc)
	retention := billing.NewRetention(store, mailer, func(ctx context.Context, actor, tenantID string) error {
		_, err := tenantSvc.DropCentralDB(ctx, actor, tenantID)
		return err
	}, log)
	srv.UseRetention(retention)
	srv.UseDevices(devicesSvc)
	srv.UseEntitlementAdmin(entitlement.NewAdmin(store, cfg.TrialDuration, func(version string) bool {
		_, known := releases.Release(version)
		return known
	}))

	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// --- run with graceful shutdown ---
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr, "public", cfg.PublicBaseURL)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server", "err", err)
			os.Exit(1)
		}
	}()

	// Warnings about central data of clients whose cloud ended. This never
	// deletes anything: an admin does.
	warnCtx, stopWarning := context.WithCancel(ctx)
	defer stopWarning()
	go retention.Run(warnCtx, time.Hour)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown", "err", err)
	}
}
