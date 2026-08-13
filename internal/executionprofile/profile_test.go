package executionprofile

import (
	"testing"

	"github.com/ampule-project/ampule/internal/domain"
)

func testProfile() domain.ExecutionProfile {
	return domain.ExecutionProfile{
		ID: "guest-v0.7.2-arm64", Architecture: "arm64",
		GuestKernelDigest:    "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		GuestImageVersion:    "0.7.2",
		GuestImageDigest:     "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SupervisorVersion:    "prototype-v0.7.2",
		GuestProtocolVersion: "vsock-jsonl-demo-v1",
		WorkspaceFormat:      "ext4-v1",
		HarnessVersions: map[string]string{
			"raw-process": "builtin-v1", "pi": "0.84.1", "claude-code": "2.1.227",
		},
	}
}

func TestSealIsDeterministicAndContentAddressed(t *testing.T) {
	first, err := Seal(testProfile())
	if err != nil {
		t.Fatal(err)
	}
	secondInput := testProfile()
	secondInput.HarnessVersions = map[string]string{
		"claude-code": "2.1.227", "raw-process": "builtin-v1", "pi": "0.84.1",
	}
	second, err := Seal(secondInput)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision != second.Revision {
		t.Fatalf("map insertion order changed revision: %q != %q", first.Revision, second.Revision)
	}
	if err := Validate(first); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsForgedRevision(t *testing.T) {
	profile, err := Seal(testProfile())
	if err != nil {
		t.Fatal(err)
	}
	profile.HarnessVersions["pi"] = "future"
	if err := Validate(profile); err == nil {
		t.Fatal("forged execution profile revision was accepted")
	}
}

func TestGuestKernelDigestChangesRevision(t *testing.T) {
	first, err := Seal(testProfile())
	if err != nil {
		t.Fatal(err)
	}
	changed := testProfile()
	changed.GuestKernelDigest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	second, err := Seal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision == second.Revision {
		t.Fatal("guest kernel bytes did not change execution profile revision")
	}
}

func TestSupportsUsesExplicitHarnessInventory(t *testing.T) {
	profile, _ := Seal(testProfile())
	if !Supports(profile, "claude-code") || Supports(profile, "codex") {
		t.Fatal("execution profile harness support is incorrect")
	}
}
