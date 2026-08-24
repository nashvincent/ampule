package controlplane

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/nodeauth"
	"github.com/ampule-project/ampule/internal/store/postgres"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestPublicNodeAndOpsHandlersExposeSeparateTrustZones(t *testing.T) {
	server := &Server{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	tests := []struct {
		name, path string
		handler    http.Handler
	}{
		{"public hides node", "/internal/v1/nodes/enroll", server.PublicHandler()},
		{"public hides node challenge", "/internal/v1/nodes/enrollment-challenges", server.PublicHandler()},
		{"public hides ops", "/internal/v1/capacity/demand", server.PublicHandler()},
		{"public hides operator inventory", "/internal/v1/capacity/node-inventory", server.PublicHandler()},
		{"public hides operator actions", "/internal/v1/capacity/node-actions", server.PublicHandler()},
		{"public hides AWS fleet policy", "/internal/v1/capacity/aws-fleet-policy", server.PublicHandler()},
		{"node hides sessions", "/v1/sessions", server.NodeHandler()},
		{"node hides ops", "/internal/v1/capacity/demand", server.NodeHandler()},
		{"node hides operator inventory", "/internal/v1/capacity/node-inventory", server.NodeHandler()},
		{"node hides operator actions", "/internal/v1/capacity/node-actions", server.NodeHandler()},
		{"node hides AWS fleet policy", "/internal/v1/capacity/aws-fleet-policy", server.NodeHandler()},
		{"ops hides sessions", "/v1/sessions", server.OpsHandler()},
		{"ops hides node", "/internal/v1/nodes/enroll", server.OpsHandler()},
		{"ops hides node challenge", "/internal/v1/nodes/enrollment-challenges", server.OpsHandler()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			response := httptest.NewRecorder()
			test.handler.ServeHTTP(response, request)
			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d", response.Code)
			}
		})
	}
}

func TestNodeEnrollmentRejectsForgedBootstrapAndIssuesBoundCredential(t *testing.T) {
	service, bootstrap := testNodeAuth(t)
	server := &Server{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), nodeAuth: service}
	handler := server.NodeHandler()
	requestValue := nodev1.EnrollRequest{
		NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a",
		Attestation: nodev1.EnrollmentAttestation{Type: nodev1.AttestationLocalPSK},
	}
	body, err := json.Marshal(requestValue)
	if err != nil {
		t.Fatal(err)
	}
	for name, credential := range map[string]string{"missing": "", "forged": "wrong"} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/enroll", bytes.NewReader(body))
			request.Header.Set(nodev1.VersionHeader, nodev1.Version)
			request.Header.Set(nodev1.IncarnationHeader, "ninc-a")
			if credential != "" {
				request.Header.Set("Authorization", "Ampule-Bootstrap "+credential)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d", response.Code)
			}
		})
	}
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/enroll", bytes.NewReader(body))
	request.Header.Set(nodev1.VersionHeader, nodev1.Version)
	request.Header.Set(nodev1.IncarnationHeader, "ninc-a")
	request.Header.Set("Authorization", "Ampule-Bootstrap "+bootstrap)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status/cache = %d/%q", response.Code, response.Header().Get("Cache-Control"))
	}
	var enrolled nodev1.EnrollResponse
	if err := json.NewDecoder(response.Body).Decode(&enrolled); err != nil {
		t.Fatal(err)
	}
	identity, err := service.Authenticate("Bearer " + enrolled.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if identity.NodeID != "node-a" || identity.Pool != "pool-a" || identity.IncarnationID != "ninc-a" {
		t.Fatalf("identity = %#v", identity)
	}
}

func TestNodeCredentialRejectsForgedAndMismatchedIncarnationBeforeHandler(t *testing.T) {
	service, bootstrap := testNodeAuth(t)
	enrolled, err := service.Enroll(t.Context(), nodev1.EnrollRequest{
		NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a",
		Attestation: nodev1.EnrollmentAttestation{Type: nodev1.AttestationLocalPSK},
	}, bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{nodeAuth: service}
	for name, authorization := range map[string]string{
		"forged": "Bearer forged", "valid token wrong incarnation": "Bearer " + enrolled.AccessToken,
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			handler := server.requireNodeCredential(func(response http.ResponseWriter, _ *http.Request) {
				called = true
				response.WriteHeader(http.StatusNoContent)
			})
			request := httptest.NewRequest(http.MethodPost, "/", nil)
			request.Header.Set("Authorization", authorization)
			request.Header.Set(nodev1.IncarnationHeader, "ninc-other")
			response := httptest.NewRecorder()
			handler(response, request)
			if called || response.Code != http.StatusUnauthorized {
				t.Fatalf("called/status = %v/%d", called, response.Code)
			}
		})
	}
}

func TestEveryNodeMutationRejectsCredentialForWrongRegisteredPoolBeforeBody(t *testing.T) {
	service, bootstrap := testNodeAuth(t)
	enrolled, err := service.Enroll(t.Context(), nodev1.EnrollRequest{
		NodeID: "node-a", Pool: "other", IncarnationID: "ninc-a",
		Attestation: nodev1.EnrollmentAttestation{Type: nodev1.AttestationLocalPSK},
	}, bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), nodeAuth: service,
		nodePoolAuthorizer: func(_ context.Context, nodeID, incarnation, pool string) error {
			if nodeID != "node-a" || incarnation != "ninc-a" || pool != "other" {
				t.Fatalf("authorized identity = %s/%s/%s", nodeID, incarnation, pool)
			}
			return postgres.ErrConflict
		},
	}
	registrationBody := `{"node_id":"node-a","incarnation_id":"ninc-a","pool":"local","architecture":"arm64","capacity":{"vcpus":1,"memory_bytes":268435456,"max_microvms":1},"execution_profile":{}}`
	registrationRequest := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/register", strings.NewReader(registrationBody))
	registrationRequest.Header.Set(nodev1.VersionHeader, nodev1.Version)
	registrationRequest.Header.Set(nodev1.IncarnationHeader, "ninc-a")
	registrationRequest.Header.Set("Authorization", "Bearer "+enrolled.AccessToken)
	registrationResponse := httptest.NewRecorder()
	server.NodeHandler().ServeHTTP(registrationResponse, registrationRequest)
	if registrationResponse.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-pool registration status = %d, body = %s", registrationResponse.Code, registrationResponse.Body.String())
	}
	tests := []struct{ method, path string }{
		{http.MethodPost, "/internal/v1/nodes/node-a/heartbeat"},
		{http.MethodPost, "/internal/v1/nodes/node-a/drain"},
		{http.MethodPost, "/internal/v1/nodes/node-a/offline"},
		{http.MethodGet, "/internal/v1/nodes/node-a/commands"},
		{http.MethodPost, "/internal/v1/nodes/node-a/commands/1/ack"},
		{http.MethodPost, "/internal/v1/nodes/node-a/attempts/att-a/events"},
		{http.MethodPut, "/internal/v1/nodes/node-a/attempts/att-a/checkpoints/chk-a"},
	}
	for _, test := range tests {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, strings.NewReader("this is deliberately not JSON"))
			request.Header.Set(nodev1.VersionHeader, nodev1.Version)
			request.Header.Set(nodev1.IncarnationHeader, "ninc-a")
			request.Header.Set("Authorization", "Bearer "+enrolled.AccessToken)
			response := httptest.NewRecorder()
			server.NodeHandler().ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
			}
		})
	}
}

func testNodeAuth(t *testing.T) (*nodeauth.Service, string) {
	t.Helper()
	directory := t.TempDir()
	bootstrap := strings.Repeat("b", 32)
	bootstrapPath := filepath.Join(directory, "bootstrap")
	if err := os.WriteFile(bootstrapPath, []byte(bootstrap), 0o600); err != nil {
		t.Fatal(err)
	}
	keyDocument := `{"active_key_id":"current","keys":{"current":"` + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))) + `"}}`
	keyPath := filepath.Join(directory, "keys.json")
	if err := os.WriteFile(keyPath, []byte(keyDocument), 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := nodeauth.Load(nodeauth.Config{
		SigningKeysPath: keyPath, CredentialTTL: 5 * time.Minute, LocalBootstrapPath: bootstrapPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	return service, bootstrap
}
