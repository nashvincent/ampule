package nodeagent

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
		if request.URL.Path == "/internal/v1/nodes/enroll" {
			writeTestEnrollment(response)
			return
		}
		if got := request.Header.Get("Authorization"); got != "Bearer test-node-access-token" {
			t.Errorf("registration authorization = %q", got)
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

func writeTestEnrollment(response http.ResponseWriter) {
	response.Header().Set(nodev1.VersionHeader, nodev1.Version)
	response.Header().Set("Content-Type", "application/json")
	_, _ = response.Write([]byte(`{"access_token":"test-node-access-token","token_type":"Bearer","expires_at":"2099-01-01T00:00:00Z","expires_in_seconds":300,"protocol_version":"1"}`))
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

func TestControlClientRefreshesMinimumTTLOnceAcrossConcurrentCalls(t *testing.T) {
	config := validTestConfig(t)
	var enrollments atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		switch request.URL.Path {
		case "/internal/v1/nodes/enroll":
			count := enrollments.Add(1)
			time.Sleep(20 * time.Millisecond)
			response.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(response, `{"access_token":"token-%d","token_type":"Bearer","expires_at":"2020-01-01T00:00:00Z","expires_in_seconds":60,"protocol_version":"1"}`, count)
		case "/internal/v1/nodes/register":
			_, _ = response.Write([]byte(`{"status":"registered","protocol_version":"1"}`))
		case "/internal/v1/nodes/node/heartbeat":
			response.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	config.ControlPlaneURL = server.URL
	client := NewControlClient(server.URL, config.NodeIncarnationID)
	if err := client.Register(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	client.refreshAt = time.Time{}
	client.mu.Unlock()
	var group sync.WaitGroup
	errorsFound := make(chan error, 16)
	for range 16 {
		group.Add(1)
		go func() {
			defer group.Done()
			if err := client.Heartbeat(context.Background(), config.NodeID); err != nil {
				errorsFound <- err
			}
		}()
	}
	group.Wait()
	close(errorsFound)
	for err := range errorsFound {
		t.Error(err)
	}
	if got := enrollments.Load(); got != 2 {
		t.Fatalf("enrollments = %d, want initial plus one refresh", got)
	}
}

func TestControlClientDoesNotFollowRedirects(t *testing.T) {
	var redirected atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		response.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		http.Redirect(response, request, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	err := NewControlClient(server.URL, "ninc-a").Heartbeat(context.Background(), "node-a")
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("error = %v", err)
	}
	if redirected.Load() != 0 {
		t.Fatal("node credential request followed a redirect")
	}
}

func TestControlClientTrustsConfiguredNodeAPICA(t *testing.T) {
	config := validTestConfig(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		if request.URL.Path == "/internal/v1/nodes/enroll" {
			writeTestEnrollment(response)
			return
		}
		_, _ = response.Write([]byte(`{"status":"registered","protocol_version":"1"}`))
	}))
	defer server.Close()
	caPath := filepath.Join(t.TempDir(), "node-api-ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(caPath, certificate, 0o600); err != nil {
		t.Fatal(err)
	}
	config.ControlPlaneURL = server.URL
	config.ControlPlaneAllowInsecure = false
	config.ControlPlaneCAPath = caPath
	if err := NewControlClient(server.URL, config.NodeIncarnationID).Register(context.Background(), config); err != nil {
		t.Fatal(err)
	}
}

type fakeAWSProofBuilder struct {
	challenge string
	proof     awsEnrollmentProof
	calls     int
}

func (b *fakeAWSProofBuilder) Build(_ context.Context, challenge string) (awsEnrollmentProof, error) {
	b.calls++
	b.challenge = challenge
	return b.proof, nil
}

func TestControlClientEnrollsWithChallengeBoundAWSSigV4Proof(t *testing.T) {
	config := validTestConfig(t)
	config.EnrollmentMode = nodev1.AttestationAWSSigV4
	config.BootstrapCredentialPath = ""
	config.AWSRegion = "us-east-1"
	config.AWSSTSEndpoint = "https://sts.us-east-1.amazonaws.com"
	builder := &fakeAWSProofBuilder{proof: awsEnrollmentProof{
		PresignedURL:  "https://sts.us-east-1.amazonaws.com/?Action=GetCallerIdentity&X-Amz-Signature=signed",
		SignedHeaders: http.Header{awsEnrollmentChallengeHeader: []string{"challenge-value"}},
	}}
	var enrollment nodev1.EnrollRequest
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		paths = append(paths, request.URL.Path)
		switch request.URL.Path {
		case "/internal/v1/nodes/enrollment-challenges":
			if request.Header.Get("Authorization") != "" {
				t.Error("challenge request carried authorization")
			}
			var challengeRequest nodev1.ChallengeRequest
			if err := json.NewDecoder(request.Body).Decode(&challengeRequest); err != nil {
				t.Error(err)
			}
			if challengeRequest.NodeID != config.NodeID || challengeRequest.IncarnationID != config.NodeIncarnationID ||
				challengeRequest.Pool != config.Pool || challengeRequest.Attestation != nodev1.AttestationAWSSigV4 {
				t.Errorf("challenge request = %+v", challengeRequest)
			}
			response.Header().Set("Content-Type", "application/json")
			response.WriteHeader(http.StatusCreated)
			_, _ = response.Write([]byte(`{"challenge_id":"chal-1","challenge":"challenge-value","expires_at":"2099-01-01T00:00:00Z","protocol_version":"1"}`))
		case "/internal/v1/nodes/enroll":
			if request.Header.Get("Authorization") != "" {
				t.Error("AWS enrollment request carried bootstrap authorization")
			}
			if err := json.NewDecoder(request.Body).Decode(&enrollment); err != nil {
				t.Error(err)
			}
			writeTestEnrollment(response)
		case "/internal/v1/nodes/register":
			if request.Header.Get("Authorization") != "Bearer test-node-access-token" {
				t.Error("registration did not carry enrolled credential")
			}
			_, _ = response.Write([]byte(`{"status":"registered","protocol_version":"1"}`))
		default:
			http.NotFound(response, request)
		}
	}))
	defer server.Close()
	config.ControlPlaneURL = server.URL
	client := NewControlClient(server.URL, config.NodeIncarnationID)
	client.awsProof = builder
	if err := client.Register(context.Background(), config); err != nil {
		t.Fatal(err)
	}
	if builder.calls != 1 || builder.challenge != "challenge-value" {
		t.Fatalf("proof builder calls = %d, challenge = %q", builder.calls, builder.challenge)
	}
	if enrollment.Attestation.Type != nodev1.AttestationAWSSigV4 || enrollment.Attestation.AWSSigV4 == nil {
		t.Fatalf("enrollment attestation = %+v", enrollment.Attestation)
	}
	if enrollment.Attestation.AWSSigV4.ChallengeID != "chal-1" ||
		enrollment.Attestation.AWSSigV4.PresignedURL != builder.proof.PresignedURL ||
		enrollment.Attestation.AWSSigV4.SignedHeaders[awsEnrollmentChallengeHeader][0] != "challenge-value" {
		t.Fatalf("AWS enrollment proof = %+v", enrollment.Attestation.AWSSigV4)
	}
	wantPaths := []string{
		"/internal/v1/nodes/enrollment-challenges", "/internal/v1/nodes/enroll", "/internal/v1/nodes/register",
	}
	if fmt.Sprint(paths) != fmt.Sprint(wantPaths) {
		t.Fatalf("request paths = %v", paths)
	}
}

func TestControlClientBoundsEnrollmentChallengeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(nodev1.VersionHeader, nodev1.Version)
		response.WriteHeader(http.StatusCreated)
		_, _ = response.Write([]byte(strings.Repeat("x", (16<<10)+1)))
	}))
	defer server.Close()
	client := NewControlClient(server.URL, "ninc-test")
	_, err := client.requestEnrollmentChallenge(context.Background(), enrollmentConfig{
		nodeID: "node", pool: "pool", mode: nodev1.AttestationAWSSigV4,
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("error = %v", err)
	}
}
