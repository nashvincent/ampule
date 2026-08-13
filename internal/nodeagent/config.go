package nodeagent

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
)

type Config struct {
	NodeID                 string
	Pool                   string
	Architecture           string
	ControlPlaneURL        string
	LabRoot                string
	DataDir                string
	FirecrackerPath        string
	KernelPath             string
	GuestImagePath         string
	NetworkTap             string
	GuestSourceIP          string
	PiModelsPath           string
	PiModelsJSON           []byte
	ModelRelaySocket       string
	CheckpointEndpoint     string
	CheckpointBucket       string
	CheckpointRegion       string
	CheckpointPathStyle    bool
	CheckpointCreateBucket bool
	CheckpointLocalDir     string
	CheckpointCacheDir     string
	CredentialsDirectory   string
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
	dataDir := envOr("AMPULE_DATA_DIR", filepath.Join(home, ".local", "share", "ampule"))
	config := Config{
		NodeID:                 envOr("AMPULE_NODE_ID", "local-lima"),
		Pool:                   envOr("AMPULE_POOL", "local"),
		Architecture:           envOr("AMPULE_ARCHITECTURE", runtime.GOARCH),
		ControlPlaneURL:        envOr("AMPULE_CONTROL_PLANE_URL", "http://host.lima.internal:18080"),
		LabRoot:                labRoot,
		DataDir:                dataDir,
		FirecrackerPath:        envOr("AMPULE_FIRECRACKER_PATH", filepath.Join(labRoot, "bin", "firecracker")),
		KernelPath:             envOr("AMPULE_KERNEL_PATH", filepath.Join(labRoot, "artifacts", "vmlinux-6.1.155")),
		GuestImagePath:         envOr("AMPULE_GUEST_IMAGE_PATH", filepath.Join(labRoot, "images", "execution-plane-ubuntu-v0.7.2.ext4")),
		NetworkTap:             envOr("AMPULE_NETWORK_TAP", "ampule-tap0"),
		GuestSourceIP:          envOr("AMPULE_GUEST_SOURCE_IP", "172.16.0.2"),
		PiModelsPath:           os.Getenv("AMPULE_PI_MODELS_PATH"),
		ModelRelaySocket:       envOr("AMPULE_MODEL_RELAY_CONTROL_SOCKET", "/run/ampule/model-relay.sock"),
		CheckpointEndpoint:     os.Getenv("AMPULE_CHECKPOINT_ENDPOINT"),
		CheckpointBucket:       os.Getenv("AMPULE_CHECKPOINT_BUCKET"),
		CheckpointRegion:       envOr("AMPULE_CHECKPOINT_REGION", "us-east-1"),
		CheckpointPathStyle:    checkpointPathStyle,
		CheckpointCreateBucket: checkpointCreateBucket,
		CheckpointLocalDir:     envOr("AMPULE_CHECKPOINT_LOCAL_DIR", filepath.Join(dataDir, "checkpoints", "objects")),
		CheckpointCacheDir:     filepath.Join(dataDir, "checkpoints", "cache"),
		CredentialsDirectory:   os.Getenv("CREDENTIALS_DIRECTORY"),
	}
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
	if c.NodeID == "" || c.Pool == "" {
		return fmt.Errorf("node ID and pool are required")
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
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("invalid control-plane URL %q", c.ControlPlaneURL)
	}
	if !filepath.IsAbs(c.ModelRelaySocket) {
		return fmt.Errorf("model relay control socket must be absolute: %s", c.ModelRelaySocket)
	}
	if !filepath.IsAbs(c.CheckpointCacheDir) {
		return fmt.Errorf("checkpoint cache directory must be absolute: %s", c.CheckpointCacheDir)
	}
	if c.CheckpointBucket == "" && !filepath.IsAbs(c.CheckpointLocalDir) {
		return fmt.Errorf("local checkpoint object directory must be absolute when S3 is not configured: %s", c.CheckpointLocalDir)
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
	} {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%s path must be absolute: %s", label, path)
		}
	}
	return nil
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

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
