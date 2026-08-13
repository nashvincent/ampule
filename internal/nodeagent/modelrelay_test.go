package nodeagent

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestModelRelayClientBindsAndUnbindsExactAttempt(t *testing.T) {
	directory, err := os.MkdirTemp("/tmp", "amr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	socketPath := filepath.Join(directory, "relay.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	requests := make(chan struct {
		method string
		path   string
		body   map[string]string
	}, 2)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		requests <- struct {
			method string
			path   string
			body   map[string]string
		}{r.Method, r.URL.Path, body}
		if r.Method == http.MethodPut {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"local_base_url": "http://172.16.0.1:18083/claude"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go server.Serve(listener)
	t.Cleanup(func() {
		server.Close()
		os.Remove(socketPath)
	})

	client := newModelRelayClient(socketPath, "172.16.0.2")
	baseURL, err := client.activate(t.Context(), "att_test", ModelBinding{
		RouteID: "local-claude", Revision: "sha256:abc", Protocol: "anthropic-messages",
	})
	if err != nil {
		t.Fatal(err)
	}
	if baseURL != "http://172.16.0.1:18083/claude" {
		t.Fatalf("base URL = %q", baseURL)
	}
	if err := client.deactivate(t.Context(), "att_test"); err != nil {
		t.Fatal(err)
	}

	bind := <-requests
	if bind.method != http.MethodPut || bind.path != "/v1/bindings/172.16.0.2" || bind.body["attempt_id"] != "att_test" || bind.body["route_id"] != "local-claude" || bind.body["route_revision"] != "sha256:abc" {
		t.Fatalf("bind request = %#v", bind)
	}
	unbind := <-requests
	if unbind.method != http.MethodDelete || unbind.body["attempt_id"] != "att_test" {
		t.Fatalf("unbind request = %#v", unbind)
	}
}
