package nodeagent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"
)

type Agent struct {
	config  Config
	client  *ControlClient
	manager *Manager
	logger  *slog.Logger
}

func NewAgent(config Config, logger *slog.Logger) *Agent {
	client := NewControlClient(config.ControlPlaneURL)
	agent := &Agent{config: config, client: client, logger: logger}
	agent.manager = NewManager(config, logger, agent.reportEvent)
	return agent
}

func (a *Agent) Run(ctx context.Context) error {
	defer a.manager.Close()
	for {
		if err := a.client.Register(ctx, a.config); err != nil {
			a.logger.Error("node registration failed", "error", err)
			if !wait(ctx, time.Second) {
				return ctx.Err()
			}
			continue
		}
		a.logger.Info("execution node registered", "node_id", a.config.NodeID, "pool", a.config.Pool)
		break
	}

	for {
		command, present, err := a.client.PollCommand(ctx, a.config.NodeID)
		if err != nil {
			a.logger.Error("command poll failed", "error", err)
			if !wait(ctx, time.Second) {
				return ctx.Err()
			}
			continue
		}
		if !present {
			continue
		}
		handleErr := a.handleCommand(ctx, command)
		if handleErr != nil {
			a.logger.Error("command failed", "command_id", command.ID, "kind", command.Kind, "error", handleErr)
			if command.Kind == "attempt.start" {
				payload, _ := json.Marshal(map[string]any{
					"sequence": 1, "event": "service.transport_lost", "reason": handleErr.Error(),
				})
				_ = a.reportEvent(ctx, command.AttemptID, payload)
			}
		}
		if err := a.client.AckCommand(ctx, a.config.NodeID, command.ID, handleErr); err != nil {
			a.logger.Error("command acknowledgement failed", "command_id", command.ID, "error", err)
		}
	}
}

func (a *Agent) handleCommand(ctx context.Context, command Command) error {
	switch command.Kind {
	case "attempt.start":
		var payload StartPayload
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return fmt.Errorf("decode start command: %w", err)
		}
		return a.manager.Start(ctx, payload)
	case "request.input", "request.input_eof", "attempt.stop":
		return a.manager.SendControl(command.AttemptID, command.Kind, command.Payload)
	default:
		return fmt.Errorf("unsupported command %q", command.Kind)
	}
}

func (a *Agent) reportEvent(ctx context.Context, attemptID string, payload json.RawMessage) error {
	delay := 200 * time.Millisecond
	for {
		err := a.client.PostEvent(ctx, a.config.NodeID, attemptID, payload)
		if err == nil {
			return nil
		}
		a.logger.Error("event upload failed; retrying", "attempt_id", attemptID, "error", err)
		if !wait(ctx, delay) {
			return ctx.Err()
		}
		if delay < 5*time.Second {
			delay *= 2
		}
	}
}

func wait(ctx context.Context, duration time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(duration):
		return true
	}
}
