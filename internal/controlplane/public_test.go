package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/ampule-project/ampule/internal/domain"
)

func TestValidateRawProcessInput(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"valid", `{"argv":["/bin/sh","-lc","echo hi"],"cwd":"/workspace"}`, false},
		{"default cwd", `{"argv":["true"]}`, false},
		{"empty argv", `{"argv":[]}`, true},
		{"host cwd", `{"argv":["true"],"cwd":"/etc"}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRawProcessInput(json.RawMessage(tt.input))
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateRawProcessInput() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestWriteSSEEventUsesSeparateHarnessAndLifecycleEventNames(t *testing.T) {
	tests := []struct {
		name     string
		sequence int64
		channel  string
		payload  string
		want     string
	}{
		{
			name:     "native Pi record",
			sequence: 41,
			channel:  "harness",
			payload:  `{"type":"message_end"}`,
			want:     "id: 41\nevent: harness\ndata: {\"type\":\"message_end\"}\n\n",
		},
		{
			name:     "Ampule lifecycle record",
			sequence: 42,
			channel:  "lifecycle",
			payload:  `{"sequence":3,"event":"run.exited","exit_code":0}`,
			want:     "id: 42\nevent: lifecycle\ndata: {\"sequence\":3,\"event\":\"run.exited\",\"exit_code\":0}\n\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := writeSSEEvent(&output, tt.sequence, tt.channel, json.RawMessage(tt.payload)); err != nil {
				t.Fatal(err)
			}
			if output.String() != tt.want {
				t.Fatalf("SSE record = %q, want %q", output.String(), tt.want)
			}
		})
	}
}

func TestValidatePiInput(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"message only", `{"message":"inspect the repository"}`, false},
		{"model and thinking", `{"message":"continue","model":"claude-sonnet-4-5","thinking":"high"}`, false},
		{"missing message", `{"model":"claude-sonnet-4-5"}`, true},
		{"blank message", `{"message":"  "}`, true},
		{"invalid thinking", `{"message":"continue","thinking":"enormous"}`, true},
		{"max thinking", `{"message":"continue","thinking":"max"}`, false},
		{"unknown field", `{"message":"continue","temperature":0.2}`, true},
		{"not an object", `["continue"]`, true},
		{"null", `null`, true},
		{"provider is server owned", `{"message":"continue","provider":"anthropic"}`, true},
		{"message NUL", `{"message":"continue\u0000now"}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePiInput(json.RawMessage(tt.input))
			if (err != nil) != tt.wantErr {
				t.Fatalf("validatePiInput() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateClaudeCodeInput(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"message only", `{"message":"inspect the repository"}`, false},
		{"optional model", `{"message":"continue","model":"claude-sonnet-4-5"}`, false},
		{"missing message", `{"model":"claude-sonnet-4-5"}`, true},
		{"blank message", `{"message":"  "}`, true},
		{"unknown field", `{"message":"continue","permission_mode":"bypassPermissions"}`, true},
		{"not an object", `["continue"]`, true},
		{"null", `null`, true},
		{"wrong model type", `{"message":"continue","model":7}`, true},
		{"null model", `{"message":"continue","model":null}`, true},
		{"blank optional model", `{"message":"continue","model":"  "}`, true},
		{"message NUL", `{"message":"continue\u0000now"}`, true},
		{"model NUL", `{"message":"continue","model":"claude\u0000model"}`, true},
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

func TestValidateRequestedModelUsesImmutableSessionBinding(t *testing.T) {
	session := domain.AgentSession{
		Harness: "claude-code",
		ModelBinding: &domain.ModelBinding{
			RouteID: "corp-claude", AllowedModels: []string{"claude-haiku", "claude-sonnet"},
		},
	}
	for _, test := range []struct {
		name, input string
		wantErr     bool
	}{
		{"default model", `{"message":"continue"}`, false},
		{"allowed model", `{"message":"continue","model":"claude-sonnet"}`, false},
		{"forbidden model", `{"message":"continue","model":"claude-opus"}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateRequestedModel(session, json.RawMessage(test.input))
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestListHarnessesAdvertisesClaudeCodeNativeDurableSessions(t *testing.T) {
	response := httptest.NewRecorder()
	(&Server{}).listHarnesses(response, httptest.NewRequest("GET", "/v1/harnesses", nil))
	if response.Code != 200 {
		t.Fatalf("status = %d, want 200", response.Code)
	}
	var body struct {
		Items []struct {
			ID             string `json:"id"`
			Available      bool   `json:"available"`
			NativeStream   string `json:"native_stream"`
			DurableSession bool   `json:"durable_session"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, harness := range body.Items {
		if harness.ID == "claude-code" {
			if !harness.Available || harness.NativeStream != "jsonl" || !harness.DurableSession {
				t.Fatalf("Claude Code metadata = %#v", harness)
			}
			return
		}
	}
	t.Fatal("Claude Code harness is missing")
}

func TestServerOwnedDefaultExecutionPool(t *testing.T) {
	server := New(nil, nil, nil)
	if server.defaultExecutionPool != "local" {
		t.Fatalf("default execution pool = %q, want local", server.defaultExecutionPool)
	}
	if err := server.SetDefaultExecutionPool("aws-default"); err != nil {
		t.Fatal(err)
	}
	if server.defaultExecutionPool != "aws-default" {
		t.Fatalf("configured execution pool = %q", server.defaultExecutionPool)
	}
	for _, invalid := range []string{"", "UPPER", "bad/pool", "-leading"} {
		if err := server.SetDefaultExecutionPool(invalid); err == nil {
			t.Fatalf("invalid execution pool %q was accepted", invalid)
		}
	}
}
