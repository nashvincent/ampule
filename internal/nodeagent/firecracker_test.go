package nodeagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/executionprofile"
)

func TestStartRejectsMismatchedExecutionProfileBeforeSideEffects(t *testing.T) {
	config := validTestConfig(t)
	manager := NewManager(config, slog.New(slog.NewTextHandler(io.Discard, nil)), func(context.Context, string, json.RawMessage) error { return nil })
	wrong := config.ExecutionProfile
	wrong.HarnessVersions = map[string]string{"raw-process": "builtin-v2"}
	wrong, err := executionprofile.Seal(wrong)
	if err != nil {
		t.Fatal(err)
	}
	err = manager.Start(context.Background(), StartPayload{AttemptID: "att_test", SessionID: "ses_test", RequestID: "req_test", Generation: 1, Harness: "raw-process", Input: json.RawMessage(`{"argv":["true"]}`), ExecutionProfile: &wrong})
	if err == nil {
		t.Fatal("mismatched execution profile was accepted")
	}
	if manager.active != nil {
		t.Fatal("profile mismatch mutated manager state")
	}
}

func TestJailIDForAttemptIsStableAndJailerSafe(t *testing.T) {
	first := jailIDForAttempt("att_0123456789abcdef0123456789abcdef")
	second := jailIDForAttempt("att_0123456789abcdef0123456789abcdef")
	other := jailIDForAttempt("att_fedcba9876543210fedcba9876543210")
	if first != second || first == other {
		t.Fatalf("jail identity mapping is not stable and unique: %q %q %q", first, second, other)
	}
	if len(first) != len("ampule-")+32 {
		t.Fatalf("jail identity length = %d", len(first))
	}
	hexID := strings.TrimPrefix(first, "ampule-")
	if len(hexID) != 32 {
		t.Fatalf("jail identity suffix = %q", hexID)
	}
	for _, character := range hexID {
		if (character < 'a' || character > 'f') && (character < '0' || character > '9') && character != '-' {
			t.Fatalf("jailer-unsafe character %q in %q", character, first)
		}
	}
}

func TestValidateClaudeCodeInput(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"message only", `{"message":"inspect the repository"}`, false},
		{"model", `{"message":"continue","model":"claude-sonnet-4-5"}`, false},
		{"missing message", `{"model":"claude-sonnet-4-5"}`, true},
		{"unknown field", `{"message":"continue","api_key":"must-not-be-public"}`, true},
		{"wrong type", `{"message":7}`, true},
		{"null model", `{"message":"continue","model":null}`, true},
		{"array", `[]`, true},
		{"blank model", `{"message":"continue","model":"  "}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateClaudeCodeInput(json.RawMessage(tt.input))
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateClaudeCodeInput() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestBuildClaudeCodeStartMessageAddsServerOwnedProviderConfiguration(t *testing.T) {
	manager := &Manager{}
	message, err := manager.buildStartMessage(StartPayload{
		SessionID: "ses_test", RequestID: "req_test", Harness: "claude-code",
		Input:        json.RawMessage(`{"message":"continue","model":"claude-request-model"}`),
		ModelBinding: &ModelBinding{DefaultModel: "claude-default", AllowedModels: []string{"claude-default", "claude-request-model"}},
	}, "http://172.16.0.1:18083/claude")
	if err != nil {
		t.Fatal(err)
	}
	provider, ok := message["claude_config"].(map[string]string)
	if !ok {
		t.Fatalf("claude_config = %#v, want map[string]string", message["claude_config"])
	}
	if provider["base_url"] != "http://172.16.0.1:18083/claude" || provider["api_key"] != "ampule-relay-placeholder" {
		t.Fatalf("claude_config = %#v", provider)
	}
	if provider["default_model"] != "claude-default" {
		t.Fatalf("default_model = %q, want claude-default", provider["default_model"])
	}
	if string(message["input"].(json.RawMessage)) != `{"message":"continue","model":"claude-request-model"}` {
		t.Fatalf("native input changed: %s", message["input"])
	}
}

func TestBuildClaudeCodeStartMessageRejectsPublicProviderConfiguration(t *testing.T) {
	manager := &Manager{}
	_, err := manager.buildStartMessage(StartPayload{
		Harness: "claude-code",
		Input:   json.RawMessage(`{"message":"continue","api_key":"public-secret"}`),
	}, "http://172.16.0.1:18083/claude")
	if err == nil {
		t.Fatal("public provider credential was accepted")
	}
}

func TestClaudeStartEnvelopeContainsOnlyPublicRelayPlaceholder(t *testing.T) {
	manager := &Manager{}
	message, err := manager.buildStartMessage(StartPayload{
		SessionID: "ses_test", RequestID: "req_test", Harness: "claude-code",
		Input:        json.RawMessage(`{"message":"inspect"}`),
		ModelBinding: &ModelBinding{RouteID: "route", DefaultModel: "default", AllowedModels: []string{"default"}},
	}, "http://172.16.0.1:18083/claude")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte("UPSTREAM_SECRET_SENTINEL")) {
		t.Fatal("upstream secret crossed the VSOCK start envelope")
	}
	if !bytes.Contains(encoded, []byte("ampule-relay-placeholder")) {
		t.Fatalf("relay placeholder missing from start envelope: %s", encoded)
	}
}

func TestPiModelsForRelayReplacesEndpointAndCredential(t *testing.T) {
	template := []byte(`{"providers":{"ampule-local":{"baseUrl":"http://direct.example/v1","api":"openai-completions","apiKey":"template-key","authHeader":true,"models":[{"id":"test"}]}}}`)
	models, provider, err := piModelsForRelay(template, "http://172.16.0.1:18083/pi")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(models, []byte("direct.example")) || bytes.Contains(models, []byte("template-key")) {
		t.Fatalf("direct provider material remained in Pi config: %s", models)
	}
	if !bytes.Contains(models, []byte("http://172.16.0.1:18083/pi/v1")) || !bytes.Contains(models, []byte("ampule-relay-placeholder")) {
		t.Fatalf("Pi relay config is incomplete: %s", models)
	}
	if provider != "ampule-local" {
		t.Fatalf("Pi server-owned provider = %q", provider)
	}
}

func TestBuildPiStartMessageAddsServerOwnedProviderAndDefaultModel(t *testing.T) {
	manager := &Manager{config: Config{PiModelsJSON: []byte(`{"providers":{"ampule-local":{"baseUrl":"http://direct.example/v1","api":"openai-completions","apiKey":"template-key","models":[{"id":"default"}]}}}`)}}
	message, err := manager.buildStartMessage(StartPayload{
		SessionID: "ses_test", RequestID: "req_test", Harness: "pi",
		Input:        json.RawMessage(`{"message":"continue","thinking":"off"}`),
		ModelBinding: &ModelBinding{RouteID: "route", DefaultModel: "default", AllowedModels: []string{"default"}},
	}, "http://172.16.0.1:18083/pi")
	if err != nil {
		t.Fatal(err)
	}
	effective, ok := message["input"].(map[string]any)
	if !ok {
		t.Fatalf("effective Pi input = %#v", message["input"])
	}
	if effective["provider"] != "ampule-local" || effective["model"] != "default" {
		t.Fatalf("server-owned Pi selection = %#v", effective)
	}
}

func TestValidateBoundModel(t *testing.T) {
	binding := &ModelBinding{RouteID: "route", DefaultModel: "default", AllowedModels: []string{"default", "other"}}
	for _, model := range []string{"", "default", "other"} {
		if err := validateBoundModel(binding, model); err != nil {
			t.Fatalf("model %q rejected: %v", model, err)
		}
	}
	if err := validateBoundModel(binding, "forbidden"); err == nil {
		t.Fatal("forbidden model accepted")
	}
}

func TestTerminalEventReleasesAttemptBeforeReporting(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()

	released := make(chan bool, 1)
	manager := &Manager{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	run := &microVMRun{
		attemptID: "att_test",
		requestID: "req_test",
		conn:      server,
		reader:    bufio.NewReader(server),
		done:      make(chan struct{}),
	}
	manager.active = run
	manager.reporter = func(_ context.Context, _ string, _ json.RawMessage) error {
		manager.mu.Lock()
		defer manager.mu.Unlock()
		released <- manager.active == nil
		return nil
	}

	go manager.readEvents(run)
	if _, err := client.Write([]byte(`{"sequence":1,"event":"run.exited","exit_code":0}` + "\n")); err != nil {
		t.Fatalf("write terminal event: %v", err)
	}

	select {
	case wasReleased := <-released:
		if !wasReleased {
			t.Fatal("attempt was still active when terminal event was reported")
		}
	case <-time.After(time.Second):
		t.Fatal("terminal event was not reported")
	}

	select {
	case <-run.done:
	case <-time.After(time.Second):
		t.Fatal("attempt cleanup did not finish")
	}
}

func TestStartReplayForActiveAttemptIsIdempotent(t *testing.T) {
	config := validTestConfig(t)
	manager := NewManager(config, slog.New(slog.NewTextHandler(io.Discard, nil)), func(context.Context, string, json.RawMessage) error { return nil })
	manager.active = &microVMRun{attemptID: "att_test", done: make(chan struct{})}

	err := manager.Start(context.Background(), StartPayload{
		AttemptID: "att_test", SessionID: "ses_test", RequestID: "req_test", Generation: 1,
		Harness: "raw-process", Input: json.RawMessage(`{"argv":["true"]}`), ExecutionProfile: &config.ExecutionProfile,
	})
	if err != nil {
		t.Fatalf("replayed start = %v, want idempotent success", err)
	}
}

func TestSendControlDeduplicatesByCommandID(t *testing.T) {
	var output bytes.Buffer
	run := &microVMRun{
		attemptID: "att_test", requestID: "req_test", writer: bufio.NewWriter(&output),
		controls: make(map[int64]controlResult), done: make(chan struct{}),
	}
	manager := &Manager{active: run}
	payload := json.RawMessage(`{"data_utf8":"approve\n"}`)
	if err := manager.SendControl("att_test", 41, "request.input", payload); err != nil {
		t.Fatal(err)
	}
	first := output.String()
	if err := manager.SendControl("att_test", 41, "request.input", payload); err != nil {
		t.Fatal(err)
	}
	if output.String() != first {
		t.Fatalf("replayed command wrote to the guest twice: %q", output.String())
	}
	if !strings.Contains(first, `"command_id":41`) {
		t.Fatalf("guest control omitted durable command identity: %q", first)
	}
	if err := manager.SendControl("att_test", 41, "request.input", json.RawMessage(`{"data_utf8":"different"}`)); err == nil {
		t.Fatal("same command ID with different contents was accepted")
	}
}
