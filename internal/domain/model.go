package domain

import (
	"encoding/json"
	"time"
)

type SessionState string

const (
	SessionCreating SessionState = "creating"
	SessionActive   SessionState = "active"
	SessionPaused   SessionState = "paused"
	SessionClosing  SessionState = "closing"
	SessionClosed   SessionState = "closed"
	SessionFailed   SessionState = "failed"
)

type RequestState string

const (
	RequestAccepted     RequestState = "accepted"
	RequestRunning      RequestState = "running"
	RequestWaitingInput RequestState = "waiting_input"
	RequestCompleted    RequestState = "completed"
	RequestCancelled    RequestState = "cancelled"
	RequestFailed       RequestState = "failed"
)

type AttemptState string

const (
	AttemptProvisioning  AttemptState = "provisioning"
	AttemptBooting       AttemptState = "booting"
	AttemptRunning       AttemptState = "running"
	AttemptCheckpointing AttemptState = "checkpointing"
	AttemptStopped       AttemptState = "stopped"
	AttemptLost          AttemptState = "lost"
)

type CheckpointState string

const (
	CheckpointUploading CheckpointState = "uploading"
	CheckpointCommitted CheckpointState = "committed"
	CheckpointFailed    CheckpointState = "failed"
)

type AgentSession struct {
	ID                 string            `json:"id"`
	Harness            string            `json:"harness"`
	ExecutionPool      string            `json:"execution_pool"`
	ModelBinding       *ModelBinding     `json:"model_binding,omitempty"`
	ExecutionProfile   *ExecutionProfile `json:"execution_profile,omitempty"`
	State              SessionState      `json:"state"`
	ActiveAttemptID    string            `json:"active_attempt_id,omitempty"`
	LatestCheckpointID string            `json:"latest_checkpoint_id,omitempty"`
	Labels             map[string]string `json:"labels,omitempty"`
	CreatedAt          time.Time         `json:"created_at"`
	UpdatedAt          time.Time         `json:"updated_at"`
}

// ModelBinding is the non-secret, immutable model-access decision made when a
// session is created. Route endpoints and credentials deliberately do not cross
// this product-data boundary.
type ModelBinding struct {
	RouteID       string   `json:"route_id"`
	Revision      string   `json:"revision"`
	Protocol      string   `json:"protocol"`
	DefaultModel  string   `json:"default_model"`
	AllowedModels []string `json:"allowed_models"`
}

// ExecutionProfile is the immutable, non-secret runtime compatibility contract
// selected for a session. It deliberately describes only state that can affect
// workspace/harness compatibility; a workspace-only checkpoint is not coupled
// to a particular VMM or host-kernel version.
type ExecutionProfile struct {
	ID                   string            `json:"id"`
	Revision             string            `json:"revision"`
	Architecture         string            `json:"architecture"`
	GuestKernelDigest    string            `json:"guest_kernel_digest"`
	GuestImageVersion    string            `json:"guest_image_version"`
	GuestImageDigest     string            `json:"guest_image_digest"`
	SupervisorVersion    string            `json:"supervisor_version"`
	GuestProtocolVersion string            `json:"guest_protocol_version"`
	WorkspaceFormat      string            `json:"workspace_format"`
	HarnessVersions      map[string]string `json:"harness_versions"`
}

type Request struct {
	ID              string          `json:"id"`
	SessionID       string          `json:"session_id"`
	ClientToken     string          `json:"-"`
	State           RequestState    `json:"state"`
	NativeInput     json.RawMessage `json:"native_input"`
	AttemptID       string          `json:"attempt_id,omitempty"`
	NativeStreamKey string          `json:"native_stream_key,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type ExecutionAttempt struct {
	ID                   string            `json:"id"`
	SessionID            string            `json:"session_id"`
	Generation           int64             `json:"generation"`
	State                AttemptState      `json:"state"`
	NodeID               string            `json:"node_id,omitempty"`
	NodeIncarnationID    string            `json:"node_incarnation_id,omitempty"`
	ExecutionProfile     *ExecutionProfile `json:"execution_profile,omitempty"`
	RestoredCheckpointID string            `json:"restored_checkpoint_id,omitempty"`
	StartedAt            *time.Time        `json:"started_at,omitempty"`
	StoppedAt            *time.Time        `json:"stopped_at,omitempty"`
	CreatedAt            time.Time         `json:"created_at"`
	UpdatedAt            time.Time         `json:"updated_at"`
}

// WorkspaceRestore is the immutable, non-secret artifact reference passed to
// an execution node. Object-store authority remains node-local.
type WorkspaceRestore struct {
	CheckpointID   string `json:"checkpoint_id"`
	ManifestDigest string `json:"manifest_digest"`
	ManifestKey    string `json:"manifest_key"`
}

type Checkpoint struct {
	ID                       string          `json:"id"`
	SessionID                string          `json:"session_id"`
	AttemptID                string          `json:"attempt_id"`
	Generation               int64           `json:"generation"`
	State                    CheckpointState `json:"state"`
	WorkspaceManifestDigest  string          `json:"workspace_manifest_digest,omitempty"`
	WorkspaceManifestKey     string          `json:"workspace_manifest_key,omitempty"`
	WorkspaceObjectDigest    string          `json:"workspace_object_digest,omitempty"`
	WorkspaceObjectSizeBytes int64           `json:"workspace_object_size_bytes,omitempty"`
	FailureCode              string          `json:"failure_code,omitempty"`
	CreatedAt                time.Time       `json:"created_at"`
	CommittedAt              *time.Time      `json:"committed_at,omitempty"`
	FailedAt                 *time.Time      `json:"failed_at,omitempty"`
}
