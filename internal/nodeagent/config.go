package nodeagent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
)

type Config struct {
	NodeID          string
	Pool            string
	Architecture    string
	ControlPlaneURL string
	LabRoot         string
	DataDir         string
	FirecrackerPath string
	KernelPath      string
	GuestImagePath  string
	NetworkTap      string
	PiModelsPath    string
	PiModelsJSON    []byte
	ClaudeBaseURL   string
	ClaudeAPIKey    string
	ClaudeModel     string
}

func LoadConfig() (Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Config{}, err
	}
	labRoot := envOr("AMPULE_LAB_ROOT", filepath.Join(home, "microvm-lab"))
	config := Config{
		NodeID:          envOr("AMPULE_NODE_ID", "local-lima"),
		Pool:            envOr("AMPULE_POOL", "local"),
		Architecture:    envOr("AMPULE_ARCHITECTURE", runtime.GOARCH),
		ControlPlaneURL: envOr("AMPULE_CONTROL_PLANE_URL", "http://host.lima.internal:18080"),
		LabRoot:         labRoot,
		DataDir:         envOr("AMPULE_DATA_DIR", filepath.Join(home, ".local", "share", "ampule")),
		FirecrackerPath: envOr("AMPULE_FIRECRACKER_PATH", filepath.Join(labRoot, "bin", "firecracker")),
		KernelPath:      envOr("AMPULE_KERNEL_PATH", filepath.Join(labRoot, "artifacts", "vmlinux-6.1.155")),
		GuestImagePath:  envOr("AMPULE_GUEST_IMAGE_PATH", filepath.Join(labRoot, "images", "execution-plane-ubuntu-v0.7.0.ext4")),
		NetworkTap:      envOr("AMPULE_NETWORK_TAP", "ampule-tap0"),
		PiModelsPath:    os.Getenv("AMPULE_PI_MODELS_PATH"),
		ClaudeBaseURL:   envOr("AMPULE_CLAUDE_BASE_URL", "http://172.16.0.1:18082"),
		ClaudeAPIKey:    envOr("AMPULE_CLAUDE_API_KEY", "ampule-local-development-only"),
		ClaudeModel:     os.Getenv("AMPULE_CLAUDE_MODEL"),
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
	if c.NetworkTap == "" {
		return fmt.Errorf("network TAP is required")
	}
	parsed, err := url.Parse(c.ControlPlaneURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return fmt.Errorf("invalid control-plane URL %q", c.ControlPlaneURL)
	}
	if c.ClaudeBaseURL != "" {
		parsed, err := url.Parse(c.ClaudeBaseURL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return fmt.Errorf("invalid Claude base URL %q", c.ClaudeBaseURL)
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

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
