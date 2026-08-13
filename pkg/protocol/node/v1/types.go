package nodev1

import (
	"encoding/json"
	"errors"
	"time"
)

const Version = "1"

type Kind string

const (
	KindRegister          Kind = "node.register"
	KindHeartbeat         Kind = "node.heartbeat"
	KindStartAttempt      Kind = "attempt.start"
	KindStopAttempt       Kind = "attempt.stop"
	KindCheckpointAttempt Kind = "attempt.checkpoint"
	KindAttemptStatus     Kind = "attempt.status"
)

type Envelope struct {
	Version   string          `json:"version"`
	Kind      Kind            `json:"kind"`
	MessageID string          `json:"message_id"`
	SentAt    time.Time       `json:"sent_at"`
	Payload   json.RawMessage `json:"payload"`
}

func (e Envelope) Validate() error {
	if e.Version != Version {
		return errors.New("unsupported node protocol version")
	}
	if e.MessageID == "" || e.Kind == "" {
		return errors.New("message_id and kind are required")
	}
	return nil
}

type Register struct {
	NodeID       string            `json:"node_id"`
	Pool         string            `json:"pool"`
	Architecture string            `json:"architecture"`
	Capacity     Capacity          `json:"capacity"`
	Labels       map[string]string `json:"labels,omitempty"`
}

type Capacity struct {
	VCPUs       int   `json:"vcpus"`
	MemoryBytes int64 `json:"memory_bytes"`
	DiskBytes   int64 `json:"disk_bytes"`
}

type StartAttempt struct {
	AttemptID           string `json:"attempt_id"`
	SessionID           string `json:"session_id"`
	Generation          int64  `json:"generation"`
	GuestImage          string `json:"guest_image"`
	WorkspaceCheckpoint string `json:"workspace_checkpoint,omitempty"`
	SessionCheckpoint   string `json:"session_checkpoint,omitempty"`
	SupervisorAuthToken string `json:"supervisor_auth_token"`
}
