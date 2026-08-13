package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	serviceAccountToken = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	serviceAccountCA    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	executionPoolPath   = "/apis/execution.ampule.io/v1alpha1/executionpools"
)

type objectMeta struct {
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
}

type executionPoolSpec struct {
	Provider string `json:"provider"`
}

type executionPoolStatus struct {
	ObservedGeneration int64       `json:"observedGeneration"`
	Conditions         []condition `json:"conditions"`
}

type executionPool struct {
	Metadata objectMeta          `json:"metadata"`
	Spec     executionPoolSpec   `json:"spec"`
	Status   executionPoolStatus `json:"status"`
}

type executionPoolList struct {
	Items []executionPool `json:"items"`
}

type condition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason"`
	Message            string    `json:"message"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

type operator struct {
	baseURL string
	token   string
	client  *http.Client
	logger  *slog.Logger
	ready   atomic.Bool
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	op, err := newInClusterOperator(logger)
	if err != nil {
		logger.Error("cannot initialize in-cluster client", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go op.run(ctx, 5*time.Second)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !op.ready.Load() {
			http.Error(w, "waiting for a successful reconciliation", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	server := &http.Server{Addr: ":8081", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	logger.Info("execution pool operator listening", "address", ":8081")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("operator HTTP server stopped", "error", err)
		os.Exit(1)
	}
}

func newInClusterOperator(logger *slog.Logger) (*operator, error) {
	host := os.Getenv("KUBERNETES_SERVICE_HOST")
	port := os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")
	if port == "" {
		port = os.Getenv("KUBERNETES_SERVICE_PORT")
	}
	if host == "" || port == "" {
		return nil, errors.New("KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT are required")
	}

	tokenBytes, err := os.ReadFile(serviceAccountToken)
	if err != nil {
		return nil, fmt.Errorf("read service account token: %w", err)
	}
	caBytes, err := os.ReadFile(serviceAccountCA)
	if err != nil {
		return nil, fmt.Errorf("read service account CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caBytes) {
		return nil, errors.New("service account CA contains no certificates")
	}

	return &operator{
		baseURL: "https://" + host + ":" + port,
		token:   strings.TrimSpace(string(tokenBytes)),
		client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		}},
		logger: logger,
	}, nil
}

func (o *operator) run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := o.reconcile(ctx); err != nil {
			o.logger.Error("reconciliation failed", "error", err)
		} else {
			o.ready.Store(true)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (o *operator) reconcile(ctx context.Context) error {
	request, err := o.request(ctx, http.MethodGet, executionPoolPath, nil)
	if err != nil {
		return err
	}
	response, err := o.client.Do(request)
	if err != nil {
		return fmt.Errorf("list execution pools: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("list execution pools: Kubernetes returned %s: %s", response.Status, body)
	}

	var list executionPoolList
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		return fmt.Errorf("decode execution pools: %w", err)
	}
	for _, pool := range list.Items {
		if err := o.reconcilePool(ctx, pool); err != nil {
			return err
		}
	}
	return nil
}

func (o *operator) reconcilePool(ctx context.Context, pool executionPool) error {
	status := "True"
	reason := "StaticProviderConfigured"
	message := "Static pool is ready for execution-node registration"
	if pool.Spec.Provider != "static" {
		status = "False"
		reason = "UnsupportedProvider"
		message = "M0 supports only the static provider"
	}
	if statusCurrent(pool, status, reason, message) {
		return nil
	}

	patch := map[string]any{"status": map[string]any{
		"observedGeneration": pool.Metadata.Generation,
		"conditions": []condition{{
			Type:               "Ready",
			Status:             status,
			Reason:             reason,
			Message:            message,
			LastTransitionTime: time.Now().UTC(),
		}},
	}}
	body, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	path := executionPoolPath + "/" + url.PathEscape(pool.Metadata.Name) + "/status"
	request, err := o.request(ctx, http.MethodPatch, path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/merge-patch+json")
	response, err := o.client.Do(request)
	if err != nil {
		return fmt.Errorf("update execution pool %q: %w", pool.Metadata.Name, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("update execution pool %q: Kubernetes returned %s: %s", pool.Metadata.Name, response.Status, responseBody)
	}
	o.logger.Info("reconciled execution pool", "name", pool.Metadata.Name, "ready", status)
	return nil
}

func statusCurrent(pool executionPool, status, reason, message string) bool {
	if pool.Status.ObservedGeneration != pool.Metadata.Generation {
		return false
	}
	for _, existing := range pool.Status.Conditions {
		if existing.Type == "Ready" {
			return existing.Status == status && existing.Reason == reason && existing.Message == message
		}
	}
	return false
}

func (o *operator) request(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = strings.NewReader(string(body))
	}
	request, err := http.NewRequestWithContext(ctx, method, o.baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+o.token)
	request.Header.Set("Accept", "application/json")
	return request, nil
}
