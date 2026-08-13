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
		"provider:",
		"model:",
		"thinking:",
		"`event: harness`",
		"`event: lifecycle`",
	}
	for _, marker := range required {
		if !strings.Contains(contract, marker) {
			t.Errorf("agent harness contract is missing %s", marker)
		}
	}
}
