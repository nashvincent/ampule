package controlplane

import (
	"bytes"
	"encoding/json"
	"testing"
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
		{"provider and model", `{"message":"continue","provider":"anthropic","model":"claude-sonnet-4-5","thinking":"high"}`, false},
		{"missing message", `{"provider":"anthropic"}`, true},
		{"blank message", `{"message":"  "}`, true},
		{"invalid thinking", `{"message":"continue","thinking":"enormous"}`, true},
		{"max thinking", `{"message":"continue","thinking":"max"}`, false},
		{"unknown field", `{"message":"continue","temperature":0.2}`, true},
		{"not an object", `["continue"]`, true},
		{"null", `null`, true},
		{"wrong provider type", `{"message":"continue","provider":7}`, true},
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
