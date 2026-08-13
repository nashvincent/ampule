package openapi

import (
	"os"
	"strings"
	"testing"
)

func TestPublicContractContainsFrozenResources(t *testing.T) {
	contents, err := os.ReadFile("v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	contract := string(contents)
	required := []string{
		"/sessions:",
		"/sessions/{session_id}/requests:",
		"/sessions/{session_id}/stream:",
		"/sessions/{session_id}/pause:",
		"/sessions/{session_id}/resume:",
	}
	for _, marker := range required {
		if !strings.Contains(contract, marker) {
			t.Errorf("contract is missing %s", marker)
		}
	}
}

func TestRemovedGenericSandboxSurfaceDoesNotReturn(t *testing.T) {
	contents, err := os.ReadFile("v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	contract := string(contents)
	forbidden := []string{"/exec:", "/files/", "/snapshots:", "/messages:"}
	for _, marker := range forbidden {
		if strings.Contains(contract, marker) {
			t.Errorf("contract unexpectedly contains removed surface %s", marker)
		}
	}
}

func TestAgentHarnessesAndNativeStreamChannelsAreDocumented(t *testing.T) {
	contents, err := os.ReadFile("v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	contract := string(contents)
	required := []string{
		"enum: [raw-process, pi, claude-code]",
		"anyOf:",
		"PiInput:",
		"ClaudeCodeInput:",
		"required: [message]",
		"model:",
		"thinking:",
		"model_route:",
		"ModelBinding:",
		"allowed_models:",
		"`event: harness`",
		"`event: lifecycle`",
	}
	for _, marker := range required {
		if !strings.Contains(contract, marker) {
			t.Errorf("agent harness contract is missing %s", marker)
		}
	}
}

func TestPublicModelBindingDoesNotExposeRouteTransportOrCredentials(t *testing.T) {
	contents, err := os.ReadFile("v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	contract := string(contents)
	start := strings.Index(contract, "    ModelBinding:")
	if start < 0 {
		t.Fatal("ModelBinding schema not found")
	}
	end := strings.Index(contract[start+1:], "\n    AgentRequest:")
	if end < 0 {
		t.Fatal("ModelBinding schema not found")
	}
	binding := contract[start : start+1+end]
	for _, forbidden := range []string{"upstream", "base_url", "credential", "api_key"} {
		if strings.Contains(binding, forbidden) {
			t.Errorf("public ModelBinding exposes %q", forbidden)
		}
	}
}

func TestTerminalRequestDocumentsPortableCheckpointBoundary(t *testing.T) {
	contents, err := os.ReadFile("v1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	contract := string(contents)
	for _, marker := range []string{
		"Latest atomically committed, portable workspace restore point",
		"a terminal state is published only",
		"workspace checkpoint is durably committed",
	} {
		if !strings.Contains(contract, marker) {
			t.Errorf("checkpoint durability contract is missing %q", marker)
		}
	}
}
