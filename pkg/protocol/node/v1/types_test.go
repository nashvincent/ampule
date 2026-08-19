package nodev1

import (
	"encoding/json"
	"testing"
)

func TestCommandKindsAreClosedWithinVersion(t *testing.T) {
	for _, kind := range []CommandKind{
		CommandAttemptStart, CommandRequestInput, CommandRequestInputEOF,
		CommandAttemptStop, CommandCheckpointCreate,
	} {
		if !kind.Known() {
			t.Fatalf("known command %q was rejected", kind)
		}
	}
	if CommandKind("future.command").Known() {
		t.Fatal("unknown command became part of protocol v1")
	}
}

func TestCheckpointResultValidationIsStateDependent(t *testing.T) {
	valid := CheckpointResult{
		Generation: 1, State: "committed", WorkspaceManifestDigest: "sha256:manifest",
		WorkspaceManifestKey:  "workspace/manifests/sha256/manifest.json",
		WorkspaceObjectDigest: "sha256:object", WorkspaceObjectSizeBytes: 10,
	}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	valid.FailureCode = "mixed_result"
	if err := valid.Validate(); err == nil {
		t.Fatal("mixed committed and failed result was accepted")
	}
}

func TestAttemptStartRequiresValidNativeInput(t *testing.T) {
	payload := AttemptStart{AttemptID: "att_1", SessionID: "ses_1", RequestID: "req_1", Generation: 1, Harness: "raw-process", Input: json.RawMessage(`{"argv":["true"]}`)}
	if err := payload.Validate(); err != nil {
		t.Fatal(err)
	}
	payload.Input = json.RawMessage(`{"argv":`)
	if err := payload.Validate(); err == nil {
		t.Fatal("malformed native input was accepted")
	}
}
