package nodeagent

import "testing"

func TestConfigRejectsRelativeMachinePaths(t *testing.T) {
	config := Config{
		NodeID: "node", Pool: "local", ControlPlaneURL: "http://localhost:8080",
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "firecracker",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4", NetworkTap: "ampule-tap0",
	}
	if err := config.Validate(); err == nil {
		t.Fatal("relative Firecracker path must be rejected")
	}
}

func TestConfigRejectsInvalidClaudeBaseURL(t *testing.T) {
	config := Config{
		NodeID: "node", Pool: "local", ControlPlaneURL: "http://localhost:8080",
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "/firecracker",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4", NetworkTap: "ampule-tap0",
		ClaudeBaseURL: "file:///tmp/provider",
	}
	if err := config.Validate(); err == nil {
		t.Fatal("non-HTTP Claude base URL must be rejected")
	}
}
