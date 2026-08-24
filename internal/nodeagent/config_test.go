package nodeagent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
)

func validTestConfig(t *testing.T) Config {
	t.Helper()
	bootstrapPath := filepath.Join(t.TempDir(), "node-bootstrap")
	if err := os.WriteFile(bootstrapPath, []byte("ampule-local-node-bootstrap-test-only"), 0o600); err != nil {
		t.Fatal(err)
	}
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
		ExecutionProfile: profile, ControlPlaneURL: "http://localhost:8080", ControlPlaneAllowInsecure: true,
		EnrollmentMode: "local-psk", BootstrapCredentialPath: bootstrapPath,
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "/firecracker", FirecrackerLauncher: "direct",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4",
		GuestImageManifestPath: "/guest.ext4.manifest.json", NetworkTap: "ampule-tap0",
		GuestSourceIP: "172.16.0.2", ModelRelaySocket: "/run/ampule/model-relay.sock",
		MetricsAddress:     "127.0.0.1:9091",
		CheckpointLocalDir: "/objects", CheckpointCacheDir: "/cache",
		CheckpointCacheGC: checkpointartifact.GCPolicy{
			HighWatermarkPercent: 85, LowWatermarkPercent: 75,
			MaxBytes: 1 << 30, MinAge: time.Minute,
		},
		CheckpointCacheGCInterval: time.Minute,
	}
}

func TestConfigRequiresExplicitInsecureNodeTransport(t *testing.T) {
	config := validTestConfig(t)
	config.ControlPlaneAllowInsecure = false
	if err := config.Validate(); err == nil {
		t.Fatal("HTTP node control was accepted without explicit insecure mode")
	}
}

func TestConfigRejectsNodeControlURLThatIsNotACleanOrigin(t *testing.T) {
	for _, value := range []string{
		"https://user:password@example.com", "https://example.com/internal", "https://example.com?token=x", "https://example.com#fragment",
	} {
		config := validTestConfig(t)
		config.ControlPlaneURL = value
		config.ControlPlaneAllowInsecure = false
		if err := config.Validate(); err == nil {
			t.Fatalf("node control URL %q was accepted", value)
		}
	}
}

func TestConfigRequiresEnrollmentCredentialOnlyForLocalMode(t *testing.T) {
	config := validTestConfig(t)
	config.BootstrapCredentialPath = ""
	if err := config.Validate(); err == nil {
		t.Fatal("local enrollment without a credential path was accepted")
	}
}

func TestConfigAcceptsAWSSTSSigV4WithoutBootstrapCredential(t *testing.T) {
	config := validTestConfig(t)
	config.ControlPlaneURL = "https://nodes.ampule.example"
	config.ControlPlaneAllowInsecure = false
	config.EnrollmentMode = "aws-sts-sigv4"
	config.BootstrapCredentialPath = ""
	config.AWSRegion = "us-east-1"
	config.AWSSTSEndpoint = "https://sts.us-east-1.amazonaws.com"
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConfigRejectsUnsafeAWSSTSEnrollmentConfiguration(t *testing.T) {
	tests := map[string]func(*Config){
		"insecure control plane": func(config *Config) {
			config.ControlPlaneURL = "http://nodes.ampule.example"
			config.ControlPlaneAllowInsecure = true
		},
		"bootstrap credential": func(config *Config) { config.BootstrapCredentialPath = "/run/secret" },
		"missing region":       func(config *Config) { config.AWSRegion = "" },
		"insecure STS":         func(config *Config) { config.AWSSTSEndpoint = "http://sts.us-east-1.amazonaws.com" },
		"STS path":             func(config *Config) { config.AWSSTSEndpoint = "https://sts.us-east-1.amazonaws.com/path" },
		"STS credentials":      func(config *Config) { config.AWSSTSEndpoint = "https://key:secret@sts.us-east-1.amazonaws.com" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			config := validTestConfig(t)
			config.ControlPlaneURL = "https://nodes.ampule.example"
			config.ControlPlaneAllowInsecure = false
			config.EnrollmentMode = "aws-sts-sigv4"
			config.BootstrapCredentialPath = ""
			config.AWSRegion = "us-east-1"
			config.AWSSTSEndpoint = "https://sts.us-east-1.amazonaws.com"
			mutate(&config)
			if err := config.Validate(); err == nil {
				t.Fatal("unsafe AWS enrollment configuration was accepted")
			}
		})
	}
}

func TestConfigRejectsNonLoopbackMetricsAddress(t *testing.T) {
	config := validTestConfig(t)
	config.MetricsAddress = "0.0.0.0:9091"
	if err := config.Validate(); err == nil {
		t.Fatal("non-loopback node metrics listener was accepted")
	}
}

func TestConfigRejectsInvalidCacheGCPolicy(t *testing.T) {
	config := validTestConfig(t)
	config.CheckpointCacheGC.LowWatermarkPercent = config.CheckpointCacheGC.HighWatermarkPercent
	if err := config.Validate(); err == nil {
		t.Fatal("invalid cache GC watermarks were accepted")
	}
	config = validTestConfig(t)
	config.CheckpointCacheGCInterval = 0
	if err := config.Validate(); err == nil {
		t.Fatal("zero cache GC interval was accepted")
	}
}

func TestConfigRejectsRelativeMachinePaths(t *testing.T) {
	config := validTestConfig(t)
	config.FirecrackerPath = "firecracker"
	if err := config.Validate(); err == nil {
		t.Fatal("relative Firecracker path must be rejected")
	}
}

func TestConfigRequiresPinnedAbsoluteJailerBoundary(t *testing.T) {
	config := validTestConfig(t)
	config.FirecrackerLauncher = "jailer"
	config.JailerHelperPath = "/usr/local/libexec/ampule-jailer-helper"
	config.JailerChrootBase = "/srv/ampule/jailer"
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Config){
		"relative helper": func(value *Config) { value.JailerHelperPath = "helper" },
		"root chroot":     func(value *Config) { value.JailerChrootBase = "/" },
		"unknown mode":    func(value *Config) { value.FirecrackerLauncher = "sudo-firecracker" },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := config
			mutate(&candidate)
			if err := candidate.Validate(); err == nil {
				t.Fatal("unsafe launcher configuration was accepted")
			}
		})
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

func TestConfigFailsClosedWhenRemoteCheckpointsAreRequired(t *testing.T) {
	config := validTestConfig(t)
	config.RequireRemoteCheckpoints = true
	if err := config.Validate(); err == nil {
		t.Fatal("required remote checkpoint storage accepted a local filesystem store")
	}
	config.CheckpointBucket = "organization-ampule-checkpoints"
	if err := config.Validate(); err != nil {
		t.Fatalf("remote checkpoint bucket was rejected: %v", err)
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
	bootstrapPath := filepath.Join(tempDir, "node-bootstrap")
	if err := os.WriteFile(bootstrapPath, []byte("ampule-local-node-bootstrap-test-only"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AMPULE_NODE_ENROLLMENT_MODE", "local-psk")
	t.Setenv("AMPULE_NODE_BOOTSTRAP_CREDENTIAL_PATH", bootstrapPath)
	t.Setenv("AMPULE_NODE_API_ALLOW_INSECURE", "true")
	t.Setenv("AMPULE_CONTROL_PLANE_URL", "http://127.0.0.1:18081")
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
	if config.CheckpointCacheGC.HighWatermarkPercent != 85 ||
		config.CheckpointCacheGC.LowWatermarkPercent != 75 ||
		config.CheckpointCacheGC.MaxBytes != 20<<30 ||
		config.CheckpointCacheGC.MinAge != 10*time.Minute ||
		config.CheckpointCacheGCInterval != 5*time.Minute {
		t.Fatalf("checkpoint cache GC defaults = %+v every %s", config.CheckpointCacheGC, config.CheckpointCacheGCInterval)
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
