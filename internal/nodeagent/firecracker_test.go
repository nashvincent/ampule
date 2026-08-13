package nodeagent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"
)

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
	manager := &Manager{config: Config{
		ClaudeBaseURL: "http://172.16.0.1:18082",
		ClaudeAPIKey:  "server-owned-dummy",
		ClaudeModel:   "claude-default",
	}}
	message, err := manager.buildStartMessage(StartPayload{
		SessionID: "ses_test", RequestID: "req_test", Harness: "claude-code",
		Input: json.RawMessage(`{"message":"continue","model":"claude-request-model"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, ok := message["claude_config"].(map[string]string)
	if !ok {
		t.Fatalf("claude_config = %#v, want map[string]string", message["claude_config"])
	}
	if provider["base_url"] != "http://172.16.0.1:18082" || provider["api_key"] != "server-owned-dummy" {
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
	manager := &Manager{config: Config{ClaudeBaseURL: "http://172.16.0.1:18082", ClaudeAPIKey: "server-owned-dummy"}}
	_, err := manager.buildStartMessage(StartPayload{
		Harness: "claude-code",
		Input:   json.RawMessage(`{"message":"continue","api_key":"public-secret"}`),
	})
	if err == nil {
		t.Fatal("public provider credential was accepted")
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
