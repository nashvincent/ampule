package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ampule-project/ampule/internal/nodeagent"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	config, err := nodeagent.LoadConfig()
	if err != nil {
		logger.Error("invalid node-agent configuration", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	agent := nodeagent.NewAgent(config, logger)
	if err := agent.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("node agent stopped", "error", err)
		os.Exit(1)
	}
}
