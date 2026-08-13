package nodeagent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestControlClientRegistersProfileAndSendsIncarnationHeader(t *testing.T) {
	config := validTestConfig(t)
	var registration struct {
		NodeID           string `json:"node_id"`
		IncarnationID    string `json:"incarnation_id"`
		ExecutionProfile struct {
			Revision string `json:"revision"`
		} `json:"execution_profile"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get(nodeIncarnationHeader); got != config.NodeIncarnationID {
			t.Errorf("incarnation header = %q", got)
		}
		if err := json.NewDecoder(request.Body).Decode(&registration); err != nil {
			t.Error(err)
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"status":"registered"}`))
	}))
	defer server.Close()

	if err := NewControlClient(server.URL, config.NodeIncarnationID).Register(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if registration.NodeID != config.NodeID || registration.IncarnationID != config.NodeIncarnationID {
		t.Fatalf("registration identity = %#v", registration)
	}
	if registration.ExecutionProfile.Revision != config.ExecutionProfile.Revision {
		t.Fatalf("registration profile revision = %q", registration.ExecutionProfile.Revision)
	}
}

func TestControlClientSendsIncarnationOnBodylessRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if got := request.Header.Get(nodeIncarnationHeader); got != "ninc_active" {
			t.Errorf("incarnation header = %q", got)
		}
		response.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	if err := NewControlClient(server.URL, "ninc_active").Heartbeat(context.Background(), "node-a"); err != nil {
		t.Fatal(err)
	}
}

func TestControlClientRejectsRegistrationForDifferentIncarnation(t *testing.T) {
	config := validTestConfig(t)
	client := NewControlClient("http://127.0.0.1:1", "ninc_stale")
	if err := client.Register(context.Background(), config); err == nil {
		t.Fatal("registration with mismatched client and body incarnations was accepted")
	}
}
