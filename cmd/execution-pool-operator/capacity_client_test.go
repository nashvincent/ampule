package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ampule-project/ampule/internal/capacity"
)

func TestCapacityClientReadsCredentialForEveryRequest(t *testing.T) {
	credentialPath := filepath.Join(t.TempDir(), "credential")
	first := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	second := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := os.WriteFile(credentialPath, []byte(first+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := make([]string, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer server.Close()
	client, err := newCapacityClient(server.URL, credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.nodes(context.Background(), "pool-a", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialPath, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.nodes(context.Background(), "pool-a", nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"Ampule-Operator " + first, "Ampule-Operator " + second}
	if len(seen) != 2 || seen[0] != want[0] || seen[1] != want[1] {
		t.Fatalf("authorization headers = %q, want %q", seen, want)
	}
}

func TestCapacityClientRequestsAllInventoryRecoveryTargets(t *testing.T) {
	credentialPath := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(credentialPath, []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request capacity.NodeInventoryRequest
		if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/capacity/node-inventory" || json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Errorf("inventory request = %s %s", r.Method, r.URL.Path)
		}
		want := capacity.NodeInventoryRequest{ExecutionPool: "pool/a", Targets: []capacity.NodeInventoryTarget{{NodeID: "node/a", IncarnationID: "ninc/a"}, {NodeID: "node/b"}}}
		if !reflect.DeepEqual(request, want) {
			t.Errorf("inventory request = %+v, want %+v", request, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer server.Close()
	client, err := newCapacityClient(server.URL, credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	targets := []capacity.NodeInventoryTarget{{NodeID: "node/a", IncarnationID: "ninc/a"}, {NodeID: "node/b"}}
	if _, err := client.nodes(context.Background(), "pool/a", targets); err != nil {
		t.Fatal(err)
	}
}

func TestCapacityClientBatchesTenThousandLifecycleTargets(t *testing.T) {
	credentialPath := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(credentialPath, []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var request capacity.NodeInventoryRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if request.ExecutionPool != "pool-a" || len(request.Targets) == 0 || len(request.Targets) > maxInventoryTargetsPerRequest {
			t.Errorf("batch %d = pool %q, targets %d", requests, request.ExecutionPool, len(request.Targets))
		}
		items := make([]capacity.NodeInventoryItem, 0, len(request.Targets))
		for _, target := range request.Targets {
			items = append(items, capacity.NodeInventoryItem{NodeID: target.NodeID, IncarnationID: target.IncarnationID})
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(capacity.NodeInventory{Items: items}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client, err := newCapacityClient(server.URL, credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	targets := make([]capacity.NodeInventoryTarget, 10_000)
	for index := range targets {
		targets[index] = capacity.NodeInventoryTarget{NodeID: fmt.Sprintf("node-%05d", index), IncarnationID: fmt.Sprintf("ninc-%05d", index)}
	}
	inventory, err := client.nodes(context.Background(), "pool-a", targets)
	if err != nil {
		t.Fatal(err)
	}
	if requests != 20 || len(inventory.Items) != len(targets) || !inventory.Truncated {
		t.Fatalf("batched inventory requests=%d items=%d truncated=%v", requests, len(inventory.Items), inventory.Truncated)
	}
}

func TestCapacityClientNeverForwardsCredentialAcrossRedirect(t *testing.T) {
	credentialPath := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(credentialPath, []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	received := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { received = true }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusFound)
	}))
	defer redirect.Close()
	client, err := newCapacityClient(redirect.URL, credentialPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.nodes(context.Background(), "pool-a", nil); err == nil {
		t.Fatal("redirect must fail closed")
	}
	if received {
		t.Fatal("redirect target received a request")
	}
}

func TestCapacityClientRejectsAmbiguousBaseURLs(t *testing.T) {
	for _, raw := range []string{"", "/relative", "http://user:pass@example.com", "http://example.com?x=1", "http://example.com/#fragment"} {
		if _, err := newCapacityClient(raw, "/credential"); err == nil {
			t.Errorf("newCapacityClient(%q) succeeded", raw)
		}
	}
}
