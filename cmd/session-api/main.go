package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/ampule-project/ampule/internal/controlplane"
	"github.com/ampule-project/ampule/internal/modelaccess"
	"github.com/ampule-project/ampule/internal/nodeauth"
	"github.com/ampule-project/ampule/internal/operatorauth"
	"github.com/ampule-project/ampule/internal/store/postgres"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	databaseURL := envOr("DATABASE_URL", "postgres://ampule:ampule@127.0.0.1:5432/ampule?sslmode=disable")
	requireVerifyFullDatabaseTLS, err := strconv.ParseBool(envOr("AMPULE_DATABASE_REQUIRE_VERIFY_FULL", "false"))
	if err != nil {
		logger.Error("invalid database TLS requirement", "error", err)
		os.Exit(1)
	}
	if requireVerifyFullDatabaseTLS {
		if err := postgres.ValidateVerifyFullDatabaseURL(databaseURL, envOr("AMPULE_DATABASE_CA_PATH", "/etc/ampule/database-ca/ca.pem")); err != nil {
			logger.Error("database TLS configuration rejected", "error", err)
			os.Exit(1)
		}
	}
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

	nodeCredentialTTL, err := time.ParseDuration(envOr("AMPULE_NODE_CREDENTIAL_TTL", "5m"))
	if err != nil {
		logger.Error("invalid node credential TTL", "error", err)
		os.Exit(1)
	}
	var awsEnrollment *nodeauth.AWSEnrollment
	if fleetCatalogPath := os.Getenv("AMPULE_NODE_AWS_FLEET_CATALOG_PATH"); fleetCatalogPath != "" {
		catalog, err := nodeauth.LoadAWSFleetCatalog(fleetCatalogPath)
		if err != nil {
			logger.Error("AWS node fleet catalog unavailable", "error", err)
			os.Exit(1)
		}
		awsConfig, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			logger.Error("AWS control-plane identity unavailable", "error", err)
			os.Exit(1)
		}
		awsEnrollment, err = nodeauth.NewAWSEnrollment(
			store, catalog, nodeauth.NewAWSSTSProofVerifier(nil), nodeauth.NewAWSFleetSDKInspector(awsConfig),
		)
		if err != nil {
			logger.Error("AWS node enrollment unavailable", "error", err)
			os.Exit(1)
		}
	}
	nodeSecurity, err := nodeauth.Load(nodeauth.Config{
		SigningKeysPath:    envOr("AMPULE_NODE_SIGNING_KEYS_PATH", "/etc/ampule/node-auth/signing-keys.json"),
		CredentialTTL:      nodeCredentialTTL,
		LocalBootstrapPath: os.Getenv("AMPULE_NODE_BOOTSTRAP_SECRET_PATH"),
		AWSEnrollment:      awsEnrollment,
	})
	if err != nil {
		logger.Error("node authentication unavailable", "error", err)
		os.Exit(1)
	}
	var operatorCredential *operatorauth.Credential
	if operatorCredentialPath := os.Getenv("AMPULE_OPERATOR_CREDENTIAL_PATH"); operatorCredentialPath != "" {
		operatorCredential, err = operatorauth.Load(operatorCredentialPath)
		if err != nil {
			logger.Error("operator authentication unavailable", "error", err)
			os.Exit(1)
		}
	}
	control := controlplane.NewAuthenticated(store, logger, modelRoutes, nodeSecurity, operatorCredential)
	maxOutputBytes, err := strconv.ParseInt(envOr("AMPULE_MAX_NATIVE_OUTPUT_BYTES_PER_REQUEST", "67108864"), 10, 64)
	if err != nil {
		logger.Error("invalid native output byte limit", "error", err)
		os.Exit(1)
	}
	maxOutputEvents, err := strconv.ParseInt(envOr("AMPULE_MAX_NATIVE_OUTPUT_EVENTS_PER_REQUEST", "100000"), 10, 64)
	if err != nil {
		logger.Error("invalid native output event limit", "error", err)
		os.Exit(1)
	}
	maxRequestRuntime, err := time.ParseDuration(envOr("AMPULE_MAX_REQUEST_RUNTIME", "1h"))
	if err != nil {
		logger.Error("invalid request runtime limit", "error", err)
		os.Exit(1)
	}
	if err := control.SetExecutionLimits(maxOutputBytes, maxOutputEvents, maxRequestRuntime); err != nil {
		logger.Error("invalid execution limits", "error", err)
		os.Exit(1)
	}
	if err := control.SetDefaultExecutionPool(envOr("AMPULE_DEFAULT_EXECUTION_POOL", "local")); err != nil {
		logger.Error("default execution pool unavailable", "error", err)
		os.Exit(1)
	}
	go control.RunScheduler(ctx)
	publicServer := &http.Server{
		Addr:              envOr("HTTP_ADDR", ":8080"),
		Handler:           control.PublicHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       70 * time.Second,
	}
	nodeServer := &http.Server{
		Addr:              envOr("NODE_HTTP_ADDR", ":8081"),
		Handler:           control.NodeHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       70 * time.Second,
	}
	opsServer := &http.Server{
		Addr:              envOr("OPS_HTTP_ADDR", ":8082"),
		Handler:           control.OpsHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       70 * time.Second,
	}
	allowInsecureNodeAPI, err := strconv.ParseBool(envOr("AMPULE_NODE_API_ALLOW_INSECURE", "false"))
	if err != nil {
		logger.Error("invalid node API transport configuration", "error", err)
		os.Exit(1)
	}
	nodeTLSCertificate := os.Getenv("AMPULE_NODE_API_TLS_CERT_PATH")
	nodeTLSKey := os.Getenv("AMPULE_NODE_API_TLS_KEY_PATH")
	if (nodeTLSCertificate == "") != (nodeTLSKey == "") {
		logger.Error("node API TLS certificate and key must be configured together")
		os.Exit(1)
	}
	if nodeTLSCertificate == "" && !allowInsecureNodeAPI {
		logger.Error("node API requires TLS unless explicit local insecure mode is enabled")
		os.Exit(1)
	}
	serveErrors := make(chan error, 3)
	go func() { serveErrors <- publicServer.ListenAndServe() }()
	go func() { serveErrors <- opsServer.ListenAndServe() }()
	go func() {
		if nodeTLSCertificate != "" {
			serveErrors <- nodeServer.ListenAndServeTLS(nodeTLSCertificate, nodeTLSKey)
			return
		}
		serveErrors <- nodeServer.ListenAndServe()
	}()
	logger.Info("Ampule session API listening", "address", publicServer.Addr)
	logger.Info("Ampule private node API listening", "address", nodeServer.Addr, "tls", nodeTLSCertificate != "")
	logger.Info("Ampule cluster operations API listening", "address", opsServer.Addr)

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-serveErrors:
		stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = publicServer.Shutdown(shutdownCtx)
	_ = nodeServer.Shutdown(shutdownCtx)
	_ = opsServer.Shutdown(shutdownCtx)
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		logger.Error("Ampule API stopped", "error", serveErr)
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
