package nodeagent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
	"github.com/ampule-project/ampule/internal/identity"
)

var awsRegionPattern = regexp.MustCompile(`^[a-z]{2}(?:-gov)?-[a-z]+-[0-9]+$`)

type Config struct {
	NodeID                    string
	NodeIncarnationID         string
	Pool                      string
	Architecture              string
	ExecutionProfile          domain.ExecutionProfile
	ControlPlaneURL           string
	ControlPlaneAllowInsecure bool
	ControlPlaneCAPath        string
	EnrollmentMode            string
	BootstrapCredentialPath   string
	AWSRegion                 string
	AWSSTSEndpoint            string
	LabRoot                   string
	DataDir                   string
	FirecrackerPath           string
	FirecrackerLauncher       string
	JailerHelperPath          string
	JailerChrootBase          string
	KernelPath                string
	GuestImagePath            string
	GuestImageManifestPath    string
	NetworkTap                string
	GuestSourceIP             string
	PiModelsPath              string
	PiModelsJSON              []byte
	ModelRelaySocket          string
	MetricsAddress            string
	CheckpointEndpoint        string
	CheckpointBucket          string
	CheckpointRegion          string
	CheckpointPathStyle       bool
	CheckpointCreateBucket    bool
	RequireRemoteCheckpoints  bool
	CheckpointLocalDir        string
	CheckpointCacheDir        string
	CheckpointCacheGC         checkpointartifact.GCPolicy
	CheckpointCacheGCInterval time.Duration
	RetainAttemptLogs         bool
	CredentialsDirectory      string
}

func LoadConfig() (Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Config{}, err
	}
	labRoot := envOr("AMPULE_LAB_ROOT", filepath.Join(home, "microvm-lab"))
	checkpointPathStyle, err := envBool("AMPULE_CHECKPOINT_PATH_STYLE", false)
	if err != nil {
		return Config{}, err
	}
	checkpointCreateBucket, err := envBool("AMPULE_CHECKPOINT_CREATE_BUCKET", false)
	if err != nil {
		return Config{}, err
	}
	requireRemoteCheckpoints, err := envBool("AMPULE_REQUIRE_REMOTE_CHECKPOINTS", false)
	if err != nil {
		return Config{}, err
	}
	checkpointGCHigh, err := envInt("AMPULE_CHECKPOINT_CACHE_GC_HIGH_PERCENT", 85)
	if err != nil {
		return Config{}, err
	}
	checkpointGCLow, err := envInt("AMPULE_CHECKPOINT_CACHE_GC_LOW_PERCENT", 75)
	if err != nil {
		return Config{}, err
	}
	checkpointGCMaxBytes, err := envInt64("AMPULE_CHECKPOINT_CACHE_GC_MAX_BYTES", 20<<30)
	if err != nil {
		return Config{}, err
	}
	checkpointGCMinAge, err := envDuration("AMPULE_CHECKPOINT_CACHE_GC_MIN_AGE", 10*time.Minute)
	if err != nil {
		return Config{}, err
	}
	checkpointGCInterval, err := envDuration("AMPULE_CHECKPOINT_CACHE_GC_INTERVAL", 5*time.Minute)
	if err != nil {
		return Config{}, err
	}
	retainAttemptLogs, err := envBool("AMPULE_RETAIN_ATTEMPT_LOGS", true)
	if err != nil {
		return Config{}, err
	}
	dataDir := envOr("AMPULE_DATA_DIR", filepath.Join(home, ".local", "share", "ampule"))
	controlPlaneAllowInsecure, err := envBool("AMPULE_NODE_API_ALLOW_INSECURE", false)
	if err != nil {
		return Config{}, err
	}
	guestImagePath := envOr("AMPULE_GUEST_IMAGE_PATH", filepath.Join(labRoot, "images", "execution-plane-ubuntu-v0.7.3.ext4"))
	incarnationID := os.Getenv("AMPULE_NODE_INCARNATION_ID")
	if incarnationID == "" {
		incarnationID, err = identity.New("ninc")
		if err != nil {
			return Config{}, err
		}
	}
	config := Config{
		NodeID:                    envOr("AMPULE_NODE_ID", "local-lima"),
		NodeIncarnationID:         incarnationID,
		Pool:                      envOr("AMPULE_POOL", "local"),
		Architecture:              envOr("AMPULE_ARCHITECTURE", runtime.GOARCH),
		ControlPlaneURL:           envOr("AMPULE_CONTROL_PLANE_URL", "https://host.lima.internal:18081"),
		ControlPlaneAllowInsecure: controlPlaneAllowInsecure,
		ControlPlaneCAPath:        os.Getenv("AMPULE_NODE_API_CA_PATH"),
		EnrollmentMode:            envOr("AMPULE_NODE_ENROLLMENT_MODE", "local-psk"),
		BootstrapCredentialPath:   os.Getenv("AMPULE_NODE_BOOTSTRAP_CREDENTIAL_PATH"),
		AWSRegion:                 os.Getenv("AMPULE_AWS_REGION"),
		AWSSTSEndpoint:            os.Getenv("AMPULE_AWS_STS_ENDPOINT"),
		LabRoot:                   labRoot,
		DataDir:                   dataDir,
		FirecrackerPath:           envOr("AMPULE_FIRECRACKER_PATH", filepath.Join(labRoot, "bin", "firecracker")),
		FirecrackerLauncher:       envOr("AMPULE_FIRECRACKER_LAUNCHER", "direct"),
		JailerHelperPath:          envOr("AMPULE_JAILER_HELPER_PATH", "/usr/local/libexec/ampule-jailer-helper"),
		JailerChrootBase:          envOr("AMPULE_JAILER_CHROOT_BASE", "/srv/ampule/jailer"),
		KernelPath:                envOr("AMPULE_KERNEL_PATH", filepath.Join(labRoot, "artifacts", "vmlinux-6.1.155")),
		GuestImagePath:            guestImagePath,
		GuestImageManifestPath:    envOr("AMPULE_GUEST_IMAGE_MANIFEST_PATH", guestImagePath+".manifest.json"),
		NetworkTap:                envOr("AMPULE_NETWORK_TAP", "ampule-tap0"),
		GuestSourceIP:             envOr("AMPULE_GUEST_SOURCE_IP", "172.16.0.2"),
		PiModelsPath:              os.Getenv("AMPULE_PI_MODELS_PATH"),
		ModelRelaySocket:          envOr("AMPULE_MODEL_RELAY_CONTROL_SOCKET", "/run/ampule/model-relay.sock"),
		MetricsAddress:            envOr("AMPULE_NODE_METRICS_ADDRESS", "127.0.0.1:9091"),
		CheckpointEndpoint:        os.Getenv("AMPULE_CHECKPOINT_ENDPOINT"),
		CheckpointBucket:          os.Getenv("AMPULE_CHECKPOINT_BUCKET"),
		CheckpointRegion:          envOr("AMPULE_CHECKPOINT_REGION", "us-east-1"),
		CheckpointPathStyle:       checkpointPathStyle,
		CheckpointCreateBucket:    checkpointCreateBucket,
		RequireRemoteCheckpoints:  requireRemoteCheckpoints,
		CheckpointLocalDir:        envOr("AMPULE_CHECKPOINT_LOCAL_DIR", filepath.Join(dataDir, "checkpoints", "objects")),
		CheckpointCacheDir:        filepath.Join(dataDir, "checkpoints", "cache"),
		CheckpointCacheGC: checkpointartifact.GCPolicy{
			HighWatermarkPercent: checkpointGCHigh,
			LowWatermarkPercent:  checkpointGCLow,
			MaxBytes:             checkpointGCMaxBytes,
			MinAge:               checkpointGCMinAge,
		},
		CheckpointCacheGCInterval: checkpointGCInterval,
		RetainAttemptLogs:         retainAttemptLogs,
		CredentialsDirectory:      os.Getenv("CREDENTIALS_DIRECTORY"),
	}
	profile, err := loadExecutionProfile(config.KernelPath, config.GuestImagePath, config.GuestImageManifestPath, config.Architecture)
	if err != nil {
		return Config{}, err
	}
	config.ExecutionProfile = profile
	if config.PiModelsPath != "" {
		contents, err := os.ReadFile(config.PiModelsPath)
		if err != nil {
			return Config{}, fmt.Errorf("read Pi models file: %w", err)
		}
		if !json.Valid(contents) {
			return Config{}, fmt.Errorf("Pi models file is not valid JSON")
		}
		config.PiModelsJSON = contents
	}
	if err := config.Validate(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func (c Config) Validate() error {
	if c.NodeID == "" || c.NodeIncarnationID == "" || c.Pool == "" {
		return fmt.Errorf("node ID, node incarnation ID, and pool are required")
	}
	if strings.ContainsAny(c.NodeIncarnationID, "\r\n") || len(c.NodeIncarnationID) > 128 {
		return fmt.Errorf("invalid node incarnation ID")
	}
	if err := executionprofile.Validate(c.ExecutionProfile); err != nil {
		return fmt.Errorf("invalid execution profile: %w", err)
	}
	if c.ExecutionProfile.Architecture != c.Architecture {
		return fmt.Errorf("execution profile architecture %q does not match node architecture %q", c.ExecutionProfile.Architecture, c.Architecture)
	}
	if c.GuestSourceIP == "" {
		c.GuestSourceIP = "172.16.0.2"
	}
	if c.ModelRelaySocket == "" {
		c.ModelRelaySocket = "/run/ampule/model-relay.sock"
	}
	if c.NetworkTap == "" || net.ParseIP(c.GuestSourceIP) == nil {
		return fmt.Errorf("network TAP and valid guest source IP are required")
	}
	parsed, err := url.Parse(c.ControlPlaneURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawPath != "" ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return fmt.Errorf("invalid control-plane URL %q", c.ControlPlaneURL)
	}
	if parsed.Scheme == "http" && !c.ControlPlaneAllowInsecure {
		return fmt.Errorf("HTTP node control requires explicit AMPULE_NODE_API_ALLOW_INSECURE=true")
	}
	if c.ControlPlaneCAPath != "" && !filepath.IsAbs(c.ControlPlaneCAPath) {
		return fmt.Errorf("node API CA path must be absolute: %s", c.ControlPlaneCAPath)
	}
	switch c.EnrollmentMode {
	case "local-psk":
		if !filepath.IsAbs(c.BootstrapCredentialPath) {
			return fmt.Errorf("local node bootstrap credential path must be absolute: %s", c.BootstrapCredentialPath)
		}
	case "aws-sts-sigv4":
		if parsed.Scheme != "https" {
			return fmt.Errorf("AWS node enrollment requires HTTPS node control")
		}
		if c.BootstrapCredentialPath != "" {
			return fmt.Errorf("AWS node enrollment must not use a bootstrap credential")
		}
		if !awsRegionPattern.MatchString(c.AWSRegion) {
			return fmt.Errorf("valid AWS region is required for AWS node enrollment")
		}
		stsEndpoint, err := url.Parse(c.AWSSTSEndpoint)
		if err != nil || stsEndpoint.Scheme != "https" || stsEndpoint.Host == "" || stsEndpoint.User != nil ||
			stsEndpoint.Path != "" || stsEndpoint.RawPath != "" || stsEndpoint.RawQuery != "" ||
			stsEndpoint.Fragment != "" || stsEndpoint.Opaque != "" {
			return fmt.Errorf("AWS STS endpoint must be a clean HTTPS origin")
		}
		if c.AWSSTSEndpoint != "https://sts."+c.AWSRegion+".amazonaws.com" {
			return fmt.Errorf("AWS STS endpoint must be the canonical regional endpoint")
		}
	default:
		return fmt.Errorf("unsupported node enrollment mode %q", c.EnrollmentMode)
	}
	if !filepath.IsAbs(c.ModelRelaySocket) {
		return fmt.Errorf("model relay control socket must be absolute: %s", c.ModelRelaySocket)
	}
	metricsHost, _, err := net.SplitHostPort(c.MetricsAddress)
	if err != nil || net.ParseIP(metricsHost) == nil || !net.ParseIP(metricsHost).IsLoopback() {
		return fmt.Errorf("node metrics address must use a literal loopback IP and port: %s", c.MetricsAddress)
	}
	if !filepath.IsAbs(c.CheckpointCacheDir) {
		return fmt.Errorf("checkpoint cache directory must be absolute: %s", c.CheckpointCacheDir)
	}
	if err := c.CheckpointCacheGC.Validate(); err != nil {
		return fmt.Errorf("invalid checkpoint cache GC policy: %w", err)
	}
	if c.CheckpointCacheGCInterval <= 0 {
		return fmt.Errorf("checkpoint cache GC interval must be positive")
	}
	if c.CheckpointBucket == "" && !filepath.IsAbs(c.CheckpointLocalDir) {
		return fmt.Errorf("local checkpoint object directory must be absolute when S3 is not configured: %s", c.CheckpointLocalDir)
	}
	if c.RequireRemoteCheckpoints && c.CheckpointBucket == "" {
		return fmt.Errorf("remote checkpoint storage is required but AMPULE_CHECKPOINT_BUCKET is empty")
	}
	if c.CheckpointBucket == "" && (c.CheckpointEndpoint != "" || c.CheckpointCreateBucket) {
		return fmt.Errorf("checkpoint bucket is required when checkpoint storage is configured")
	}
	if c.CheckpointEndpoint != "" {
		endpoint, err := url.Parse(c.CheckpointEndpoint)
		if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil {
			return fmt.Errorf("invalid checkpoint endpoint %q", c.CheckpointEndpoint)
		}
	}
	for label, path := range map[string]string{
		"lab root": c.LabRoot, "data directory": c.DataDir, "Firecracker": c.FirecrackerPath,
		"kernel": c.KernelPath, "guest image": c.GuestImagePath,
		"guest image manifest": c.GuestImageManifestPath,
	} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%s path must be absolute: %s", label, path)
		}
	}
	switch c.FirecrackerLauncher {
	case "direct":
	case "jailer":
		if !filepath.IsAbs(c.JailerHelperPath) || !filepath.IsAbs(c.JailerChrootBase) {
			return fmt.Errorf("jailer helper and chroot base must use absolute paths")
		}
		if filepath.Clean(c.JailerChrootBase) == "/" {
			return fmt.Errorf("jailer chroot base cannot be the filesystem root")
		}
	default:
		return fmt.Errorf("unsupported Firecracker launcher %q", c.FirecrackerLauncher)
	}
	return nil
}

type guestImageManifest struct {
	ImageVersion      string `json:"image_version"`
	Architecture      string `json:"architecture"`
	GuestProtocol     string `json:"guest_protocol"`
	SupervisorVersion string `json:"supervisor_version"`
	WorkspaceFormat   string `json:"workspace_format"`
	Runtimes          struct {
		Pi struct {
			Version string `json:"version"`
		} `json:"pi"`
		ClaudeCode struct {
			Version string `json:"version"`
		} `json:"claude_code"`
	} `json:"runtimes"`
}

func loadExecutionProfile(kernelPath, imagePath, manifestPath, nodeArchitecture string) (domain.ExecutionProfile, error) {
	manifestContents, err := os.ReadFile(manifestPath)
	if err != nil {
		return domain.ExecutionProfile{}, fmt.Errorf("read guest image manifest: %w", err)
	}
	if len(manifestContents) > 1<<20 {
		return domain.ExecutionProfile{}, fmt.Errorf("guest image manifest exceeds 1 MiB")
	}
	var manifest guestImageManifest
	if err := json.Unmarshal(manifestContents, &manifest); err != nil {
		return domain.ExecutionProfile{}, fmt.Errorf("decode guest image manifest: %w", err)
	}
	if manifest.Architecture != nodeArchitecture {
		return domain.ExecutionProfile{}, fmt.Errorf("guest image architecture %q does not match node architecture %q", manifest.Architecture, nodeArchitecture)
	}

	imageDigest, err := fileSHA256(imagePath)
	if err != nil {
		return domain.ExecutionProfile{}, fmt.Errorf("hash guest image: %w", err)
	}
	kernelDigest, err := fileSHA256(kernelPath)
	if err != nil {
		return domain.ExecutionProfile{}, fmt.Errorf("hash guest kernel: %w", err)
	}

	profile, err := executionprofile.Seal(domain.ExecutionProfile{
		ID:                   "guest-v" + manifest.ImageVersion + "-" + manifest.Architecture,
		Architecture:         manifest.Architecture,
		GuestKernelDigest:    kernelDigest,
		GuestImageVersion:    manifest.ImageVersion,
		GuestImageDigest:     imageDigest,
		SupervisorVersion:    manifest.SupervisorVersion,
		GuestProtocolVersion: manifest.GuestProtocol,
		WorkspaceFormat:      manifest.WorkspaceFormat,
		HarnessVersions: map[string]string{
			"raw-process": "builtin-v1",
			"pi":          manifest.Runtimes.Pi.Version,
			"claude-code": manifest.Runtimes.ClaudeCode.Version,
		},
	})
	if err != nil {
		return domain.ExecutionProfile{}, fmt.Errorf("construct execution profile: %w", err)
	}
	if err := executionprofile.Validate(profile); err != nil {
		return domain.ExecutionProfile{}, fmt.Errorf("validate execution profile: %w", err)
	}
	return profile, nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", digest.Sum(nil)), nil
}

func envBool(name string, fallback bool) (bool, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return parsed, nil
}

func envInt(name string, fallback int) (int, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", name, err)
	}
	return parsed, nil
}

func envInt64(name string, fallback int64) (int64, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", name, err)
	}
	return parsed, nil
}

func envDuration(name string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration: %w", name, err)
	}
	return parsed, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
