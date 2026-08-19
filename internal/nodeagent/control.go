package nodeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

type ControlClient struct {
	baseURL     string
	incarnation string
	protocol    string
	client      *http.Client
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
		client:      &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *ControlClient) Register(ctx context.Context, config Config) error {
	if c.incarnation == "" {
		c.incarnation = config.NodeIncarnationID
	}
	if c.incarnation != config.NodeIncarnationID {
		return fmt.Errorf("control client incarnation does not match node registration")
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
	response, err := c.client.Do(request)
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
