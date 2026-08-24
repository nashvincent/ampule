package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ampule-project/ampule/internal/capacity"
)

const maxCapacityResponseBytes = 4 << 20
const maxInventoryTargetsPerRequest = 500

type capacityClient struct {
	baseURL        *url.URL
	credentialPath string
	client         *http.Client
}

func newCapacityClient(rawURL, credentialPath string) (*capacityClient, error) {
	baseURL, err := url.Parse(rawURL)
	if err != nil || baseURL.Scheme == "" || baseURL.Host == "" || baseURL.User != nil || baseURL.RawQuery != "" || baseURL.Fragment != "" {
		return nil, errors.New("AMPULE_CAPACITY_URL must be an absolute HTTP(S) URL without credentials, query, or fragment")
	}
	baseURL.Path = strings.TrimRight(baseURL.Path, "/")
	if strings.TrimSpace(credentialPath) == "" {
		return nil, errors.New("AMPULE_OPERATOR_CREDENTIAL_PATH is required")
	}
	return &capacityClient{
		baseURL:        baseURL,
		credentialPath: credentialPath,
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// snapshot is intentionally unauthenticated: it contains aggregate demand
// only and is reachable solely through the cluster-internal operations
// service. Node inventory and mutations use the operator credential.
func (c *capacityClient) snapshot(ctx context.Context) (capacity.Snapshot, error) {
	var result capacity.Snapshot
	if err := c.doJSON(ctx, http.MethodGet, "/internal/v1/capacity/demand", nil, false, &result); err != nil {
		return capacity.Snapshot{}, err
	}
	return result, nil
}

func (c *capacityClient) nodes(ctx context.Context, pool string, targets []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
	if len(targets) == 0 {
		return c.nodeInventoryPage(ctx, capacity.NodeInventoryRequest{ExecutionPool: pool})
	}
	result := capacity.NodeInventory{Items: make([]capacity.NodeInventoryItem, 0)}
	seen := make(map[string]struct{})
	pages := 0
	for start := 0; start < len(targets); start += maxInventoryTargetsPerRequest {
		end := start + maxInventoryTargetsPerRequest
		if end > len(targets) {
			end = len(targets)
		}
		page, err := c.nodeInventoryPage(ctx, capacity.NodeInventoryRequest{ExecutionPool: pool, Targets: targets[start:end]})
		if err != nil {
			return capacity.NodeInventory{}, fmt.Errorf("read node inventory target batch %d: %w", pages+1, err)
		}
		pages++
		result.Truncated = result.Truncated || page.Truncated
		for _, item := range page.Items {
			key := item.NodeID + "\x00" + item.IncarnationID
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			result.Items = append(result.Items, item)
		}
	}
	// Multiple HTTP reads are not one database snapshot. Targeted lifecycle
	// evidence remains exact, but ordinary fleet planning must hold rather than
	// act on a merged generic inventory that may have changed between pages.
	if pages > 1 {
		result.Truncated = true
	}
	return result, nil
}

func (c *capacityClient) nodeInventoryPage(ctx context.Context, request capacity.NodeInventoryRequest) (capacity.NodeInventory, error) {
	var result capacity.NodeInventory
	if err := c.doJSON(ctx, http.MethodPost, "/internal/v1/capacity/node-inventory", request, true, &result); err != nil {
		return capacity.NodeInventory{}, err
	}
	return result, nil
}

func (c *capacityClient) fleetPolicy(ctx context.Context, pool string) (capacity.AWSFleetPolicyIdentity, error) {
	var result capacity.AWSFleetPolicyIdentity
	path := "/internal/v1/capacity/aws-fleet-policy?execution_pool=" + url.QueryEscape(pool)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, true, &result); err != nil {
		return capacity.AWSFleetPolicyIdentity{}, err
	}
	return result, nil
}

func (c *capacityClient) nodeAction(ctx context.Context, request capacity.NodeActionRequest) error {
	return c.doJSON(ctx, http.MethodPost, "/internal/v1/capacity/node-actions", request, true, nil)
}

func (c *capacityClient) doJSON(ctx context.Context, method, path string, input any, authenticated bool, output any) error {
	target := *c.baseURL
	target.Path += strings.SplitN(path, "?", 2)[0]
	if parts := strings.SplitN(path, "?", 2); len(parts) == 2 {
		target.RawQuery = parts[1]
	}
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if authenticated {
		contents, err := os.ReadFile(c.credentialPath)
		if err != nil {
			return fmt.Errorf("read operator credential: %w", err)
		}
		credential := strings.TrimSpace(string(contents))
		if len(credential) < 32 || len(credential) > 4096 || strings.ContainsAny(credential, "\r\n\x00") {
			return errors.New("operator credential file is invalid")
		}
		request.Header.Set("Authorization", "Ampule-Operator "+credential)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("capacity API returned %s: %s", response.Status, strings.TrimSpace(string(message)))
	}
	if output == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxCapacityResponseBytes))
		return nil
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, maxCapacityResponseBytes))
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("decode capacity API response: %w", err)
	}
	return nil
}
