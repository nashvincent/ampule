package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestStatusMergePatchExplicitlyClearsNullableAndZeroFields(t *testing.T) {
	var patch map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.Header.Get("Content-Type") != "application/merge-patch+json" {
			t.Errorf("unexpected request %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"metadata":{"name":"pool-a","uid":"uid-a","resourceVersion":"2"},"status":{}}`))
	}))
	defer server.Close()
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte("test-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := &kubeClient{baseURL: server.URL, tokenPath: tokenPath, client: server.Client()}
	metadata := objectMeta{Name: "pool-a", UID: "uid-a", ResourceVersion: "1"}
	if _, err := client.patchStatus(context.Background(), metadata, executionPoolStatus{}); err != nil {
		t.Fatal(err)
	}

	status, ok := patch["status"].(map[string]any)
	if !ok {
		t.Fatalf("status patch = %#v", patch)
	}
	for _, field := range []string{"idleSince", "lastFreshDemandAt", "scaleInOperation", "unregisteredReplacementOperation"} {
		value, exists := status[field]
		if !exists || value != nil {
			t.Errorf("%s = %#v, want explicit null", field, value)
		}
	}
	for _, field := range []string{"desiredNodes", "asgDesiredNodes", "registeredNodes", "queuedRequests"} {
		value, exists := status[field]
		if !exists || value != float64(0) {
			t.Errorf("%s = %#v, want explicit zero", field, value)
		}
	}
	patchedMetadata := patch["metadata"].(map[string]any)
	if patchedMetadata["uid"] != "uid-a" || patchedMetadata["resourceVersion"] != "1" {
		t.Fatalf("metadata preconditions = %#v", patchedMetadata)
	}
}
