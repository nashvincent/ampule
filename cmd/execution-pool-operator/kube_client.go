package main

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
	"strings"
	"time"
)

const (
	serviceAccountToken  = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	serviceAccountCA     = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	executionPoolPath    = "/apis/execution.ampule.io/v1alpha1/executionpools"
	maxKubeResponseBytes = 8 << 20
)

type objectMeta struct {
	Name            string `json:"name"`
	UID             string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
	Generation      int64  `json:"generation"`
}

type executionPoolSpec struct {
	Provider                 string              `json:"provider"`
	Architecture             string              `json:"architecture"`
	ExecutionProfileRevision string              `json:"executionProfileRevision"`
	Limits                   executionPoolLimits `json:"limits"`
	AWS                      *executionPoolAWS   `json:"aws,omitempty"`
}

type executionPoolLimits struct {
	MinNodes           int `json:"minNodes"`
	MaxNodes           int `json:"maxNodes"`
	MaxMicroVMsPerNode int `json:"maxMicroVMsPerNode"`
}

type executionPoolAWS struct {
	AccountID                string `json:"accountID"`
	Region                   string `json:"region"`
	AutoScalingGroupName     string `json:"autoScalingGroupName"`
	LaunchTemplateID         string `json:"launchTemplateID"`
	LaunchTemplateVersion    string `json:"launchTemplateVersion"`
	AdmissionPolicyRevision  string `json:"admissionPolicyRevision"`
	ScaleDownDelaySeconds    int    `json:"scaleDownDelaySeconds"`
	RegistrationGraceSeconds int    `json:"registrationGraceSeconds"`
	DrainDeadlineSeconds     int    `json:"drainDeadlineSeconds"`
	TerminationHookName      string `json:"terminationHookName"`
}

type executionPoolStatus struct {
	ObservedGeneration               int64                                   `json:"observedGeneration"`
	DesiredNodes                     int                                     `json:"desiredNodes"`
	ASGDesiredNodes                  int                                     `json:"asgDesiredNodes"`
	ASGCurrentNodes                  int                                     `json:"asgCurrentNodes"`
	RegisteredNodes                  int                                     `json:"registeredNodes"`
	ReadyNodes                       int                                     `json:"readyNodes"`
	BusyNodes                        int                                     `json:"busyNodes"`
	DrainingNodes                    int                                     `json:"drainingNodes"`
	QueuedRequests                   int64                                   `json:"queuedRequests"`
	IdleSince                        *time.Time                              `json:"idleSince"`
	LastFreshDemandAt                *time.Time                              `json:"lastFreshDemandAt"`
	LastReconciledAt                 *time.Time                              `json:"lastReconciledAt"`
	ScaleInOperation                 *scaleInOperationStatus                 `json:"scaleInOperation"`
	UnregisteredReplacementOperation *unregisteredReplacementOperationStatus `json:"unregisteredReplacementOperation"`
	TerminationLifecycleOperations   []terminationLifecycleOperationStatus   `json:"terminationLifecycleOperations,omitempty"`
	Conditions                       []condition                             `json:"conditions"`
}

type terminationLifecycleOperationStatus struct {
	InstanceID             string     `json:"instanceID"`
	NodeID                 string     `json:"nodeID"`
	IncarnationID          string     `json:"incarnationID,omitempty"`
	Phase                  string     `json:"phase"`
	StartedAt              time.Time  `json:"startedAt"`
	DeadlineAt             time.Time  `json:"deadlineAt"`
	LastHeartbeatAttemptAt *time.Time `json:"lastHeartbeatAttemptAt,omitempty"`
}

type scaleInOperationStatus struct {
	NodeID        string    `json:"nodeID"`
	IncarnationID string    `json:"incarnationID"`
	InstanceID    string    `json:"instanceID"`
	Phase         string    `json:"phase"`
	StartedAt     time.Time `json:"startedAt"`
	DeadlineAt    time.Time `json:"deadlineAt"`
}

type unregisteredReplacementOperationStatus struct {
	InstanceID string    `json:"instanceID"`
	Phase      string    `json:"phase"`
	StartedAt  time.Time `json:"startedAt"`
	DeadlineAt time.Time `json:"deadlineAt"`
}

type executionPool struct {
	Metadata objectMeta          `json:"metadata"`
	Spec     executionPoolSpec   `json:"spec"`
	Status   executionPoolStatus `json:"status"`
}

type executionPoolList struct {
	Items []executionPool `json:"items"`
}

type condition struct {
	Type               string    `json:"type"`
	Status             string    `json:"status"`
	Reason             string    `json:"reason"`
	Message            string    `json:"message"`
	LastTransitionTime time.Time `json:"lastTransitionTime"`
}

type kubeClient struct {
	baseURL   string
	tokenPath string
	client    *http.Client
}

func newInClusterKubeClient() (*kubeClient, error) {
	host := os.Getenv("KUBERNETES_SERVICE_HOST")
	port := os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")
	if port == "" {
		port = os.Getenv("KUBERNETES_SERVICE_PORT")
	}
	if host == "" || port == "" {
		return nil, errors.New("KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT are required")
	}
	caBytes, err := os.ReadFile(serviceAccountCA)
	if err != nil {
		return nil, fmt.Errorf("read service account CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caBytes) {
		return nil, errors.New("service account CA contains no certificates")
	}
	return &kubeClient{
		baseURL:   "https://" + host + ":" + port,
		tokenPath: serviceAccountToken,
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		},
	}, nil
}

func (c *kubeClient) listPools(ctx context.Context) ([]executionPool, error) {
	var result executionPoolList
	if err := c.do(ctx, http.MethodGet, executionPoolPath, nil, &result, ""); err != nil {
		return nil, err
	}
	return result.Items, nil
}

func (c *kubeClient) patchStatus(ctx context.Context, metadata objectMeta, status executionPoolStatus) (executionPool, error) {
	body := map[string]any{
		"metadata": map[string]string{"uid": metadata.UID, "resourceVersion": metadata.ResourceVersion},
		"status":   status,
	}
	path := executionPoolPath + "/" + url.PathEscape(metadata.Name) + "/status"
	var updated executionPool
	if err := c.do(ctx, http.MethodPatch, path, body, &updated, "application/merge-patch+json"); err != nil {
		return executionPool{}, err
	}
	return updated, nil
}

func (c *kubeClient) do(ctx context.Context, method, path string, input, output any, contentType string) error {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	token, err := os.ReadFile(c.tokenPath)
	if err != nil {
		return fmt.Errorf("read Kubernetes service-account token: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	request.Header.Set("Accept", "application/json")
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("Kubernetes returned %s: %s", response.Status, strings.TrimSpace(string(message)))
	}
	if output == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxKubeResponseBytes)).Decode(output); err != nil {
		return fmt.Errorf("decode Kubernetes response: %w", err)
	}
	return nil
}
