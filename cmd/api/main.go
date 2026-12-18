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

	"github.com/google/uuid"
	analyticsapp "github.com/odiseo0/magatzem-api/internal/analytics/application"
	analyticshttp "github.com/odiseo0/magatzem-api/internal/analytics/http"
	analyticsrepo "github.com/odiseo0/magatzem-api/internal/analytics/repository"
	"github.com/odiseo0/magatzem-api/internal/audit/repository"
	"github.com/odiseo0/magatzem-api/internal/auth/application"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	authhttp "github.com/odiseo0/magatzem-api/internal/auth/http"
	authoidc "github.com/odiseo0/magatzem-api/internal/auth/oidc"
	authrepo "github.com/odiseo0/magatzem-api/internal/auth/repository"
	exportsapp "github.com/odiseo0/magatzem-api/internal/exports/application"
	exportshttp "github.com/odiseo0/magatzem-api/internal/exports/http"
	exportsrepo "github.com/odiseo0/magatzem-api/internal/exports/repository"
	importsapp "github.com/odiseo0/magatzem-api/internal/imports/application"
	importshttp "github.com/odiseo0/magatzem-api/internal/imports/http"
	importsrepo "github.com/odiseo0/magatzem-api/internal/imports/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invdomain "github.com/odiseo0/magatzem-api/internal/inventory/domain"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	mediaapp "github.com/odiseo0/magatzem-api/internal/media/application"
	mediadomain "github.com/odiseo0/magatzem-api/internal/media/domain"
	mediahttp "github.com/odiseo0/magatzem-api/internal/media/http"
	mediarepo "github.com/odiseo0/magatzem-api/internal/media/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
	"github.com/odiseo0/magatzem-api/internal/platform/pdf"
	"github.com/odiseo0/magatzem-api/internal/platform/storage"
	rfidapp "github.com/odiseo0/magatzem-api/internal/rfid/application"
	rfidhttp "github.com/odiseo0/magatzem-api/internal/rfid/http"
	rfidrepo "github.com/odiseo0/magatzem-api/internal/rfid/repository"
	syncapp "github.com/odiseo0/magatzem-api/internal/sync/application"
	synchttp "github.com/odiseo0/magatzem-api/internal/sync/http"
	syncrepo "github.com/odiseo0/magatzem-api/internal/sync/repository"
	wsapp "github.com/odiseo0/magatzem-api/internal/workspaces/application"
	wshttp "github.com/odiseo0/magatzem-api/internal/workspaces/http"
	wsrepo "github.com/odiseo0/magatzem-api/internal/workspaces/repository"
)

func main() {
	bootLogger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load()
	if err != nil {
		bootLogger.Error("load config", slog.String("error", err.Error()))
		os.Exit(1)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))

	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 15*time.Second)
	pool, err := db.NewPool(startupCtx, cfg.DatabaseURL, cfg.DBMaxConns, cfg.DBMinConns)
	cancelStartup()
	if err != nil {
		logger.Error("connect database", slog.String("error", err.Error()))
		os.Exit(1)
	}
	defer pool.Close()

	oidcVerifier, err := authoidc.NewVerifier(authoidc.Config{
		IssuerURL:   cfg.AuthentikIssuerURL,
		Audience:    cfg.AuthentikAudience,
		JWKSURL:     cfg.AuthentikJWKSURL,
		UserInfoURL: cfg.AuthentikUserInfoURL,
		CacheTTL:    cfg.AuthentikJWKSCacheTTL,
		ClockSkew:   cfg.AuthentikClockSkew,
		HTTPTimeout: cfg.AuthentikHTTPTimeout,
	})
	if err != nil {
		logger.Error("configure authentik oidc verifier", slog.String("error", err.Error()))
		os.Exit(1)
	}

	authRepo := authrepo.NewPostgresRepository()
	authSvc := application.NewService(pool, authRepo, oidcVerifier, authdomain.AuthPublicConfig{
		Provider:  "authentik",
		IssuerURL: cfg.AuthentikIssuerURL,
		Audience:  cfg.AuthentikAudience,
		ClientID:  cfg.AuthentikClientID,
	})
	auditRepo := repository.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)

	var objectStore storage.ObjectStore
	if cfg.Garage.Enabled {
		garageClient, err := storage.NewGarageClient(storage.GarageConfig{
			Endpoint:        cfg.Garage.Endpoint,
			Region:          cfg.Garage.Region,
			AccessKeyID:     cfg.Garage.AccessKeyID,
			SecretAccessKey: cfg.Garage.SecretAccessKey,
			UsePathStyle:    cfg.Garage.UsePathStyle,
		})
		if err != nil {
			logger.Error("configure garage s3 client", slog.String("error", err.Error()))
			os.Exit(1)
		}
		objectStore = garageClient
	}
	mediaSvc := mediaapp.NewService(pool, mediarepo.NewPostgresRepository(), auditRepo, wsSvc, objectStore, mediaapp.Config{
		Bucket:      cfg.Garage.Bucket,
		UploadTTL:   cfg.Garage.PresignUploadTTL,
		DownloadTTL: cfg.Garage.PresignDownloadTTL,
	})
	mediaValidator := mediaReadyAdapter{svc: mediaSvc}

	inventoryRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, inventoryRepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, inventoryRepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, inventoryRepo, auditRepo, wsSvc)
	itemSvc.WithMediaValidator(mediaValidator)
	movSvc := invapp.NewMovementService(pool, inventoryRepo, auditRepo, wsSvc)
	alertTplSvc := invapp.NewAlertTemplateService(pool, inventoryRepo, auditRepo, wsSvc)
	incSvc := invapp.NewIncidentService(pool, inventoryRepo, auditRepo, wsSvc)
	incSvc.WithMediaValidator(mediaValidator)
	ccSvc := invapp.NewCycleCountService(pool, inventoryRepo, movSvc, auditRepo, wsSvc)
	restockSvc := invapp.NewRestockService(pool, inventoryRepo, movSvc, incSvc, auditRepo, wsSvc)
	rfidRepo := rfidrepo.NewPostgresRepository()
	rfidSvc := rfidapp.NewService(pool, rfidRepo, auditRepo, wsSvc)
	rfidScanSvc := rfidapp.NewScanService(pool, rfidRepo, movSvc, incSvc, auditRepo, wsSvc)
	analyticsSvc := analyticsapp.NewService(pool, analyticsrepo.NewPostgresRepository(), wsSvc)
	var pdfRenderer pdf.PDFRenderer
	if cfg.Gotenberg.Enabled {
		gotenbergClient, err := pdf.NewGotenbergClient(pdf.GotenbergConfig{
			URL:               cfg.Gotenberg.URL,
			Timeout:           cfg.Gotenberg.Timeout,
			MaxConcurrency:    cfg.Gotenberg.MaxConcurrency,
			BasicAuthUser:     cfg.Gotenberg.BasicAuthUser,
			BasicAuthPassword: cfg.Gotenberg.BasicAuthPassword,
		})
		if err != nil {
			logger.Error("configure gotenberg pdf client", slog.String("error", err.Error()))
			os.Exit(1)
		}
		pdfRenderer = gotenbergClient
	}
	exportsSvc, err := exportsapp.NewService(pool, exportsrepo.NewPostgresRepository(), auditRepo, wsSvc, mediaSvc, analyticsSvc, pdfRenderer)
	if err != nil {
		logger.Error("initialize exports service", slog.String("error", err.Error()))
		os.Exit(1)
	}
	importsSvc := importsapp.NewService(pool, importsrepo.NewPostgresRepository(), auditRepo, wsSvc, mediaSvc, locSvc, supSvc, itemSvc, movSvc, rfidSvc)
	syncRepo := syncrepo.NewPostgresRepository()
	syncReadSvc := syncapp.NewReadService(pool, syncRepo, wsSvc)
	syncOpsSvc := syncapp.NewOperationsService(pool, syncRepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)
	syncOpsSvc.WithPhase2Mutators(alertTplSvc, ccSvc, incSvc, restockSvc, rfidSvc)
	syncConflictSvc := syncapp.NewConflictService(pool, syncRepo, auditRepo, wsSvc)
	authMw := httputil.Auth(authSvc, logger)

	// Go 1.22+ method-prefixed routing via standard library ServeMux.
	// Source: https://pkg.go.dev/net/http#ServeMux
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(pingCtx); err != nil {
			httputil.WriteError(w, r, http.StatusServiceUnavailable, httputil.CodeInternalError, "Database health check failed.", nil)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	authhttp.NewHandler(authSvc, authMw, logger).RegisterRoutes(mux)
	wshttp.NewHandler(wsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	mediahttp.NewHandler(mediaSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewLocationHandler(locSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewSupplierHandler(supSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewItemHandler(itemSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewMovementHandler(movSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewAlertTemplateHandler(alertTplSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewIncidentHandler(incSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewCycleCountHandler(ccSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewRestockHandler(restockSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	rfidhttp.NewHandler(rfidSvc, rfidScanSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	analyticshttp.NewHandler(analyticsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	exportshttp.NewHandler(exportsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	importshttp.NewHandler(importsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	exportsSvc.StartWorker(sigCtx, 2, logger)
	importsSvc.StartWorker(sigCtx, 2, logger)

	synchttp.NewHandler(syncReadSvc, syncOpsSvc, authMw, wsSvc, logger).
		WithConflictService(syncConflictSvc).
		WithShutdownSignal(sigCtx.Done()).
		RegisterRoutes(mux)

	handler := httputil.Chain(
		mux,
		httputil.RequestID,
		httputil.StructuredLogger(logger),
		httputil.RecoverPanic(logger),
	)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           handler,
		ReadHeaderTimeout: cfg.HTTPReadHeaderTimeout,
		ReadTimeout:       cfg.HTTPReadTimeout,
		WriteTimeout:      cfg.HTTPWriteTimeout,
		IdleTimeout:       cfg.HTTPIdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", slog.Any("config", cfg))
		errCh <- srv.ListenAndServe()
	}()

	select {
	case serveErr := <-errCh:
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Error("http server error", slog.String("error", serveErr.Error()))
			os.Exit(1)
		}
	case <-sigCtx.Done():
		logger.Info("shutdown signal received")
		// Source: https://pkg.go.dev/net/http#Server.Shutdown
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), cfg.HTTPShutdownTimeout)
		defer cancelShutdown()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", slog.String("error", err.Error()))
			os.Exit(1)
		}
		if serveErr := <-errCh; serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			logger.Error("http server stop error", slog.String("error", serveErr.Error()))
			os.Exit(1)
		}
		exportsSvc.WaitWorker()
		importsSvc.WaitWorker()
	}

	logger.Info("http server stopped")
}

type mediaReadyAdapter struct {
	svc *mediaapp.Service
}

func (a mediaReadyAdapter) EnsureReadyMediaWithPurposesTx(ctx context.Context, tx db.DBTX, workspaceID, mediaID uuid.UUID, purposes ...string) error {
	mediaPurposes := make([]mediadomain.Purpose, len(purposes))
	for i, p := range purposes {
		mediaPurposes[i] = mediadomain.Purpose(p)
	}
	err := a.svc.EnsureReadyMediaWithPurposesTx(ctx, tx, workspaceID, mediaID, mediaPurposes...)
	if errors.Is(err, mediadomain.ErrMediaNotConfirmed) {
		return invdomain.ErrMediaNotConfirmed
	}
	return err
}
