package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ampule-project/ampule/internal/modelrelay"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	config, err := modelrelay.LoadConfig()
	if err != nil {
		logger.Error("invalid model-relay configuration", "error", err)
		os.Exit(1)
	}
	relay, err := modelrelay.New(config, logger)
	if err != nil {
		logger.Error("initialize model relay", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := relay.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("model relay stopped", "error", err)
		os.Exit(1)
	}
}
