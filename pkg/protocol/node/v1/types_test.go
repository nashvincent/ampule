package nodev1

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestChallengeRequestAcceptsOnlyAWSSigV4(t *testing.T) {
	valid := ChallengeRequest{NodeID: "node-1", IncarnationID: "ninc-1", Pool: "aws", Attestation: AttestationAWSSigV4}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	valid.Attestation = AttestationLocalPSK
	if err := valid.Validate(); err == nil {
		t.Fatal("local bootstrap unexpectedly received an enrollment challenge")
	}
	valid.Attestation = AttestationAWSSigV4
	valid.Pool = strings.Repeat("x", 256)
	if err := valid.Validate(); err == nil {
		t.Fatal("oversized challenge identity was accepted")
	}
}

func TestChallengeResponseValidation(t *testing.T) {
	response := ChallengeResponse{ChallengeID: "ench_1", Challenge: "opaque", ExpiresAt: time.Now().Add(time.Minute), ProtocolVersion: Version}
	if err := response.Validate(); err != nil {
		t.Fatal(err)
	}
	response.Challenge = ""
	if err := response.Validate(); err == nil {
		t.Fatal("empty challenge was accepted")
	}
}

func TestEnrollmentAttestationProofIsTypeDependent(t *testing.T) {
	base := EnrollRequest{NodeID: "node-1", IncarnationID: "ninc-1", Pool: "aws"}
	base.Attestation = EnrollmentAttestation{Type: AttestationLocalPSK, AWSSigV4: &AWSSigV4Proof{}}
	if err := base.Validate(); err == nil {
		t.Fatal("local PSK enrollment accepted an AWS proof")
	}
	base.Attestation = EnrollmentAttestation{Type: AttestationAWSSigV4, AWSSigV4: &AWSSigV4Proof{
		ChallengeID: "ench_1", PresignedURL: "https://sts.amazonaws.com/", SignedHeaders: map[string][]string{"x-ampule-challenge": {"opaque"}},
	}}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	base.Attestation.AWSSigV4.SignedHeaders = nil
	if err := base.Validate(); err == nil {
		t.Fatal("AWS enrollment without signed headers was accepted")
	}
	base.Attestation.AWSSigV4.SignedHeaders = map[string][]string{
		"x-one": {strings.Repeat("a", 8192), strings.Repeat("b", 8192), strings.Repeat("c", 8192), strings.Repeat("d", 8192)},
		"x-two": {strings.Repeat("e", 8192), strings.Repeat("f", 8192), strings.Repeat("g", 8192), strings.Repeat("h", 8192), "overflow"},
	}
	if err := base.Validate(); err == nil {
		t.Fatal("oversized aggregate AWS signed headers were accepted")
	}
}

func TestCommandKindsAreClosedWithinVersion(t *testing.T) {
	for _, kind := range []CommandKind{
		CommandAttemptStart, CommandRequestInput, CommandRequestInputEOF,
		CommandAttemptStop, CommandAttemptFail, CommandCheckpointCreate,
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
