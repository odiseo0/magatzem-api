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

	"github.com/odiseo0/magatzem-api/internal/audit/repository"
	"github.com/odiseo0/magatzem-api/internal/auth/application"
	authdomain "github.com/odiseo0/magatzem-api/internal/auth/domain"
	authhttp "github.com/odiseo0/magatzem-api/internal/auth/http"
	authoidc "github.com/odiseo0/magatzem-api/internal/auth/oidc"
	authrepo "github.com/odiseo0/magatzem-api/internal/auth/repository"
	invapp "github.com/odiseo0/magatzem-api/internal/inventory/application"
	invhttp "github.com/odiseo0/magatzem-api/internal/inventory/http"
	invrepo "github.com/odiseo0/magatzem-api/internal/inventory/repository"
	"github.com/odiseo0/magatzem-api/internal/platform/config"
	"github.com/odiseo0/magatzem-api/internal/platform/db"
	"github.com/odiseo0/magatzem-api/internal/platform/httputil"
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
	})
	auditRepo := repository.NewPostgresRepository()
	wsSvc := wsapp.NewService(pool, wsrepo.NewPostgresRepository(), auditRepo)
	inventoryRepo := invrepo.NewPostgresRepository()
	locSvc := invapp.NewLocationService(pool, inventoryRepo, auditRepo, wsSvc)
	supSvc := invapp.NewSupplierService(pool, inventoryRepo, auditRepo, wsSvc)
	itemSvc := invapp.NewItemService(pool, inventoryRepo, auditRepo, wsSvc)
	movSvc := invapp.NewMovementService(pool, inventoryRepo, auditRepo, wsSvc)
	syncRepo := syncrepo.NewPostgresRepository()
	syncReadSvc := syncapp.NewReadService(pool, syncRepo, wsSvc)
	syncOpsSvc := syncapp.NewOperationsService(pool, syncRepo, wsSvc, locSvc, supSvc, itemSvc, movSvc)
	authMw := httputil.Auth(authSvc, logger)

	// Go 1.22+ method-prefixed routing via standard library ServeMux.
	// Source: https://pkg.go.dev/net/http#ServeMux
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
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
	invhttp.NewLocationHandler(locSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewSupplierHandler(supSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewItemHandler(itemSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	invhttp.NewMovementHandler(movSvc, authMw, wsSvc, logger).RegisterRoutes(mux)
	synchttp.NewHandler(syncReadSvc, syncOpsSvc, authMw, wsSvc, logger).RegisterRoutes(mux)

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

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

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
	}

	logger.Info("http server stopped")
}
