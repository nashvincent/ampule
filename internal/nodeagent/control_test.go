package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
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
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		if got := request.Header.Get(nodev1.VersionHeader); got != nodev1.Version {
			t.Errorf("protocol header = %q", got)
		}
		if got := request.Header.Get(nodeIncarnationHeader); got != config.NodeIncarnationID {
			t.Errorf("incarnation header = %q", got)
		}
		if err := json.NewDecoder(request.Body).Decode(&registration); err != nil {
			t.Error(err)
		}
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"status":"registered","protocol_version":"1"}`))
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
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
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

func TestControlClientRejectsMissingOrMismatchedResponseVersion(t *testing.T) {
	for _, responseVersion := range []string{"", "2"} {
		t.Run("version_"+responseVersion, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
				if responseVersion != "" {
					response.Header().Set(nodev1.VersionHeader, responseVersion)
				}
				response.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			err := NewControlClient(server.URL, "ninc_active").Heartbeat(context.Background(), "node-a")
			var versionErr *ProtocolVersionError
			if !errors.As(err, &versionErr) {
				t.Fatalf("error = %v, want ProtocolVersionError", err)
			}
		})
	}
}

func TestControlClientRejectsMalformedCommand(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`{"id":1,"node_id":"node-a","kind":"attempt.start","payload":{},"delivery_count":1}`))
	}))
	defer server.Close()
	_, _, err := NewControlClient(server.URL, "ninc_active").PollCommand(context.Background(), "node-a")
	if err == nil {
		t.Fatal("command without attempt_id was accepted")
	}
}

func TestControlClientRejectsRegistrationForDifferentIncarnation(t *testing.T) {
	config := validTestConfig(t)
	client := NewControlClient("http://127.0.0.1:1", "ninc_stale")
	if err := client.Register(context.Background(), config); err == nil {
		t.Fatal("registration with mismatched client and body incarnations was accepted")
	}
}
