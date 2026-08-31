package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
	"github.com/ampule-project/ampule/internal/telemetry"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

var (
	errRetryCommand   = errors.New("retry node command")
	errPermanentEvent = errors.New("native event was permanently rejected")
)

const maxNativeEventBytes = 1_000_000

type Agent struct {
	config    Config
	client    *ControlClient
	manager   *Manager
	artifacts *checkpointartifact.Manager
	metrics   *telemetry.NodeMetrics
	logger    *slog.Logger
	fatal     chan error
}

func NewAgent(config Config, logger *slog.Logger) *Agent {
	client := NewControlClient(config.ControlPlaneURL, config.NodeIncarnationID)
	agent := &Agent{config: config, client: client, logger: logger, fatal: make(chan error, 1)}
	agent.metrics = telemetry.NewNode()
	agent.manager = NewManager(config, logger, agent.reportEvent, agent.signalFatal)
	return agent
}

func (a *Agent) Run(ctx context.Context) error {
	// Process termination is a hard-loss path. A graceful host shutdown must
	// first request drain through the control plane and wait until the active
	// attempt reaches its committed checkpoint boundary. Pretending that a
	// cancelled command loop can complete that protocol strands checkpoints.
	defer a.manager.Close()
	if err := reconcileJailerStartup(ctx, a.config, runJailerHelper); err != nil {
		return err
	}
	stopMetrics, err := a.metrics.Start(ctx, a.config.MetricsAddress)
	if err != nil {
		return fmt.Errorf("start node metrics: %w", err)
	}
	defer stopMetrics()
	if err := a.configureCheckpointStorage(ctx); err != nil {
		return err
	}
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
	defer a.retireNode()
	runCtx, stopRun := context.WithCancel(ctx)
	defer stopRun()
	heartbeatCtx, stopHeartbeat := context.WithCancel(runCtx)
	defer stopHeartbeat()
	go a.heartbeatLoop(heartbeatCtx, stopRun)
	go a.cacheGCLoop(runCtx)

	for {
		select {
		case fatalErr := <-a.fatal:
			return fatalErr
		default:
		}
		command, present, err := a.client.PollCommand(runCtx, a.config.NodeID)
		if err != nil {
			a.logger.Error("command poll failed", "error", err)
			if !wait(runCtx, time.Second) {
				return runCtx.Err()
			}
			continue
		}
		if !present {
			continue
		}
		handleErr := a.handleCommand(runCtx, command)
		if handleErr != nil {
			a.logger.Error("command failed", "command_id", command.ID, "kind", command.Kind, "error", handleErr)
			if command.Kind == nodev1.CommandAttemptStart {
				payload, _ := json.Marshal(map[string]any{
					"sequence": 1, "event": "service.transport_lost", "reason": handleErr.Error(),
				})
				_ = a.reportEvent(runCtx, command.AttemptID, payload)
			}
		}
		if !commandRequiresAck(command, handleErr) {
			continue
		}
		if err := a.ackCommand(runCtx, command, handleErr); err != nil {
			return err
		}
	}
}

func (a *Agent) signalFatal(err error) {
	if err == nil || a.fatal == nil {
		return
	}
	select {
	case a.fatal <- err:
	default:
	}
}

// ackCommand keeps ownership of one delivered command until the control plane
// has durably acknowledged its result. Polling again after an ambiguous ACK
// response would allow the command lease to expire and replay side effects.
func (a *Agent) ackCommand(ctx context.Context, command Command, commandErr error) error {
	delay := 200 * time.Millisecond
	for {
		err := a.client.AckCommand(ctx, a.config.NodeID, command.ID, commandErr)
		if err == nil {
			return nil
		}
		var statusErr *HTTPStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode >= 400 && statusErr.StatusCode < 500 {
			return fmt.Errorf("command %d acknowledgement was permanently rejected: %w", command.ID, err)
		}
		a.logger.Error("command acknowledgement failed; retrying", "command_id", command.ID, "error", err)
		if !wait(ctx, delay) {
			return ctx.Err()
		}
		if delay < 5*time.Second {
			delay *= 2
		}
	}
}

// retireNode closes the scheduling gate before an idle agent process exits.
// Drain succeeds for both idle and busy nodes; Offline succeeds only after the
// active attempt has cleared. On a busy shutdown the stale-node reconciler
// remains the authoritative hard-loss path.
func (a *Agent) retireNode() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.client.Drain(ctx, a.config.NodeID); err != nil {
		a.logger.Error("execution node drain on shutdown failed", "error", err)
		return
	}
	if err := a.client.Offline(ctx, a.config.NodeID); err != nil {
		a.logger.Info("execution node remains draining after shutdown", "error", err)
		return
	}
	a.logger.Info("execution node retired on shutdown", "node_id", a.config.NodeID)
}

func commandRequiresAck(command Command, handleErr error) bool {
	if errors.Is(handleErr, errRetryCommand) {
		return false
	}
	// Publishing a successful checkpoint result atomically completes the
	// command, attempt, Request, and session restore point. A generic ACK would
	// be a second competing terminal transition.
	return command.Kind != nodev1.CommandCheckpointCreate || handleErr != nil
}

func (a *Agent) handleCommand(ctx context.Context, command Command) error {
	switch command.Kind {
	case nodev1.CommandAttemptStart:
		var payload StartPayload
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return fmt.Errorf("decode start command: %w", err)
		}
		return a.manager.Start(ctx, payload)
	case nodev1.CommandRequestInput, nodev1.CommandRequestInputEOF, nodev1.CommandAttemptStop, nodev1.CommandAttemptFail:
		return a.manager.SendControl(command.AttemptID, command.ID, string(command.Kind), command.Payload)
	case nodev1.CommandCheckpointCreate:
		return a.handleCheckpoint(ctx, command)
	default:
		return fmt.Errorf("unsupported command %q", command.Kind)
	}
}

func (a *Agent) heartbeatLoop(ctx context.Context, fence func()) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if a.heartbeatOnce(ctx) {
				fence()
				return
			}
		}
	}
}

// heartbeatOnce returns true when another process incarnation owns this node.
// A fenced process must stop instead of trying to take the idle node back.
func (a *Agent) heartbeatOnce(ctx context.Context) bool {
	if err := a.client.Heartbeat(ctx, a.config.NodeID); err != nil {
		a.logger.Error("independent node heartbeat failed", "error", err)
		var statusErr *HTTPStatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode == 410 {
			return true
		}
		if !errors.As(err, &statusErr) || (statusErr.StatusCode != 404 && statusErr.StatusCode != 409) {
			return false
		}
		if registerErr := a.client.Register(ctx, a.config); registerErr != nil {
			a.logger.Error("execution node re-registration failed", "error", registerErr)
		} else {
			a.logger.Info("execution node re-registered", "node_id", a.config.NodeID)
		}
	}
	return false
}

func (a *Agent) reportEvent(ctx context.Context, attemptID string, payload json.RawMessage) error {
	if len(payload) > maxNativeEventBytes {
		return fmt.Errorf("%w: event envelope is %d bytes; maximum is %d", errPermanentEvent, len(payload), maxNativeEventBytes)
	}
	delay := 200 * time.Millisecond
	for {
		err := a.client.PostEvent(ctx, a.config.NodeID, attemptID, payload)
		if err == nil {
			return nil
		}
		var statusErr *HTTPStatusError
		var protocolErr *ProtocolVersionError
		if (errors.As(err, &statusErr) && statusErr.StatusCode >= 400 && statusErr.StatusCode < 500) || errors.As(err, &protocolErr) {
			return fmt.Errorf("%w: %v", errPermanentEvent, err)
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
