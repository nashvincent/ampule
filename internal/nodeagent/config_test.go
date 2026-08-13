package nodeagent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
)

func validTestConfig(t *testing.T) Config {
	t.Helper()
	profile, err := executionprofile.Seal(domain.ExecutionProfile{
		ID: "guest-v0.7.2-arm64", Architecture: "arm64",
		GuestKernelDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		GuestImageVersion: "0.7.2",
		GuestImageDigest:  "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SupervisorVersion: "prototype-v0.7.2", GuestProtocolVersion: "vsock-jsonl-demo-v1",
		WorkspaceFormat: "ext4-v1", HarnessVersions: map[string]string{
			"raw-process": "builtin-v1", "pi": "0.84.1", "claude-code": "2.1.227",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		NodeID: "node", NodeIncarnationID: "ninc_test", Pool: "local", Architecture: "arm64",
		ExecutionProfile: profile, ControlPlaneURL: "http://localhost:8080",
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "/firecracker",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4",
		GuestImageManifestPath: "/guest.ext4.manifest.json", NetworkTap: "ampule-tap0",
		GuestSourceIP: "172.16.0.2", ModelRelaySocket: "/run/ampule/model-relay.sock",
		CheckpointLocalDir: "/objects", CheckpointCacheDir: "/cache",
	}
}

func TestConfigRejectsRelativeMachinePaths(t *testing.T) {
	config := validTestConfig(t)
	config.FirecrackerPath = "firecracker"
	if err := config.Validate(); err == nil {
		t.Fatal("relative Firecracker path must be rejected")
	}
}

func TestConfigRejectsRelativeModelRelaySocket(t *testing.T) {
	config := validTestConfig(t)
	config.ModelRelaySocket = "relay.sock"
	if err := config.Validate(); err == nil {
		t.Fatal("relative model relay socket must be rejected")
	}
}

func TestConfigRejectsInvalidGuestSourceIP(t *testing.T) {
	config := validTestConfig(t)
	config.GuestSourceIP = "not-an-ip"
	if err := config.Validate(); err == nil {
		t.Fatal("invalid guest source IP must be rejected")
	}
}

func TestConfigRejectsRelativeLocalCheckpointStorageWithoutBucket(t *testing.T) {
	config := validTestConfig(t)
	config.CheckpointLocalDir = "relative/objects"
	if err := config.Validate(); err == nil {
		t.Fatal("relative local checkpoint object directory was accepted")
	}
}

func TestLoadConfigBuildsProfileFromManifestAndActualImage(t *testing.T) {
	tempDir := t.TempDir()
	imagePath := filepath.Join(tempDir, "guest.ext4")
	manifestPath := imagePath + ".manifest.json"
	imageContents := []byte("actual immutable guest image bytes")
	kernelPath := filepath.Join(tempDir, "kernel")
	kernelContents := []byte("actual guest kernel bytes")
	if err := os.WriteFile(imagePath, imageContents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kernelPath, kernelContents, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "image_version":"0.7.2",
  "architecture":"arm64",
  "guest_protocol":"vsock-jsonl-demo-v1",
  "supervisor_version":"prototype-v0.7.2",
  "workspace_format":"ext4-v1",
  "runtimes":{"pi":{"version":"0.84.1"},"claude_code":{"version":"2.1.227"}}
}`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AMPULE_LAB_ROOT", tempDir)
	t.Setenv("AMPULE_DATA_DIR", filepath.Join(tempDir, "data"))
	t.Setenv("AMPULE_FIRECRACKER_PATH", filepath.Join(tempDir, "firecracker"))
	t.Setenv("AMPULE_KERNEL_PATH", kernelPath)
	t.Setenv("AMPULE_GUEST_IMAGE_PATH", imagePath)
	t.Setenv("AMPULE_GUEST_IMAGE_MANIFEST_PATH", manifestPath)
	t.Setenv("AMPULE_ARCHITECTURE", "arm64")
	t.Setenv("AMPULE_NODE_INCARNATION_ID", "ninc_test_override")
	t.Setenv("AMPULE_PI_MODELS_PATH", "")
	t.Setenv("AMPULE_CHECKPOINT_ENDPOINT", "")
	t.Setenv("AMPULE_CHECKPOINT_BUCKET", "")
	t.Setenv("AMPULE_CHECKPOINT_CREATE_BUCKET", "false")

	config, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	wantImageDigest := sha256.Sum256(imageContents)
	if config.ExecutionProfile.GuestImageDigest != fmt.Sprintf("sha256:%x", wantImageDigest) {
		t.Fatalf("guest image digest = %q", config.ExecutionProfile.GuestImageDigest)
	}
	wantKernelDigest := sha256.Sum256(kernelContents)
	if config.ExecutionProfile.GuestKernelDigest != fmt.Sprintf("sha256:%x", wantKernelDigest) {
		t.Fatalf("guest kernel digest = %q", config.ExecutionProfile.GuestKernelDigest)
	}
	if config.NodeIncarnationID != "ninc_test_override" {
		t.Fatalf("node incarnation = %q", config.NodeIncarnationID)
	}
	if config.ExecutionProfile.ID != "guest-v0.7.2-arm64" ||
		config.ExecutionProfile.HarnessVersions["raw-process"] != "builtin-v1" ||
		config.ExecutionProfile.HarnessVersions["pi"] != "0.84.1" ||
		config.ExecutionProfile.HarnessVersions["claude-code"] != "2.1.227" {
		t.Fatalf("execution profile = %#v", config.ExecutionProfile)
	}
	if err := executionprofile.Validate(config.ExecutionProfile); err != nil {
		t.Fatal(err)
	}
}

func TestLoadExecutionProfileRejectsArchitectureMismatch(t *testing.T) {
	tempDir := t.TempDir()
	kernelPath := filepath.Join(tempDir, "vmlinux")
	imagePath := filepath.Join(tempDir, "guest.ext4")
	manifestPath := imagePath + ".manifest.json"
	if err := os.WriteFile(imagePath, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kernelPath, []byte("kernel"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "image_version":"0.7.2",
  "architecture":"amd64",
  "guest_protocol":"vsock-jsonl-demo-v1",
  "supervisor_version":"prototype-v0.7.2",
  "workspace_format":"ext4-v1",
  "runtimes":{"pi":{"version":"0.84.1"},"claude_code":{"version":"2.1.227"}}
}`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadExecutionProfile(kernelPath, imagePath, manifestPath, "arm64"); err == nil {
		t.Fatal("architecture mismatch was accepted")
	}
}

func TestConfigRejectsForgedExecutionProfile(t *testing.T) {
	config := validTestConfig(t)
	config.ExecutionProfile.HarnessVersions["pi"] = "future"
	if err := config.Validate(); err == nil {
		t.Fatal("forged execution profile was accepted")
	}
}
