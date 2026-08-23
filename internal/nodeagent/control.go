package nodeagent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

type ControlClient struct {
	baseURL     string
	incarnation string
	protocol    string
	client      *http.Client
	mu          sync.Mutex
	token       string
	refreshAt   time.Time
	enrollment  *enrollmentConfig
	now         func() time.Time
	configured  bool
	refreshDone chan struct{}
	refreshErr  error
	awsProof    awsEnrollmentProofBuilder
}

type enrollmentConfig struct {
	nodeID, pool, mode, bootstrapPath, awsRegion, awsSTSEndpoint string
}

const nodeIncarnationHeader = nodev1.IncarnationHeader

type HTTPStatusError struct {
	Method     string
	Path       string
	StatusCode int
	Status     string
	Body       string
}

type ProtocolVersionError struct {
	Sent     string
	Received string
}

func (e *ProtocolVersionError) Error() string {
	return fmt.Sprintf("node protocol negotiation failed: sent %q, received %q", e.Sent, e.Received)
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("%s %s returned %s: %s", e.Method, e.Path, e.Status, e.Body)
}

type Command = nodev1.Command

func NewControlClient(baseURL string, incarnation ...string) *ControlClient {
	incarnationID := ""
	if len(incarnation) > 0 {
		incarnationID = incarnation[0]
	}
	return &ControlClient{
		baseURL:     strings.TrimRight(baseURL, "/"),
		incarnation: incarnationID,
		protocol:    nodev1.Version,
		client:      newControlHTTPClient(nil),
		now:         time.Now,
	}
}

func (c *ControlClient) Register(ctx context.Context, config Config) error {
	if c.incarnation == "" {
		c.incarnation = config.NodeIncarnationID
	}
	if c.incarnation != config.NodeIncarnationID {
		return fmt.Errorf("control client incarnation does not match node registration")
	}
	if err := c.configure(config); err != nil {
		return err
	}
	if _, err := c.ensureCredential(ctx, false, ""); err != nil {
		return fmt.Errorf("enroll execution node: %w", err)
	}
	request := nodev1.RegisterRequest{
		ID: config.NodeID, IncarnationID: config.NodeIncarnationID,
		Pool: config.Pool, Architecture: config.Architecture,
		Capacity:         nodev1.Capacity{VCPUs: 1, MemoryBytes: 256 << 20, MaxMicroVMs: 1},
		ExecutionProfile: config.ExecutionProfile,
	}
	if err := request.Validate(); err != nil {
		return fmt.Errorf("invalid node registration: %w", err)
	}
	var response nodev1.RegisterResponse
	if err := c.doJSON(ctx, http.MethodPost, "/internal/v1/nodes/register", request, &response, http.StatusOK); err != nil {
		return err
	}
	return response.Validate()
}

func (c *ControlClient) Heartbeat(ctx context.Context, nodeID string) error {
	path := "/internal/v1/nodes/" + url.PathEscape(nodeID) + "/heartbeat"
	return c.doJSON(ctx, http.MethodPost, path, nil, nil, http.StatusNoContent)
}

func (c *ControlClient) Drain(ctx context.Context, nodeID string) error {
	path := "/internal/v1/nodes/" + url.PathEscape(nodeID) + "/drain"
	return c.doJSON(ctx, http.MethodPost, path, nil, nil, http.StatusNoContent)
}

func (c *ControlClient) Offline(ctx context.Context, nodeID string) error {
	path := "/internal/v1/nodes/" + url.PathEscape(nodeID) + "/offline"
	return c.doJSON(ctx, http.MethodPost, path, nil, nil, http.StatusNoContent)
}

func (c *ControlClient) PollCommand(ctx context.Context, nodeID string) (Command, bool, error) {
	var command Command
	err := c.doJSON(ctx, http.MethodGet, "/internal/v1/nodes/"+url.PathEscape(nodeID)+"/commands", nil, &command, http.StatusOK, http.StatusNoContent)
	if err != nil {
		return Command{}, false, err
	}
	if command.ID == 0 {
		return Command{}, false, nil
	}
	if err := command.Validate(); err != nil {
		return Command{}, false, fmt.Errorf("invalid node command: %w", err)
	}
	return command, true, nil
}

func (c *ControlClient) AckCommand(ctx context.Context, nodeID string, commandID int64, commandErr error) error {
	errorText := ""
	if commandErr != nil {
		errorText = commandErr.Error()
	}
	path := "/internal/v1/nodes/" + url.PathEscape(nodeID) + "/commands/" + strconv.FormatInt(commandID, 10) + "/ack"
	return c.doJSON(ctx, http.MethodPost, path, nodev1.AckRequest{Error: errorText}, nil, http.StatusNoContent)
}

func (c *ControlClient) PostEvent(ctx context.Context, nodeID, attemptID string, payload json.RawMessage) error {
	path := "/internal/v1/nodes/" + url.PathEscape(nodeID) + "/attempts/" + url.PathEscape(attemptID) + "/events"
	return c.doJSON(ctx, http.MethodPost, path, payload, nil, http.StatusAccepted)
}

func (c *ControlClient) PutCheckpointResult(ctx context.Context, nodeID, attemptID, checkpointID string, result any) error {
	path := "/internal/v1/nodes/" + url.PathEscape(nodeID) + "/attempts/" + url.PathEscape(attemptID) + "/checkpoints/" + url.PathEscape(checkpointID)
	return c.doJSON(ctx, http.MethodPut, path, result, nil, http.StatusNoContent)
}

func (c *ControlClient) doJSON(ctx context.Context, method, path string, requestValue, responseValue any, accepted ...int) error {
	token := ""
	if path != "/internal/v1/nodes/enroll" {
		var err error
		token, err = c.ensureCredential(ctx, false, "")
		if err != nil {
			return err
		}
	}
	err := c.doJSONOnce(ctx, method, path, token, requestValue, responseValue, accepted...)
	var statusErr *HTTPStatusError
	if path != "/internal/v1/nodes/enroll" && c.hasEnrollment() &&
		errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusUnauthorized {
		refreshed, enrollErr := c.ensureCredential(ctx, true, token)
		if enrollErr != nil {
			return enrollErr
		}
		return c.doJSONOnce(ctx, method, path, refreshed, requestValue, responseValue, accepted...)
	}
	return err
}

func (c *ControlClient) doJSONOnce(ctx context.Context, method, path, token string, requestValue, responseValue any, accepted ...int) error {
	var body io.Reader
	if requestValue != nil {
		encoded, err := json.Marshal(requestValue)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	if requestValue != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set(nodeIncarnationHeader, c.incarnation)
	request.Header.Set(nodev1.VersionHeader, c.protocol)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := c.httpClient().Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	responseVersion := response.Header.Get(nodev1.VersionHeader)
	if responseVersion != c.protocol {
		return &ProtocolVersionError{Sent: c.protocol, Received: responseVersion}
	}
	for _, status := range accepted {
		if response.StatusCode == status {
			if responseValue != nil && status != http.StatusNoContent {
				decoder := json.NewDecoder(response.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(responseValue); err != nil {
					return fmt.Errorf("decode %s %s response: %w", method, path, err)
				}
				var trailing any
				if err := decoder.Decode(&trailing); err != io.EOF {
					if err == nil {
						err = fmt.Errorf("response contains more than one JSON value")
					}
					return fmt.Errorf("decode %s %s response: %w", method, path, err)
				}
			}
			return nil
		}
	}
	contents, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	return &HTTPStatusError{
		Method: method, Path: path, StatusCode: response.StatusCode,
		Status: response.Status, Body: string(contents),
	}
}

func (c *ControlClient) configure(config Config) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	want := enrollmentConfig{
		nodeID: config.NodeID, pool: config.Pool, mode: config.EnrollmentMode,
		bootstrapPath: config.BootstrapCredentialPath,
		awsRegion:     config.AWSRegion, awsSTSEndpoint: config.AWSSTSEndpoint,
	}
	if c.enrollment != nil && *c.enrollment != want {
		return fmt.Errorf("control client enrollment identity cannot change")
	}
	if c.enrollment == nil {
		c.enrollment = &want
	}
	if c.configured {
		return nil
	}
	var roots *x509.CertPool
	if config.ControlPlaneCAPath != "" {
		contents, err := os.ReadFile(config.ControlPlaneCAPath)
		if err != nil {
			return fmt.Errorf("read node API CA: %w", err)
		}
		if len(contents) > 1<<20 {
			return fmt.Errorf("node API CA file exceeds 1 MiB")
		}
		roots, err = x509.SystemCertPool()
		if err != nil {
			return fmt.Errorf("load system certificate pool: %w", err)
		}
		if !roots.AppendCertsFromPEM(contents) {
			return fmt.Errorf("node API CA file contains no certificates")
		}
	}
	c.client = newControlHTTPClient(roots)
	if config.EnrollmentMode == nodev1.AttestationAWSSigV4 && c.awsProof == nil {
		c.awsProof = newAWSSigV4ProofBuilder(config.AWSRegion, config.AWSSTSEndpoint)
	}
	c.configured = true
	return nil
}

func (c *ControlClient) ensureCredential(ctx context.Context, force bool, rejectedToken string) (string, error) {
	c.mu.Lock()
	if c.enrollment == nil {
		token := c.token
		c.mu.Unlock()
		return token, nil
	}
	if force && rejectedToken != "" && c.token != "" && c.token != rejectedToken {
		token := c.token
		c.mu.Unlock()
		return token, nil
	}
	if !force && c.token != "" && c.now().Before(c.refreshAt) {
		token := c.token
		c.mu.Unlock()
		return token, nil
	}
	if c.refreshDone != nil {
		done := c.refreshDone
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-done:
		}
		c.mu.Lock()
		token, err := c.token, c.refreshErr
		c.mu.Unlock()
		return token, err
	}
	config := *c.enrollment
	done := make(chan struct{})
	c.refreshDone = done
	c.mu.Unlock()

	response, err := c.enrollWithConfig(ctx, config)
	c.mu.Lock()
	if err == nil {
		if err = response.Validate(); err == nil {
			c.token = response.AccessToken
			lifetime := time.Duration(response.ExpiresInSeconds) * time.Second
			c.refreshAt = c.now().Add(lifetime * 4 / 5)
		}
	}
	c.refreshErr = err
	c.refreshDone = nil
	close(done)
	token := c.token
	c.mu.Unlock()
	return token, err
}

func (c *ControlClient) enrollWithConfig(ctx context.Context, config enrollmentConfig) (nodev1.EnrollResponse, error) {
	request := nodev1.EnrollRequest{
		NodeID: config.nodeID, Pool: config.pool, IncarnationID: c.incarnation,
	}
	bootstrap := ""
	switch config.mode {
	case nodev1.AttestationLocalPSK:
		contents, err := os.ReadFile(config.bootstrapPath)
		if err != nil {
			return nodev1.EnrollResponse{}, fmt.Errorf("read node bootstrap credential: %w", err)
		}
		if len(contents) > 4096 {
			return nodev1.EnrollResponse{}, fmt.Errorf("node bootstrap credential exceeds 4 KiB")
		}
		bootstrap = string(bytes.TrimSuffix(contents, []byte("\n")))
		if len(bootstrap) < 32 {
			return nodev1.EnrollResponse{}, fmt.Errorf("node bootstrap credential is too short")
		}
		request.Attestation.Type = nodev1.AttestationLocalPSK
	case nodev1.AttestationAWSSigV4:
		challenge, err := c.requestEnrollmentChallenge(ctx, config)
		if err != nil {
			return nodev1.EnrollResponse{}, err
		}
		if !challenge.ExpiresAt.After(c.now()) {
			return nodev1.EnrollResponse{}, errors.New("node enrollment challenge has expired")
		}
		proofBuilder := c.awsProofBuilder()
		if proofBuilder == nil {
			return nodev1.EnrollResponse{}, errors.New("AWS node enrollment proof builder is not configured")
		}
		proof, err := proofBuilder.Build(ctx, challenge.Challenge)
		if err != nil {
			return nodev1.EnrollResponse{}, err
		}
		request.Attestation = nodev1.EnrollmentAttestation{
			Type: nodev1.AttestationAWSSigV4,
			AWSSigV4: &nodev1.AWSSigV4Proof{
				ChallengeID: challenge.ChallengeID, PresignedURL: proof.PresignedURL,
				SignedHeaders: map[string][]string(proof.SignedHeaders),
			},
		}
	default:
		return nodev1.EnrollResponse{}, fmt.Errorf("unsupported node enrollment mode %q", config.mode)
	}
	if err := request.Validate(); err != nil {
		return nodev1.EnrollResponse{}, fmt.Errorf("invalid node enrollment request: %w", err)
	}
	return c.enroll(ctx, request, bootstrap)
}

func (c *ControlClient) awsProofBuilder() awsEnrollmentProofBuilder {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.awsProof
}

func (c *ControlClient) requestEnrollmentChallenge(ctx context.Context, config enrollmentConfig) (nodev1.ChallengeResponse, error) {
	value := nodev1.ChallengeRequest{
		NodeID: config.nodeID, IncarnationID: c.incarnation, Pool: config.pool,
		Attestation: nodev1.AttestationAWSSigV4,
	}
	if err := value.Validate(); err != nil {
		return nodev1.ChallengeResponse{}, fmt.Errorf("invalid node enrollment challenge request: %w", err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	const path = "/internal/v1/nodes/enrollment-challenges"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(encoded))
	if err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(nodeIncarnationHeader, c.incarnation)
	request.Header.Set(nodev1.VersionHeader, c.protocol)
	response, err := c.httpClient().Do(request)
	if err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	defer response.Body.Close()
	if response.Header.Get(nodev1.VersionHeader) != c.protocol {
		return nodev1.ChallengeResponse{}, &ProtocolVersionError{Sent: c.protocol, Received: response.Header.Get(nodev1.VersionHeader)}
	}
	if response.StatusCode != http.StatusCreated {
		contents, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nodev1.ChallengeResponse{}, &HTTPStatusError{
			Method: http.MethodPost, Path: path, StatusCode: response.StatusCode,
			Status: response.Status, Body: string(contents),
		}
	}
	var result nodev1.ChallengeResponse
	if err := decodeBoundedJSON(response.Body, 16<<10, &result); err != nil {
		return nodev1.ChallengeResponse{}, fmt.Errorf("decode enrollment challenge response: %w", err)
	}
	if err := result.Validate(); err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	return result, nil
}

func (c *ControlClient) hasEnrollment() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enrollment != nil
}

func (c *ControlClient) httpClient() *http.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client
}

func newControlHTTPClient(roots *x509.CertPool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	return &http.Client{
		Timeout:       30 * time.Second,
		Transport:     transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c *ControlClient) enroll(ctx context.Context, value nodev1.EnrollRequest, bootstrap string) (nodev1.EnrollResponse, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nodev1.EnrollResponse{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/nodes/enroll", bytes.NewReader(encoded))
	if err != nil {
		return nodev1.EnrollResponse{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(nodeIncarnationHeader, c.incarnation)
	request.Header.Set(nodev1.VersionHeader, c.protocol)
	if bootstrap != "" {
		request.Header.Set("Authorization", "Ampule-Bootstrap "+bootstrap)
	}
	response, err := c.httpClient().Do(request)
	if err != nil {
		return nodev1.EnrollResponse{}, err
	}
	defer response.Body.Close()
	if response.Header.Get(nodev1.VersionHeader) != c.protocol {
		return nodev1.EnrollResponse{}, &ProtocolVersionError{Sent: c.protocol, Received: response.Header.Get(nodev1.VersionHeader)}
	}
	if response.StatusCode != http.StatusOK {
		// Enrollment requests contain a bearer-equivalent proof. Do not include
		// a server response body in the returned error because a proxy or debug
		// handler could echo that proof.
		return nodev1.EnrollResponse{}, &HTTPStatusError{
			Method: http.MethodPost, Path: "/internal/v1/nodes/enroll", StatusCode: response.StatusCode,
			Status: response.Status, Body: "response body omitted",
		}
	}
	var result nodev1.EnrollResponse
	if err := decodeBoundedJSON(response.Body, 16<<10, &result); err != nil {
		return nodev1.EnrollResponse{}, fmt.Errorf("decode enrollment response: %w", err)
	}
	return result, nil
}

func decodeBoundedJSON(reader io.Reader, limit int64, value any) error {
	contents, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return err
	}
	if int64(len(contents)) > limit {
		return fmt.Errorf("response exceeds %d bytes", limit)
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return errors.New("response contains more than one JSON value")
		}
		return err
	}
	return nil
}
