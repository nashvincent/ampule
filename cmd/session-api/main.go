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

	"github.com/ampule-project/ampule/internal/controlplane"
	"github.com/ampule-project/ampule/internal/modelaccess"
	"github.com/ampule-project/ampule/internal/store/postgres"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	databaseURL := envOr("DATABASE_URL", "postgres://ampule:ampule@127.0.0.1:5432/ampule?sslmode=disable")
	store, err := connectStore(ctx, databaseURL, logger)
	if err != nil {
		logger.Error("database unavailable", "error", err)
		os.Exit(1)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		logger.Error("database migration failed", "error", err)
		os.Exit(1)
	}
	modelRoutesPath := envOr("AMPULE_MODEL_ROUTES_PATH", "/etc/ampule/model-routes/routes.json")
	modelRoutes, err := modelaccess.Load(modelRoutesPath)
	if err != nil {
		logger.Error("model-route catalog unavailable", "error", err, "path", modelRoutesPath)
		os.Exit(1)
	}
	for _, harness := range []string{"pi", "claude-code"} {
		binding, err := modelRoutes.Resolve(harness, "")
		if err != nil {
			logger.Error("default model route unavailable", "error", err, "harness", harness)
			os.Exit(1)
		}
		if err := store.BackfillLegacyModelBinding(ctx, harness, binding); err != nil {
			logger.Error("legacy session model binding failed", "error", err, "harness", harness)
			os.Exit(1)
		}
	}

	control := controlplane.New(store, logger, modelRoutes)
	go control.RunScheduler(ctx)
	server := &http.Server{
		Addr:              envOr("HTTP_ADDR", ":8080"),
		Handler:           control.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       70 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	logger.Info("Ampule session API listening", "address", server.Addr, "milestone", "local-mvp")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("session API stopped", "error", err)
		os.Exit(1)
	}
}

func connectStore(ctx context.Context, databaseURL string, logger *slog.Logger) (*postgres.Store, error) {
	deadline := time.Now().Add(60 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		store, err := postgres.Open(ctx, databaseURL)
		if err == nil {
			return store, nil
		}
		lastErr = err
		logger.Info("waiting for PostgreSQL", "error", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, lastErr
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
