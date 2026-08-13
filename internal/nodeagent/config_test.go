package nodeagent

import "testing"

func TestConfigRejectsRelativeMachinePaths(t *testing.T) {
	config := Config{
		NodeID: "node", Pool: "local", ControlPlaneURL: "http://localhost:8080",
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "firecracker",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4", NetworkTap: "ampule-tap0",
		CheckpointLocalDir: "/objects", CheckpointCacheDir: "/cache",
	}
	if err := config.Validate(); err == nil {
		t.Fatal("relative Firecracker path must be rejected")
	}
}

func TestConfigRejectsRelativeModelRelaySocket(t *testing.T) {
	config := Config{
		NodeID: "node", Pool: "local", ControlPlaneURL: "http://localhost:8080",
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "/firecracker",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4", NetworkTap: "ampule-tap0",
		GuestSourceIP: "172.16.0.2", ModelRelaySocket: "relay.sock",
		CheckpointLocalDir: "/objects", CheckpointCacheDir: "/cache",
	}
	if err := config.Validate(); err == nil {
		t.Fatal("relative model relay socket must be rejected")
	}
}

func TestConfigRejectsInvalidGuestSourceIP(t *testing.T) {
	config := Config{
		NodeID: "node", Pool: "local", ControlPlaneURL: "http://localhost:8080",
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "/firecracker",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4", NetworkTap: "ampule-tap0",
		GuestSourceIP: "not-an-ip", ModelRelaySocket: "/run/ampule/model-relay.sock",
		CheckpointLocalDir: "/objects", CheckpointCacheDir: "/cache",
	}
	if err := config.Validate(); err == nil {
		t.Fatal("invalid guest source IP must be rejected")
	}
}

func TestConfigRejectsRelativeLocalCheckpointStorageWithoutBucket(t *testing.T) {
	config := Config{
		NodeID: "node", Pool: "local", ControlPlaneURL: "http://localhost:8080",
		LabRoot: "/lab", DataDir: "/data", FirecrackerPath: "/firecracker",
		KernelPath: "/kernel", GuestImagePath: "/guest.ext4", NetworkTap: "ampule-tap0",
		GuestSourceIP: "172.16.0.2", ModelRelaySocket: "/run/ampule/model-relay.sock",
		CheckpointCacheDir: "/cache", CheckpointLocalDir: "relative/objects",
	}
	if err := config.Validate(); err == nil {
		t.Fatal("relative local checkpoint object directory was accepted")
	}
}
