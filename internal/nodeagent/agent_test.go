package nodeagent

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestRetireNodeDrainsBeforeGoingOffline(t *testing.T) {
	t.Parallel()
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get(nodev1.VersionHeader); got != nodev1.Version {
			t.Errorf("protocol version header = %q", got)
		}
		if got := request.Header.Get(nodev1.IncarnationHeader); got != "ninc-test" {
			t.Errorf("incarnation header = %q", got)
		}
		paths = append(paths, request.URL.Path)
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	agent := &Agent{
		config: Config{NodeID: "node-test", NodeIncarnationID: "ninc-test"},
		client: NewControlClient(server.URL, "ninc-test"),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	agent.retireNode()

	want := []string{
		"/internal/v1/nodes/node-test/drain",
		"/internal/v1/nodes/node-test/offline",
	}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("shutdown calls = %v, want %v", paths, want)
	}
}

func TestRetireNodeDoesNotOfflineWhenDrainFails(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		requests++
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		http.Error(w, "fenced", http.StatusGone)
	}))
	defer server.Close()

	agent := &Agent{
		config: Config{NodeID: "node-test", NodeIncarnationID: "ninc-test"},
		client: NewControlClient(server.URL, "ninc-test"),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	agent.retireNode()

	if requests != 1 {
		t.Fatalf("shutdown requests = %d, want 1", requests)
	}
}
