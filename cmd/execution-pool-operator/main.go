package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ampule-project/ampule/internal/awsasg"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	kube, err := newInClusterKubeClient()
	if err != nil {
		logger.Error("cannot initialize in-cluster client", "error", err)
		os.Exit(1)
	}
	capacityAPI, err := newCapacityClient(os.Getenv("AMPULE_CAPACITY_URL"), os.Getenv("AMPULE_OPERATOR_CREDENTIAL_PATH"))
	if err != nil {
		logger.Error("cannot initialize capacity client", "error", err)
		os.Exit(1)
	}
	awsConfiguration, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		logger.Error("cannot initialize AWS client configuration", "error", err)
		os.Exit(1)
	}
	op := &operator{kube: kube, capacity: capacityAPI, asg: awsasg.New(awsConfiguration), logger: logger}
	go op.run(ctx, 5*time.Second)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !op.ready.Load() {
			http.Error(w, "waiting for the first reconciliation pass", http.StatusServiceUnavailable)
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

type operator struct {
	kube     poolStore
	capacity capacityAPI
	asg      asgAPI
	logger   *slog.Logger
	ready    atomic.Bool
}
