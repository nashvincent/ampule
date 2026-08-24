package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/capacity"
	"github.com/ampule-project/ampule/internal/operatorauth"
	"github.com/ampule-project/ampule/internal/store/postgres"
)

const testOperatorSecret = "0123456789abcdef0123456789abcdef"

func testOperatorCredential(t *testing.T) *operatorauth.Credential {
	t.Helper()
	path := filepath.Join(t.TempDir(), "operator-credential")
	if err := os.WriteFile(path, []byte(testOperatorSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	credential, err := operatorauth.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return credential
}

func TestOperatorEndpointsRequireExactlyOneCredentialWithoutCallingStore(t *testing.T) {
	called := false
	server := &Server{
		logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		operatorCredential: testOperatorCredential(t),
		operatorNodeList: func(context.Context, string, int, []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
			called = true
			return capacity.NodeInventory{}, nil
		},
	}
	for name, headers := range map[string][]string{
		"missing":   nil,
		"forged":    {"Ampule-Operator wrong"},
		"duplicate": {"Ampule-Operator " + testOperatorSecret, "Ampule-Operator " + testOperatorSecret},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-inventory", bytes.NewBufferString(`{"execution_pool":"local"}`))
			for _, value := range headers {
				request.Header.Add("Authorization", value)
			}
			response := httptest.NewRecorder()
			server.OpsHandler().ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status/cache = %d/%q", response.Code, response.Header().Get("Cache-Control"))
			}
		})
	}
	if called {
		t.Fatal("unauthenticated request reached the store")
	}
}

func TestOperatorInventoryIsBoundedAndReturnsInfrastructureOnly(t *testing.T) {
	now := time.Now().UTC()
	server := &Server{
		logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		operatorCredential: testOperatorCredential(t),
		operatorNodeList: func(_ context.Context, pool string, limit int, targets []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
			if pool != "pool-a" || limit != postgres.MaxNodeInventoryRows {
				t.Fatalf("pool/limit = %q/%d", pool, limit)
			}
			want := []capacity.NodeInventoryTarget{{NodeID: "node-target", IncarnationID: "ninc-target"}}
			if !reflect.DeepEqual(targets, want) {
				t.Fatalf("targets = %+v", targets)
			}
			return capacity.NodeInventory{Items: []capacity.NodeInventoryItem{{
				NodeID: "node-a", IncarnationID: "ninc-a", Pool: pool, State: "busy", Active: true,
				ProfileRevision: "sha256:profile", RegisteredAt: now, LastHeartbeatAt: now,
			}}}, nil
		},
	}
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-inventory", bytes.NewBufferString(
		`{"execution_pool":"pool-a","targets":[{"node_id":"node-target","incarnation_id":"ninc-target"}]}`))
	request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
	response := httptest.NewRecorder()
	server.OpsHandler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status/cache = %d/%q: %s", response.Code, response.Header().Get("Cache-Control"), response.Body.String())
	}
	var inventory capacity.NodeInventory
	if err := json.NewDecoder(response.Body).Decode(&inventory); err != nil {
		t.Fatal(err)
	}
	if len(inventory.Items) != 1 || !inventory.Items[0].Active || inventory.Items[0].NodeID != "node-a" {
		t.Fatalf("inventory = %+v", inventory)
	}
}

func TestOperatorInventoryRejectsPartialOrAmbiguousRecoveryTarget(t *testing.T) {
	called := false
	server := &Server{
		logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		operatorCredential: testOperatorCredential(t),
		operatorNodeList: func(context.Context, string, int, []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
			called = true
			return capacity.NodeInventory{}, nil
		},
	}
	for _, body := range []string{
		`{"execution_pool":"","targets":[]}`,
		`{"execution_pool":"pool-a","targets":[{"node_id":"","incarnation_id":"ninc-a"}]}`,
		`{"execution_pool":"pool-a","targets":[{"node_id":"node-a"},{"node_id":"node-a"}]}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-inventory", bytes.NewBufferString(body))
		request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
		response := httptest.NewRecorder()
		server.OpsHandler().ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d", body, response.Code)
		}
	}
	if called {
		t.Fatal("invalid recovery target reached store")
	}
}

func TestOperatorInventoryAcceptsMultipleLifecycleRecoveryTargets(t *testing.T) {
	var got []capacity.NodeInventoryTarget
	server := &Server{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), operatorCredential: testOperatorCredential(t),
		operatorNodeList: func(_ context.Context, pool string, limit int, targets []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
			if pool != "pool-a" || limit != postgres.MaxNodeInventoryRows {
				t.Fatalf("pool/limit = %q/%d", pool, limit)
			}
			got = append([]capacity.NodeInventoryTarget(nil), targets...)
			return capacity.NodeInventory{}, nil
		},
	}
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-inventory", bytes.NewBufferString(
		`{"execution_pool":"pool-a","targets":[{"node_id":"node-a","incarnation_id":"ninc-a"},{"node_id":"node-b"}]}`))
	request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
	response := httptest.NewRecorder()
	server.OpsHandler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	want := []capacity.NodeInventoryTarget{{NodeID: "node-a", IncarnationID: "ninc-a"}, {NodeID: "node-b"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %+v, want %+v", got, want)
	}
}

func TestOperatorInventoryRejectsOversizedBatchBeforeStore(t *testing.T) {
	called := false
	server := &Server{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), operatorCredential: testOperatorCredential(t),
		operatorNodeList: func(context.Context, string, int, []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
			called = true
			return capacity.NodeInventory{}, nil
		},
	}
	requestBody := capacity.NodeInventoryRequest{ExecutionPool: "pool-a", Targets: make([]capacity.NodeInventoryTarget, postgres.MaxNodeInventoryRows+1)}
	for index := range requestBody.Targets {
		requestBody.Targets[index] = capacity.NodeInventoryTarget{NodeID: fmt.Sprintf("node-%03d", index)}
	}
	encoded, err := json.Marshal(requestBody)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-inventory", bytes.NewReader(encoded))
	request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
	response := httptest.NewRecorder()
	server.OpsHandler().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || called {
		t.Fatalf("status/store = %d/%v", response.Code, called)
	}
}

func TestOperatorNodeActionsAreIncarnationFenced(t *testing.T) {
	var got capacity.NodeActionRequest
	server := &Server{
		logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		operatorCredential: testOperatorCredential(t),
		operatorNodeRetire: func(_ context.Context, nodeID, incarnationID string) error {
			got = capacity.NodeActionRequest{NodeID: nodeID, IncarnationID: incarnationID, Action: capacity.NodeActionRetire}
			return nil
		},
		operatorNodeOffline: func(context.Context, string, string) error { return postgres.ErrStaleIncarnation },
	}
	for action, wantStatus := range map[string]int{"retire": http.StatusNoContent, "offline": http.StatusConflict} {
		t.Run(action, func(t *testing.T) {
			body := []byte(`{"node_id":"node-a","incarnation_id":"ninc-a","action":"` + action + `"}`)
			request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-actions", bytes.NewReader(body))
			request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
			response := httptest.NewRecorder()
			server.OpsHandler().ServeHTTP(response, request)
			if response.Code != wantStatus {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
			}
		})
	}
	if got.NodeID != "node-a" || got.IncarnationID != "ninc-a" || got.Action != capacity.NodeActionRetire {
		t.Fatalf("retire action = %+v", got)
	}
}

func TestOperatorTerminationFenceAllowsAbsentIncarnationButRequiresProviderIdentity(t *testing.T) {
	var got capacity.NodeActionRequest
	server := &Server{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), operatorCredential: testOperatorCredential(t),
		operatorNodeFence: func(_ context.Context, nodeID, incarnationID, pool, instanceID string) error {
			got = capacity.NodeActionRequest{NodeID: nodeID, IncarnationID: incarnationID, Pool: pool, ProviderInstanceID: instanceID, Action: capacity.NodeActionFenceTermination}
			return nil
		},
	}
	body := `{"node_id":"aws/aws/123456789012/us-east-1/i-0123456789abcdef0","pool":"pool-a","provider_instance_id":"i-0123456789abcdef0","action":"fence-termination"}`
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-actions", bytes.NewBufferString(body))
	request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
	response := httptest.NewRecorder()
	server.OpsHandler().ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || got.IncarnationID != "" || got.Pool != "pool-a" || got.ProviderInstanceID != "i-0123456789abcdef0" {
		t.Fatalf("status/action = %d/%+v", response.Code, got)
	}
	for _, invalid := range []string{
		`{"node_id":"node-a","provider_instance_id":"i-0123456789abcdef0","action":"fence-termination"}`,
		`{"node_id":"node-a","pool":"pool-a","action":"fence-termination"}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/internal/v1/capacity/node-actions", bytes.NewBufferString(invalid))
		request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
		response := httptest.NewRecorder()
		server.OpsHandler().ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid fence status = %d", response.Code)
		}
	}
}

func TestOperatorAWSFleetPolicyIdentityIsAuthenticatedAndServerOwned(t *testing.T) {
	want := capacity.AWSFleetPolicyIdentity{
		CatalogRevision: "catalog-r4", Pool: "pool-a", Partition: "aws", AccountID: "123456789012",
		Region: "us-east-1", AutoScalingGroup: "ampule-prod", LaunchTemplateID: "lt-0123456789abcdef0",
		LaunchTemplateVersion: "17", TerminationHookName: "ampule-terminate",
	}
	calls := 0
	server := &Server{
		logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		operatorCredential: testOperatorCredential(t),
		operatorAWSFleetPolicy: func(pool string) (capacity.AWSFleetPolicyIdentity, bool) {
			calls++
			if pool != want.Pool {
				return capacity.AWSFleetPolicyIdentity{}, false
			}
			return want, true
		},
	}
	for name, authorizations := range map[string][]string{
		"missing": nil,
		"forged":  {"Ampule-Operator wrong"},
		"duplicate": {
			"Ampule-Operator " + testOperatorSecret,
			"Ampule-Operator " + testOperatorSecret,
		},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/internal/v1/capacity/aws-fleet-policy?execution_pool=pool-a", nil)
			for _, authorization := range authorizations {
				request.Header.Add("Authorization", authorization)
			}
			response := httptest.NewRecorder()
			server.OpsHandler().ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status/cache = %d/%q", response.Code, response.Header().Get("Cache-Control"))
			}
		})
	}
	if calls != 0 {
		t.Fatal("unauthenticated fleet-policy request reached node authentication")
	}

	request := httptest.NewRequest(http.MethodGet, "/internal/v1/capacity/aws-fleet-policy?execution_pool=pool-a", nil)
	request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
	response := httptest.NewRecorder()
	server.OpsHandler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status/cache = %d/%q: %s", response.Code, response.Header().Get("Cache-Control"), response.Body.String())
	}
	responseBody := append([]byte(nil), response.Body.Bytes()...)
	var got capacity.AWSFleetPolicyIdentity
	if err := json.Unmarshal(responseBody, &got); err != nil {
		t.Fatal(err)
	}
	if got != want || calls != 1 {
		t.Fatalf("identity/calls = %+v/%d", got, calls)
	}
	if bytes.Contains(responseBody, []byte("allowed_ami")) || bytes.Contains(responseBody, []byte("sts_endpoint")) {
		t.Fatalf("response exposed admission-only policy: %s", responseBody)
	}
}

func TestOperatorAWSFleetPolicyIdentityStrictQueryAndNotFound(t *testing.T) {
	server := &Server{
		logger:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		operatorCredential: testOperatorCredential(t),
		operatorAWSFleetPolicy: func(string) (capacity.AWSFleetPolicyIdentity, bool) {
			return capacity.AWSFleetPolicyIdentity{}, false
		},
	}
	for name, rawQuery := range map[string]string{
		"missing": "", "duplicate": "execution_pool=a&execution_pool=b", "extra": "execution_pool=a&other=b", "blank": "execution_pool=",
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/internal/v1/capacity/aws-fleet-policy?"+rawQuery, nil)
			request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
			response := httptest.NewRecorder()
			server.OpsHandler().ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status/cache = %d/%q", response.Code, response.Header().Get("Cache-Control"))
			}
		})
	}
	request := httptest.NewRequest(http.MethodGet, "/internal/v1/capacity/aws-fleet-policy?execution_pool=unknown", nil)
	request.Header.Set("Authorization", "Ampule-Operator "+testOperatorSecret)
	response := httptest.NewRecorder()
	server.OpsHandler().ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status/cache = %d/%q", response.Code, response.Header().Get("Cache-Control"))
	}
}
