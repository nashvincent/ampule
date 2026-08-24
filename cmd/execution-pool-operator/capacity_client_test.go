package main

import (
	"context"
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
		query := r.URL.Query()
		if query.Get("execution_pool") != "pool/a" ||
			!reflect.DeepEqual(query["target_node_id"], []string{"node/a", "node/b"}) ||
			!reflect.DeepEqual(query["target_incarnation_id"], []string{"ninc/a", ""}) || len(query) != 3 {
			t.Errorf("inventory query = %q", r.URL.RawQuery)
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
