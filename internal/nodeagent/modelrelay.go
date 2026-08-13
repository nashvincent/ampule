package nodeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type modelRelayClient struct {
	sourceIP string
	client   *http.Client
}

func newModelRelayClient(socketPath, sourceIP string) *modelRelayClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &modelRelayClient{
		sourceIP: sourceIP,
		client:   &http.Client{Transport: transport, Timeout: 5 * time.Second},
	}
}

func (c *modelRelayClient) activate(ctx context.Context, attemptID string, binding ModelBinding) (string, error) {
	body := map[string]string{
		"attempt_id":     attemptID,
		"route_id":       binding.RouteID,
		"route_revision": binding.Revision,
	}
	var response struct {
		LocalBaseURL string `json:"local_base_url"`
	}
	if err := c.doJSON(ctx, http.MethodPut, body, &response, http.StatusOK); err != nil {
		return "", fmt.Errorf("activate model relay: %w", err)
	}
	parsed, err := url.Parse(response.LocalBaseURL)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" {
		return "", fmt.Errorf("model relay returned invalid local base URL")
	}
	return strings.TrimRight(response.LocalBaseURL, "/"), nil
}

func (c *modelRelayClient) deactivate(ctx context.Context, attemptID string) error {
	if err := c.doJSON(ctx, http.MethodDelete, map[string]string{"attempt_id": attemptID}, nil, http.StatusNoContent); err != nil {
		return fmt.Errorf("deactivate model relay: %w", err)
	}
	return nil
}

func (c *modelRelayClient) doJSON(ctx context.Context, method string, value, responseValue any, wantedStatus int) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	path := "/v1/bindings/" + url.PathEscape(c.sourceIP)
	request, err := http.NewRequestWithContext(ctx, method, "http://unix"+path, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != wantedStatus {
		contents, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("%s returned %s: %s", path, response.Status, contents)
	}
	if responseValue != nil {
		if err := json.NewDecoder(response.Body).Decode(responseValue); err != nil {
			return fmt.Errorf("decode relay response: %w", err)
		}
	}
	return nil
}
