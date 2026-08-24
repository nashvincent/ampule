package postgres

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ampule-project/ampule/internal/domain"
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
		&domain.ModelBinding{RouteID: "pi-local", Revision: "sha256:test", Protocol: "openai-chat-completions", DefaultModel: "claude-sonnet-4-5", AllowedModels: []string{"claude-sonnet-4-5"}},
		nil,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	var command struct {
		Harness      string               `json:"harness"`
		Input        json.RawMessage      `json:"input"`
		ModelBinding *domain.ModelBinding `json:"model_binding"`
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
	if command.ModelBinding == nil || command.ModelBinding.RouteID != "pi-local" {
		t.Fatalf("model binding = %#v", command.ModelBinding)
	}
}

func TestMarshalAttemptStartIncludesClaudeCodeHarnessAndNativeInput(t *testing.T) {
	payload, err := marshalAttemptStart(
		"att_2", "ses_2", "req_2", 3, "claude-code",
		json.RawMessage(`{"message":"continue the implementation","model":"claude-sonnet-4-5"}`),
		&domain.ModelBinding{RouteID: "claude-local", Revision: "sha256:test", Protocol: "anthropic-messages", DefaultModel: "claude-sonnet-4-5", AllowedModels: []string{"claude-sonnet-4-5"}},
		nil,
		nil,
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

func TestMarshalAttemptStartOmitsBindingForRawProcess(t *testing.T) {
	payload, err := marshalAttemptStart("att_3", "ses_3", "req_3", 1, "raw-process", json.RawMessage(`{"argv":["true"]}`), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var command map[string]json.RawMessage
	if err := json.Unmarshal(payload, &command); err != nil {
		t.Fatal(err)
	}
	if _, exists := command["model_binding"]; exists {
		t.Fatal("raw-process command contains a model binding")
	}
}

func TestMarshalAttemptStartIncludesWorkspaceRestore(t *testing.T) {
	restore := &domain.WorkspaceRestore{
		CheckpointID: "chk_1", ManifestDigest: "sha256:manifest", ManifestKey: "manifests/sha256/manifest.json",
	}
	payload, err := marshalAttemptStart(
		"att_4", "ses_4", "req_4", 2, "raw-process",
		json.RawMessage(`{"argv":["true"]}`), nil, nil, restore,
	)
	if err != nil {
		t.Fatal(err)
	}
	var command struct {
		WorkspaceRestore *domain.WorkspaceRestore `json:"workspace_restore"`
	}
	if err := json.Unmarshal(payload, &command); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(command.WorkspaceRestore, restore) {
		t.Fatalf("workspace restore = %#v, want %#v", command.WorkspaceRestore, restore)
	}
}

func TestModelBindingRoundTrip(t *testing.T) {
	want := &domain.ModelBinding{RouteID: "claude", Revision: "sha256:test", Protocol: "anthropic-messages", DefaultModel: "sonnet", AllowedModels: []string{"haiku", "sonnet"}}
	encoded, err := encodeModelBinding(want)
	if err != nil {
		t.Fatal(err)
	}
	var got *domain.ModelBinding
	if err := decodeModelBinding(encoded.([]byte), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestCheckpointContentAddressValidation(t *testing.T) {
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if !validSHA256Digest(digest) {
		t.Fatal("valid SHA-256 digest was rejected")
	}
	if validSHA256Digest("sha256:not-a-digest") {
		t.Fatal("invalid SHA-256 digest was accepted")
	}
	if got, want := checkpointManifestKey(digest), "workspace/manifests/sha256/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.json"; got != want {
		t.Fatalf("manifest key = %q, want %q", got, want)
	}
}

func TestSessionCreateMatchesHarnessAndSemanticBinding(t *testing.T) {
	binding := &domain.ModelBinding{
		RouteID: "claude", Revision: "sha256:test", Protocol: "anthropic-messages",
		DefaultModel: "sonnet", AllowedModels: []string{"haiku", "sonnet"},
	}
	existing := domain.AgentSession{Harness: "claude-code", ExecutionPool: "local", ModelBinding: binding}
	copyOfBinding := *binding
	copyOfBinding.AllowedModels = append([]string(nil), binding.AllowedModels...)
	if !sessionCreateMatches(existing, "claude-code", "local", &copyOfBinding) {
		t.Fatal("equivalent create input did not match the stored session")
	}
	if sessionCreateMatches(existing, "pi", "local", &copyOfBinding) {
		t.Fatal("different harness matched the stored session")
	}
	if sessionCreateMatches(existing, "claude-code", "default", &copyOfBinding) {
		t.Fatal("different execution pool matched the stored session")
	}
	copyOfBinding.Revision = "sha256:different"
	if sessionCreateMatches(existing, "claude-code", "local", &copyOfBinding) {
		t.Fatal("different route revision matched the stored session")
	}
}
