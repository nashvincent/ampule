package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestCheckpointCreationRetriesBeforeReportingPermanentFailure(t *testing.T) {
	var reports int
	var reported checkpointResult
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		reports++
		if request.Method != http.MethodPut || request.URL.Path != "/internal/v1/nodes/node-a/attempts/att-a/checkpoints/chk-a" {
			t.Errorf("checkpoint result request = %s %s", request.Method, request.URL.Path)
		}
		if err := json.NewDecoder(request.Body).Decode(&reported); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	agent := &Agent{
		config:  Config{NodeID: "node-a"},
		client:  NewControlClient(server.URL),
		manager: &Manager{logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	payload := json.RawMessage(`{"checkpoint_id":"chk-a","session_id":"ses-a","attempt_id":"att-a","generation":1}`)
	err := agent.handleCheckpoint(context.Background(), Command{
		AttemptID: "att-a", DeliveryCount: maxCheckpointDeliveries - 1, Payload: payload,
	})
	if !errors.Is(err, errRetryCommand) || reports != 0 {
		t.Fatalf("pre-limit result: reports=%d err=%v", reports, err)
	}
	err = agent.handleCheckpoint(context.Background(), Command{
		AttemptID: "att-a", DeliveryCount: maxCheckpointDeliveries, Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	if reports != 1 || reported.State != "failed" || reported.FailureCode != "checkpoint_create_failed" || reported.Generation != 1 {
		t.Fatalf("permanent result: reports=%d result=%#v", reports, reported)
	}
}

func TestSuccessfulCheckpointResultSkipsGenericCommandAck(t *testing.T) {
	command := Command{Kind: "checkpoint.create"}
	if commandRequiresAck(command, nil) {
		t.Fatal("successful checkpoint result requested a generic command ACK")
	}
	if commandRequiresAck(command, errRetryCommand) {
		t.Fatal("retryable checkpoint requested a generic command ACK")
	}
	if !commandRequiresAck(command, errors.New("malformed command")) {
		t.Fatal("permanently malformed checkpoint command did not request a failed ACK")
	}
}

func TestHeartbeatUsesDedicatedEndpointWithoutRegistrationBody(t *testing.T) {
	requests := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		requests <- request
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	if err := NewControlClient(server.URL).Heartbeat(context.Background(), "node with/slash"); err != nil {
		t.Fatal(err)
	}
	request := <-requests
	if request.Method != http.MethodPost || !strings.HasSuffix(request.RequestURI, "/internal/v1/nodes/node%20with%2Fslash/heartbeat") {
		t.Fatalf("heartbeat request = %s %s", request.Method, request.RequestURI)
	}
	if request.ContentLength > 0 {
		t.Fatalf("heartbeat unexpectedly sent registration data (%d bytes)", request.ContentLength)
	}
}

func TestHeartbeatFailureTriggersRegistration(t *testing.T) {
	var heartbeatRequests, registrationRequests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		switch request.URL.Path {
		case "/internal/v1/nodes/node-a/heartbeat":
			heartbeatRequests++
			http.Error(w, "offline", http.StatusConflict)
		case "/internal/v1/nodes/enroll":
			writeTestEnrollment(w)
		case "/internal/v1/nodes/register":
			registrationRequests++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"registered","protocol_version":"1"}`))
		default:
			http.NotFound(w, request)
		}
	}))
	defer server.Close()
	config := validTestConfig(t)
	config.NodeID = "node-a"
	agent := &Agent{
		config: config,
		client: NewControlClient(server.URL, config.NodeIncarnationID), logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	agent.heartbeatOnce(context.Background())
	if heartbeatRequests != 1 || registrationRequests != 1 {
		t.Fatalf("heartbeat requests=%d registrations=%d", heartbeatRequests, registrationRequests)
	}
}

func TestTransientHeartbeatFailureDoesNotTriggerRegistration(t *testing.T) {
	var registrationRequests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		if request.URL.Path == "/internal/v1/nodes/register" {
			registrationRequests++
		}
		http.Error(w, "temporary", http.StatusInternalServerError)
	}))
	defer server.Close()
	agent := &Agent{
		config: Config{NodeID: "node-a", Pool: "local", Architecture: "arm64"},
		client: NewControlClient(server.URL), logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	agent.heartbeatOnce(context.Background())
	if registrationRequests != 0 {
		t.Fatalf("transient heartbeat failure caused %d registrations", registrationRequests)
	}
}

func TestStaleHeartbeatFencesAgentWithoutRegistration(t *testing.T) {
	var registrationRequests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set(nodev1.VersionHeader, nodev1.Version)
		if request.URL.Path == "/internal/v1/nodes/register" {
			registrationRequests++
		}
		http.Error(w, "stale incarnation", http.StatusGone)
	}))
	defer server.Close()
	agent := &Agent{
		config: Config{NodeID: "node-a", Pool: "local", Architecture: "arm64"},
		client: NewControlClient(server.URL), logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if !agent.heartbeatOnce(context.Background()) {
		t.Fatal("stale incarnation did not fence the agent")
	}
	if registrationRequests != 0 {
		t.Fatalf("stale incarnation caused %d registrations", registrationRequests)
	}
}
