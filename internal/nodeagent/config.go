package nodeagent

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
)

type Config struct {
	NodeID           string
	Pool             string
	Architecture     string
	ControlPlaneURL  string
	LabRoot          string
	DataDir          string
	FirecrackerPath  string
	KernelPath       string
	GuestImagePath   string
	NetworkTap       string
	GuestSourceIP    string
	PiModelsPath     string
	PiModelsJSON     []byte
	ModelRelaySocket string
}

func LoadConfig() (Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Config{}, err
	}
	labRoot := envOr("AMPULE_LAB_ROOT", filepath.Join(home, "microvm-lab"))
	config := Config{
		NodeID:           envOr("AMPULE_NODE_ID", "local-lima"),
		Pool:             envOr("AMPULE_POOL", "local"),
		Architecture:     envOr("AMPULE_ARCHITECTURE", runtime.GOARCH),
		ControlPlaneURL:  envOr("AMPULE_CONTROL_PLANE_URL", "http://host.lima.internal:18080"),
		LabRoot:          labRoot,
		DataDir:          envOr("AMPULE_DATA_DIR", filepath.Join(home, ".local", "share", "ampule")),
		FirecrackerPath:  envOr("AMPULE_FIRECRACKER_PATH", filepath.Join(labRoot, "bin", "firecracker")),
		KernelPath:       envOr("AMPULE_KERNEL_PATH", filepath.Join(labRoot, "artifacts", "vmlinux-6.1.155")),
		GuestImagePath:   envOr("AMPULE_GUEST_IMAGE_PATH", filepath.Join(labRoot, "images", "execution-plane-ubuntu-v0.7.2.ext4")),
		NetworkTap:       envOr("AMPULE_NETWORK_TAP", "ampule-tap0"),
		GuestSourceIP:    envOr("AMPULE_GUEST_SOURCE_IP", "172.16.0.2"),
		PiModelsPath:     os.Getenv("AMPULE_PI_MODELS_PATH"),
		ModelRelaySocket: envOr("AMPULE_MODEL_RELAY_CONTROL_SOCKET", "/run/ampule/model-relay.sock"),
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

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
