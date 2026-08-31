package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestAckCommandRetriesUntilDurablyAccepted(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		if attempts.Add(1) == 1 {
			http.Error(w, "temporary", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	agent := &Agent{
		config: Config{NodeID: "node-test"}, client: NewControlClient(server.URL, "ninc-test"),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := agent.ackCommand(context.Background(), Command{ID: 7}, nil); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("ack attempts = %d, want 2", attempts.Load())
	}
}

func TestAckCommandDoesNotRetryPermanentRejection(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		http.Error(w, "fenced", http.StatusGone)
	}))
	defer server.Close()
	agent := &Agent{
		config: Config{NodeID: "node-test"}, client: NewControlClient(server.URL, "ninc-test"),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := agent.ackCommand(context.Background(), Command{ID: 8}, nil); err == nil {
		t.Fatal("permanent ACK rejection was ignored")
	}
	if attempts.Load() != 1 {
		t.Fatalf("permanent rejection attempts = %d, want 1", attempts.Load())
	}
}

func TestReportEventDoesNotRetryPermanentRejection(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
	}))
	defer server.Close()
	agent := &Agent{
		config: Config{NodeID: "node-test"}, client: NewControlClient(server.URL, "ninc-test"),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	err := agent.reportEvent(context.Background(), "att-test", json.RawMessage(`{"sequence":1,"event":"run.started"}`))
	if !errors.Is(err, errPermanentEvent) {
		t.Fatalf("event error = %v, want permanent rejection", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("permanent event attempts = %d, want 1", attempts.Load())
	}
}

func TestReportEventRejectsOversizedEnvelopeBeforeUpload(t *testing.T) {
	t.Parallel()
	agent := &Agent{config: Config{NodeID: "node-test"}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := agent.reportEvent(context.Background(), "att-test", make(json.RawMessage, maxNativeEventBytes+1))
	if !errors.Is(err, errPermanentEvent) {
		t.Fatalf("oversized event error = %v, want permanent rejection", err)
	}
}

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
