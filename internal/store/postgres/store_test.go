package postgres

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestSameJSONIgnoresObjectFormatting(t *testing.T) {
	left := []byte(`{"input":{"argv":["true"],"cwd":"/workspace"}}`)
	right := []byte(`{ "input": { "cwd": "/workspace", "argv": ["true"] } }`)
	if !sameJSON(left, right) {
		t.Fatal("semantically equal JSON was treated as different")
	}
	if sameJSON(left, []byte(`{"input":{"argv":["false"]}}`)) {
		t.Fatal("different JSON was treated as equal")
	}
}

func TestStreamRecordPreservesHarnessNativePayload(t *testing.T) {
	envelope := json.RawMessage(`{"sequence":7,"event":"harness.native","payload": { "type": "message_end", "usage": {"input": 1} }}`)
	event, err := decodeGuestEvent(envelope)
	if err != nil {
		t.Fatal(err)
	}
	channel, payload, err := streamRecord(event, envelope)
	if err != nil {
		t.Fatal(err)
	}
	if channel != "harness" {
		t.Fatalf("channel = %q, want harness", channel)
	}
	want := []byte(`{ "type": "message_end", "usage": {"input": 1} }`)
	if !bytes.Equal(payload, want) {
		t.Fatalf("payload = %s, want exact bytes %s", payload, want)
	}
}

func TestStreamRecordKeepsAmpuleLifecycleEnvelope(t *testing.T) {
	envelope := json.RawMessage(`{"sequence":8,"event":"run.started","run_id":"req_1"}`)
	event, err := decodeGuestEvent(envelope)
	if err != nil {
		t.Fatal(err)
	}
	channel, payload, err := streamRecord(event, envelope)
	if err != nil {
		t.Fatal(err)
	}
	if channel != "lifecycle" {
		t.Fatalf("channel = %q, want lifecycle", channel)
	}
	if !bytes.Equal(payload, envelope) {
		t.Fatalf("lifecycle envelope changed: got %s, want %s", payload, envelope)
	}
}

func TestStreamRecordRejectsMissingHarnessPayload(t *testing.T) {
	event, err := decodeGuestEvent(json.RawMessage(`{"sequence":9,"event":"harness.native"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := streamRecord(event, nil); err == nil {
		t.Fatal("missing harness payload was accepted")
	}
}

func TestMarshalAttemptStartIncludesPiHarnessAndNativeInput(t *testing.T) {
	payload, err := marshalAttemptStart(
		"att_1", "ses_1", "req_1", 2, "pi",
		json.RawMessage(`{"message":"inspect this repository","provider":"anthropic","model":"claude-sonnet-4-5"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	var command struct {
		Harness string          `json:"harness"`
		Input   json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(payload, &command); err != nil {
		t.Fatal(err)
	}
	if command.Harness != "pi" {
		t.Fatalf("harness = %q, want pi", command.Harness)
	}
	if !sameJSON(command.Input, []byte(`{"message":"inspect this repository","provider":"anthropic","model":"claude-sonnet-4-5"}`)) {
		t.Fatalf("native Pi input changed: %s", command.Input)
	}
}

func TestMarshalAttemptStartIncludesClaudeCodeHarnessAndNativeInput(t *testing.T) {
	payload, err := marshalAttemptStart(
		"att_2", "ses_2", "req_2", 3, "claude-code",
		json.RawMessage(`{"message":"continue the implementation","model":"claude-sonnet-4-5"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	var command struct {
		Harness string          `json:"harness"`
		Input   json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(payload, &command); err != nil {
		t.Fatal(err)
	}
	if command.Harness != "claude-code" {
		t.Fatalf("harness = %q, want claude-code", command.Harness)
	}
	if !sameJSON(command.Input, []byte(`{"message":"continue the implementation","model":"claude-sonnet-4-5"}`)) {
		t.Fatalf("native Claude Code input changed: %s", command.Input)
	}
}
