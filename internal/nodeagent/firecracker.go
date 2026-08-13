package nodeagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
)

type EventReporter func(context.Context, string, json.RawMessage) error

type StartPayload struct {
	AttemptID        string                      `json:"attempt_id"`
	SessionID        string                      `json:"session_id"`
	RequestID        string                      `json:"request_id"`
	Generation       int64                       `json:"generation"`
	Harness          string                      `json:"harness"`
	Input            json.RawMessage             `json:"input"`
	ModelBinding     *ModelBinding               `json:"model_binding,omitempty"`
	ExecutionProfile *domain.ExecutionProfile    `json:"execution_profile,omitempty"`
	WorkspaceRestore *checkpointartifact.Restore `json:"workspace_restore,omitempty"`
}

type CheckpointPayload struct {
	CheckpointID string `json:"checkpoint_id"`
	SessionID    string `json:"session_id"`
	AttemptID    string `json:"attempt_id"`
	Generation   int64  `json:"generation"`
}

type ModelBinding struct {
	RouteID       string   `json:"route_id"`
	Revision      string   `json:"revision"`
	Protocol      string   `json:"protocol"`
	DefaultModel  string   `json:"default_model"`
	AllowedModels []string `json:"allowed_models"`
}

type RawProcessInput struct {
	Argv []string `json:"argv"`
	CWD  string   `json:"cwd"`
}

type PiInput struct {
	Message  string `json:"message"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

type ClaudeCodeInput struct {
	Message string `json:"message"`
	Model   string `json:"model,omitempty"`
}

type Manager struct {
	config    Config
	relay     *modelRelayClient
	logger    *slog.Logger
	reporter  EventReporter
	artifacts *checkpointartifact.Manager
	mu        sync.Mutex
	active    *microVMRun
}

func (m *Manager) SetCheckpointManager(artifacts *checkpointartifact.Manager) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.artifacts = artifacts
}

type microVMRun struct {
	attemptID   string
	sessionID   string
	requestID   string
	directory   string
	rootfs      string
	apiSocket   string
	vsock       string
	process     *exec.Cmd
	console     *os.File
	conn        net.Conn
	reader      *bufio.Reader
	writer      *bufio.Writer
	writeMu     sync.Mutex
	cleanupOnce sync.Once
	relayBound  bool
	done        chan struct{}
}

func NewManager(config Config, logger *slog.Logger, reporter EventReporter) *Manager {
	return &Manager{
		config: config, logger: logger, reporter: reporter,
		relay: newModelRelayClient(config.ModelRelaySocket, config.GuestSourceIP),
	}
}

func (m *Manager) Close() {
	m.mu.Lock()
	run := m.active
	m.mu.Unlock()
	if run == nil {
		return
	}
	_ = run.send(map[string]any{"type": "run.stop", "run_id": run.requestID})
	select {
	case <-run.done:
	case <-time.After(5 * time.Second):
		m.cleanup(run)
	}
}

func (m *Manager) Start(ctx context.Context, payload StartPayload) error {
	if payload.AttemptID == "" || payload.SessionID == "" || payload.RequestID == "" {
		return fmt.Errorf("start payload is missing identity")
	}
	if payload.ExecutionProfile == nil || executionprofile.Validate(*payload.ExecutionProfile) != nil ||
		!executionprofile.Equal(*payload.ExecutionProfile, m.config.ExecutionProfile) ||
		!executionprofile.Supports(m.config.ExecutionProfile, payload.Harness) {
		return fmt.Errorf("attempt execution profile is missing or incompatible with this node")
	}

	run := &microVMRun{
		attemptID: payload.AttemptID,
		sessionID: payload.SessionID,
		requestID: payload.RequestID,
		directory: filepath.Join(m.config.DataDir, "attempts", payload.AttemptID),
		done:      make(chan struct{}),
	}
	run.rootfs = filepath.Join(run.directory, "rootfs.ext4")
	run.apiSocket = filepath.Join(run.directory, "firecracker.sock")
	run.vsock = filepath.Join(run.directory, "vsock.sock")

	m.mu.Lock()
	if m.active != nil {
		m.mu.Unlock()
		return fmt.Errorf("node already owns attempt %s", m.active.attemptID)
	}
	m.active = run
	m.mu.Unlock()

	localModelBaseURL := ""
	if payload.Harness == "pi" || payload.Harness == "claude-code" {
		if payload.ModelBinding == nil {
			m.cleanup(run)
			return fmt.Errorf("%s attempt is missing model binding", payload.Harness)
		}
		var err error
		localModelBaseURL, err = m.relay.activate(ctx, payload.AttemptID, *payload.ModelBinding)
		if err != nil {
			m.cleanup(run)
			return err
		}
		run.relayBound = true
	}
	startMessage, err := m.buildStartMessage(payload, localModelBaseURL)
	if err != nil {
		m.cleanup(run)
		return err
	}

	if err := m.boot(ctx, run, payload.WorkspaceRestore); err != nil {
		m.cleanup(run)
		return err
	}
	if err := run.send(startMessage); err != nil {
		m.cleanup(run)
		return fmt.Errorf("start guest process: %w", err)
	}
	go m.readEvents(run)
	return nil
}

func (m *Manager) buildStartMessage(payload StartPayload, localModelBaseURL string) (map[string]any, error) {
	startMessage := map[string]any{
		"type": "run.start", "run_id": payload.RequestID, "session_id": payload.SessionID,
		"harness": payload.Harness, "input": json.RawMessage(payload.Input),
	}
	switch payload.Harness {
	case "raw-process":
		var input RawProcessInput
		if err := json.Unmarshal(payload.Input, &input); err != nil || len(input.Argv) == 0 {
			return nil, fmt.Errorf("invalid raw-process input")
		}
	case "pi":
		var input PiInput
		if err := json.Unmarshal(payload.Input, &input); err != nil || strings.TrimSpace(input.Message) == "" {
			return nil, fmt.Errorf("invalid pi input")
		}
		if err := validateBoundModel(payload.ModelBinding, input.Model); err != nil {
			return nil, err
		}
		if len(m.config.PiModelsJSON) > 0 {
			models, providerName, err := piModelsForRelay(m.config.PiModelsJSON, localModelBaseURL)
			if err != nil {
				return nil, err
			}
			startMessage["pi_models"] = models
			var effective map[string]any
			if err := json.Unmarshal(payload.Input, &effective); err != nil {
				return nil, fmt.Errorf("decode effective Pi input: %w", err)
			}
			effective["provider"] = providerName
			if input.Model == "" {
				effective["model"] = payload.ModelBinding.DefaultModel
			}
			startMessage["input"] = effective
		}
	case "claude-code":
		if err := validateClaudeCodeInput(payload.Input); err != nil {
			return nil, err
		}
		var input ClaudeCodeInput
		_ = json.Unmarshal(payload.Input, &input)
		if err := validateBoundModel(payload.ModelBinding, input.Model); err != nil {
			return nil, err
		}
		if localModelBaseURL == "" {
			return nil, fmt.Errorf("Claude Code model relay is inactive")
		}
		provider := map[string]string{
			"base_url": localModelBaseURL,
			// Claude Code requires a non-empty API key value, but the relay
			// discards this public placeholder and injects upstream authority.
			"api_key": "ampule-relay-placeholder",
		}
		if payload.ModelBinding != nil && payload.ModelBinding.DefaultModel != "" {
			provider["default_model"] = payload.ModelBinding.DefaultModel
		}
		startMessage["claude_config"] = provider
	default:
		return nil, fmt.Errorf("unsupported harness %q", payload.Harness)
	}
	return startMessage, nil
}

func validateBoundModel(binding *ModelBinding, requested string) error {
	if binding == nil {
		return fmt.Errorf("model binding is required")
	}
	if requested == "" {
		requested = binding.DefaultModel
	}
	for _, allowed := range binding.AllowedModels {
		if requested == allowed {
			return nil
		}
	}
	return fmt.Errorf("model %q is not allowed by route %q", requested, binding.RouteID)
}

func piModelsForRelay(template []byte, localBaseURL string) (json.RawMessage, string, error) {
	if localBaseURL == "" {
		return nil, "", fmt.Errorf("Pi model relay is inactive")
	}
	var document map[string]any
	if err := json.Unmarshal(template, &document); err != nil {
		return nil, "", fmt.Errorf("decode Pi models template: %w", err)
	}
	providers, ok := document["providers"].(map[string]any)
	if !ok || len(providers) == 0 {
		return nil, "", fmt.Errorf("Pi models template has no providers")
	}
	if len(providers) != 1 {
		return nil, "", fmt.Errorf("Pi model route requires exactly one server-owned provider configuration")
	}
	providerName := ""
	for name := range providers {
		providerName = name
	}
	provider, ok := providers[providerName].(map[string]any)
	if !ok {
		return nil, "", fmt.Errorf("Pi provider %q is not configured", providerName)
	}
	provider["baseUrl"] = strings.TrimRight(localBaseURL, "/") + "/v1"
	// Pi requires a key in its provider document. This is deliberately public:
	// the relay strips it and injects the upstream credential outside the VM.
	provider["apiKey"] = "ampule-relay-placeholder"
	provider["authHeader"] = true
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, "", fmt.Errorf("encode Pi relay configuration: %w", err)
	}
	return encoded, providerName, nil
}

func validateClaudeCodeInput(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return fmt.Errorf("invalid claude-code input: expected an object")
	}
	for name := range fields {
		if name != "message" && name != "model" {
			return fmt.Errorf("invalid claude-code input: unknown field %q", name)
		}
	}
	var input ClaudeCodeInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return fmt.Errorf("invalid claude-code input: expected string message and model fields")
	}
	if strings.TrimSpace(input.Message) == "" || strings.IndexByte(input.Message, 0) >= 0 {
		return fmt.Errorf("invalid claude-code input: message must be non-empty and contain no NUL bytes")
	}
	if encodedModel, provided := fields["model"]; provided {
		var modelValue any
		if err := json.Unmarshal(encodedModel, &modelValue); err != nil {
			return fmt.Errorf("invalid claude-code input: model must be a string")
		}
		if _, ok := modelValue.(string); !ok {
			return fmt.Errorf("invalid claude-code input: model must be a string")
		}
		if strings.TrimSpace(input.Model) == "" || strings.IndexByte(input.Model, 0) >= 0 {
			return fmt.Errorf("invalid claude-code input: model must be non-empty and contain no NUL bytes when provided")
		}
	}
	return nil
}

func (m *Manager) SendControl(attemptID, kind string, payload json.RawMessage) error {
	m.mu.Lock()
	run := m.active
	m.mu.Unlock()
	if run == nil || run.attemptID != attemptID {
		return fmt.Errorf("attempt %s is not active on this node", attemptID)
	}
	message := map[string]any{"run_id": run.requestID}
	switch kind {
	case "request.input":
		var input struct {
			Data string `json:"data_utf8"`
		}
		if err := json.Unmarshal(payload, &input); err != nil {
			return err
		}
		message["type"] = "run.input"
		message["data_utf8"] = input.Data
	case "request.input_eof":
		message["type"] = "run.input_eof"
	case "attempt.stop":
		message["type"] = "run.stop"
	default:
		return fmt.Errorf("unsupported control command %q", kind)
	}
	return run.send(message)
}

func (m *Manager) boot(ctx context.Context, run *microVMRun, restore *checkpointartifact.Restore) error {
	if err := os.MkdirAll(run.directory, 0o750); err != nil {
		return err
	}
	workspace, err := m.prepareWorkspace(ctx, run.sessionID, restore)
	if err != nil {
		return fmt.Errorf("prepare workspace: %w", err)
	}
	copyCommand := exec.CommandContext(ctx, "cp", "--reflink=auto", "--sparse=always", m.config.GuestImagePath, run.rootfs)
	if output, err := copyCommand.CombinedOutput(); err != nil {
		return fmt.Errorf("copy guest image: %w: %s", err, output)
	}
	console, err := os.OpenFile(filepath.Join(run.directory, "console.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	run.console = console
	run.process = exec.Command(m.config.FirecrackerPath, "--api-sock", run.apiSocket)
	run.process.Stdout = console
	run.process.Stderr = console
	if err := run.process.Start(); err != nil {
		return fmt.Errorf("start Firecracker: %w", err)
	}
	if err := os.WriteFile(filepath.Join(run.directory, "firecracker.pid"), []byte(fmt.Sprintf("%d\n", run.process.Process.Pid)), 0o640); err != nil {
		return err
	}
	if err := waitForSocket(ctx, run.apiSocket, 5*time.Second); err != nil {
		return err
	}
	requests := []struct {
		path string
		body any
	}{
		{"/machine-config", map[string]any{"vcpu_count": 1, "mem_size_mib": 256, "smt": false}},
		{"/boot-source", map[string]any{"kernel_image_path": m.config.KernelPath, "boot_args": "keep_bootcon console=ttyS0 reboot=k panic=1"}},
		{"/drives/rootfs", map[string]any{"drive_id": "rootfs", "path_on_host": run.rootfs, "is_root_device": true, "is_read_only": false}},
		{"/drives/workspace", map[string]any{"drive_id": "workspace", "path_on_host": workspace, "is_root_device": false, "is_read_only": false}},
		{"/network-interfaces/eth0", map[string]any{"iface_id": "eth0", "guest_mac": "06:00:ac:10:00:02", "host_dev_name": m.config.NetworkTap}},
		{"/vsock", map[string]any{"guest_cid": 3, "uds_path": run.vsock}},
		{"/actions", map[string]any{"action_type": "InstanceStart"}},
	}
	for _, request := range requests {
		if err := putFirecracker(ctx, run.apiSocket, request.path, request.body); err != nil {
			return err
		}
	}
	conn, reader, writer, err := connectGuest(ctx, run.vsock, 30*time.Second)
	if err != nil {
		return err
	}
	run.conn, run.reader, run.writer = conn, reader, writer
	return nil
}

func (m *Manager) prepareWorkspace(ctx context.Context, sessionID string, restore *checkpointartifact.Restore) (string, error) {
	if !safePathComponent(sessionID) {
		return "", fmt.Errorf("invalid session identity")
	}
	directory := filepath.Join(m.config.DataDir, "sessions", sessionID)
	if err := os.MkdirAll(directory, 0o750); err != nil {
		return "", err
	}
	path := filepath.Join(directory, "workspace.ext4")
	if restore != nil {
		m.mu.Lock()
		artifacts := m.artifacts
		m.mu.Unlock()
		if artifacts == nil {
			return "", fmt.Errorf("workspace restore requested but checkpoint storage is unavailable")
		}
		if err := artifacts.Materialize(ctx, *restore, path); err != nil {
			return "", err
		}
		return path, nil
	}
	// No committed restore means a genuinely new workspace. Never silently
	// reuse a stale node-local disk as session truth.
	temporary, err := os.CreateTemp(directory, ".workspace-*.partial")
	if err != nil {
		return "", err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Truncate(256 << 20); err != nil {
		temporary.Close()
		return "", err
	}
	if err := temporary.Close(); err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, "mkfs.ext4", "-F", "-L", "exec-workspace", temporaryPath)
	if output, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("mkfs.ext4: %w: %s", err, output)
	}
	if err := os.Chmod(temporaryPath, 0o640); err != nil {
		return "", err
	}
	file, err := os.Open(temporaryPath)
	if err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return "", err
	}
	return path, nil
}

func (m *Manager) CreateCheckpoint(ctx context.Context, payload CheckpointPayload) (checkpointartifact.Result, error) {
	if !safePathComponent(payload.CheckpointID) || !safePathComponent(payload.SessionID) || !safePathComponent(payload.AttemptID) || payload.Generation <= 0 {
		return checkpointartifact.Result{}, fmt.Errorf("checkpoint payload is missing valid identity or generation")
	}
	m.mu.Lock()
	active := m.active
	artifacts := m.artifacts
	m.mu.Unlock()
	if active != nil {
		return checkpointartifact.Result{}, fmt.Errorf("cannot checkpoint while attempt %s is active", active.attemptID)
	}
	if artifacts == nil {
		return checkpointartifact.Result{}, fmt.Errorf("checkpoint storage is unavailable")
	}
	workspace := filepath.Join(m.config.DataDir, "sessions", payload.SessionID, "workspace.ext4")
	return artifacts.CreateAndUpload(ctx, workspace)
}

func safePathComponent(value string) bool {
	return value != "" && value != "." && value != ".." && filepath.Base(value) == value && !strings.ContainsAny(value, "\x00/\\\r\n")
}

func (m *Manager) readEvents(run *microVMRun) {
	defer m.cleanup(run)
	scanner := bufio.NewScanner(run.reader)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	var lastSequence int64
	terminal := false
	for scanner.Scan() {
		payload := append(json.RawMessage(nil), scanner.Bytes()...)
		var event struct {
			Sequence int64  `json:"sequence"`
			Event    string `json:"event"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			m.logger.Error("guest emitted invalid JSON", "attempt_id", run.attemptID, "error", err)
			continue
		}
		lastSequence = event.Sequence
		terminalEvent := event.Event == "run.exited" || event.Event == "run.rejected"
		if terminalEvent {
			// Finish local teardown before the terminal event makes this node
			// schedulable in the control plane.
			terminal = true
			m.cleanup(run)
		}
		if err := m.reporter(context.Background(), run.attemptID, payload); err != nil {
			m.logger.Error("native event could not be persisted", "attempt_id", run.attemptID, "error", err)
			return
		}
		if terminalEvent {
			return
		}
	}
	if !terminal {
		reason := "guest VSOCK connection ended before a terminal event"
		if err := scanner.Err(); err != nil {
			reason = err.Error()
		}
		payload, _ := json.Marshal(map[string]any{"sequence": lastSequence + 1, "event": "service.transport_lost", "reason": reason})
		_ = m.reporter(context.Background(), run.attemptID, payload)
	}
}

func (m *Manager) cleanup(run *microVMRun) {
	run.cleanupOnce.Do(func() {
		if run.conn != nil {
			_ = run.conn.Close()
		}
		if run.process != nil && run.process.Process != nil {
			_ = run.process.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{})
			go func() { _ = run.process.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = run.process.Process.Kill()
				<-done
			}
		}
		if run.console != nil {
			_ = run.console.Close()
		}
		if run.relayBound {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := m.relay.deactivate(ctx, run.attemptID); err != nil {
				m.logger.Error("model relay binding cleanup failed", "attempt_id", run.attemptID, "error", err)
			}
			cancel()
			run.relayBound = false
		}
		for _, path := range []string{run.rootfs, run.apiSocket, run.vsock, filepath.Join(run.directory, "firecracker.pid")} {
			_ = os.Remove(path)
		}
		m.mu.Lock()
		if m.active == run {
			m.active = nil
		}
		m.mu.Unlock()
		close(run.done)
	})
}

func (run *microVMRun) send(message any) error {
	run.writeMu.Lock()
	defer run.writeMu.Unlock()
	if run.writer == nil {
		return fmt.Errorf("guest connection is not ready")
	}
	if err := json.NewEncoder(run.writer).Encode(message); err != nil {
		return err
	}
	return run.writer.Flush()
}

func waitForSocket(ctx context.Context, path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if info, err := os.Stat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("socket %s did not appear", path)
}

func putFirecracker(ctx context.Context, socketPath, path string, body any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	transport := &http.Transport{DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
		return net.DialTimeout("unix", socketPath, 2*time.Second)
	}}
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://localhost"+path, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("Firecracker PUT %s: %w", path, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		contents, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("Firecracker PUT %s returned %s: %s", path, response.Status, contents)
	}
	return nil
}

func connectGuest(ctx context.Context, socketPath string, timeout time.Duration) (net.Conn, *bufio.Reader, *bufio.Writer, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
		if err == nil {
			reader := bufio.NewReader(conn)
			writer := bufio.NewWriter(conn)
			if _, err = writer.WriteString("CONNECT 5000\n"); err == nil {
				err = writer.Flush()
			}
			if err == nil {
				var acknowledgement string
				acknowledgement, err = reader.ReadString('\n')
				if err == nil && strings.HasPrefix(acknowledgement, "OK ") {
					return conn, reader, writer, nil
				}
			}
			_ = conn.Close()
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, nil, nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil, nil, nil, fmt.Errorf("guest supervisor did not accept VSOCK: %w", lastErr)
}
