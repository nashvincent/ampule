// Package nodev1 defines the complete Ampule control-plane to execution-node
// wire contract. Both endpoints must use these types. This protocol is an
// internal, coordinated-upgrade API; it is not part of the public product API.
package nodev1

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ampule-project/ampule/internal/domain"
)

const (
	Version           = "1"
	VersionHeader     = "X-Ampule-Node-Protocol-Version"
	IncarnationHeader = "X-Ampule-Node-Incarnation"
)

const (
	AttestationLocalPSK = "local-psk"
	AttestationAWSSigV4 = "aws-sts-sigv4"
)

type AWSSigV4Proof struct {
	ChallengeID   string              `json:"challenge_id"`
	PresignedURL  string              `json:"presigned_url"`
	SignedHeaders map[string][]string `json:"signed_headers"`
}

type EnrollmentAttestation struct {
	Type     string         `json:"type"`
	AWSSigV4 *AWSSigV4Proof `json:"aws_sigv4,omitempty"`
}

type ChallengeRequest struct {
	NodeID        string `json:"node_id"`
	IncarnationID string `json:"incarnation_id"`
	Pool          string `json:"pool"`
	Attestation   string `json:"attestation"`
}

func (r ChallengeRequest) Validate() error {
	if !validIdentityPart(r.NodeID) || !validIdentityPart(r.IncarnationID) || !validIdentityPart(r.Pool) {
		return errors.New("node_id, incarnation_id, and pool are required and must not exceed 255 bytes")
	}
	if r.Attestation != AttestationAWSSigV4 {
		return fmt.Errorf("unsupported attestation type %q", r.Attestation)
	}
	return nil
}

type ChallengeResponse struct {
	ChallengeID     string    `json:"challenge_id"`
	Challenge       string    `json:"challenge"`
	ExpiresAt       time.Time `json:"expires_at"`
	ProtocolVersion string    `json:"protocol_version"`
}

func (r ChallengeResponse) Validate() error {
	if strings.TrimSpace(r.ChallengeID) == "" || len(r.ChallengeID) > 255 ||
		strings.TrimSpace(r.Challenge) == "" || len(r.Challenge) > 255 ||
		r.ExpiresAt.IsZero() || r.ProtocolVersion != Version {
		return errors.New("challenge response does not contain a valid challenge")
	}
	return nil
}

type EnrollRequest struct {
	NodeID        string                `json:"node_id"`
	IncarnationID string                `json:"incarnation_id"`
	Pool          string                `json:"pool"`
	Attestation   EnrollmentAttestation `json:"attestation"`
}

func (r EnrollRequest) Validate() error {
	if !validIdentityPart(r.NodeID) || !validIdentityPart(r.IncarnationID) || !validIdentityPart(r.Pool) {
		return errors.New("node_id, incarnation_id, and pool are required and must not exceed 255 bytes")
	}
	switch r.Attestation.Type {
	case AttestationLocalPSK:
		if r.Attestation.AWSSigV4 != nil {
			return errors.New("local-psk attestation must not contain an AWS proof")
		}
	case AttestationAWSSigV4:
		proof := r.Attestation.AWSSigV4
		if proof == nil || strings.TrimSpace(proof.ChallengeID) == "" || len(proof.ChallengeID) > 255 ||
			strings.TrimSpace(proof.PresignedURL) == "" || len(proof.PresignedURL) > 8192 ||
			len(proof.SignedHeaders) == 0 || len(proof.SignedHeaders) > 64 {
			return errors.New("aws-sts-sigv4 attestation requires a bounded challenge_id, presigned_url, and signed_headers")
		}
		totalHeaderBytes := 0
		for name, values := range proof.SignedHeaders {
			if strings.TrimSpace(name) == "" || len(name) > 255 || len(values) == 0 || len(values) > 16 {
				return errors.New("aws-sts-sigv4 signed headers are invalid")
			}
			totalHeaderBytes += len(name)
			for _, value := range values {
				if len(value) > 8192 {
					return errors.New("aws-sts-sigv4 signed header value is too large")
				}
				totalHeaderBytes += len(value)
			}
		}
		if totalHeaderBytes > 64<<10 {
			return errors.New("aws-sts-sigv4 signed headers are too large")
		}
	default:
		return fmt.Errorf("unsupported attestation type %q", r.Attestation.Type)
	}
	return nil
}

func validIdentityPart(value string) bool {
	return strings.TrimSpace(value) != "" && len(value) <= 128 && !strings.ContainsAny(value, "\r\n\x00")
}

type EnrollResponse struct {
	AccessToken      string    `json:"access_token"`
	TokenType        string    `json:"token_type"`
	ExpiresAt        time.Time `json:"expires_at"`
	ExpiresInSeconds int64     `json:"expires_in_seconds"`
	ProtocolVersion  string    `json:"protocol_version"`
}

func (r EnrollResponse) Validate() error {
	if r.AccessToken == "" || r.TokenType != "Bearer" || r.ExpiresAt.IsZero() ||
		r.ExpiresInSeconds < 60 || r.ExpiresInSeconds > int64((24*time.Hour)/time.Second) || r.ProtocolVersion != Version {
		return errors.New("enrollment response does not contain a valid negotiated bearer credential")
	}
	return nil
}

type CommandKind string

const (
	CommandAttemptStart     CommandKind = "attempt.start"
	CommandRequestInput     CommandKind = "request.input"
	CommandRequestInputEOF  CommandKind = "request.input_eof"
	CommandAttemptStop      CommandKind = "attempt.stop"
	CommandAttemptFail      CommandKind = "attempt.fail"
	CommandCheckpointCreate CommandKind = "checkpoint.create"
)

func (k CommandKind) Known() bool {
	switch k {
	case CommandAttemptStart, CommandRequestInput, CommandRequestInputEOF, CommandAttemptStop, CommandAttemptFail, CommandCheckpointCreate:
		return true
	default:
		return false
	}
}

type Capacity struct {
	VCPUs       int   `json:"vcpus"`
	MemoryBytes int64 `json:"memory_bytes"`
	MaxMicroVMs int   `json:"max_microvms"`
}

func (c Capacity) Validate() error {
	if c.VCPUs <= 0 || c.MemoryBytes <= 0 || c.MaxMicroVMs <= 0 {
		return errors.New("vcpus, memory_bytes, and max_microvms must be positive")
	}
	return nil
}

type RegisterRequest struct {
	ID               string                  `json:"node_id"`
	IncarnationID    string                  `json:"incarnation_id"`
	Pool             string                  `json:"pool"`
	Architecture     string                  `json:"architecture"`
	Capacity         Capacity                `json:"capacity"`
	ExecutionProfile domain.ExecutionProfile `json:"execution_profile"`
}

func (r RegisterRequest) Validate() error {
	if strings.TrimSpace(r.ID) == "" || strings.TrimSpace(r.IncarnationID) == "" ||
		strings.TrimSpace(r.Pool) == "" || strings.TrimSpace(r.Architecture) == "" {
		return errors.New("node_id, incarnation_id, pool, and architecture are required")
	}
	return r.Capacity.Validate()
}

type RegisterResponse struct {
	Status          string `json:"status"`
	ProtocolVersion string `json:"protocol_version"`
}

func (r RegisterResponse) Validate() error {
	if r.Status != "registered" || r.ProtocolVersion != Version {
		return errors.New("registration response does not confirm the negotiated protocol")
	}
	return nil
}

type Command struct {
	ID            int64           `json:"id"`
	NodeID        string          `json:"node_id"`
	AttemptID     string          `json:"attempt_id,omitempty"`
	Kind          CommandKind     `json:"kind"`
	Payload       json.RawMessage `json:"payload"`
	DeliveryCount int             `json:"delivery_count"`
}

func (c Command) Validate() error {
	if c.ID <= 0 || c.NodeID == "" || c.Kind == "" || c.DeliveryCount <= 0 || !json.Valid(c.Payload) {
		return errors.New("command id, node_id, kind, delivery_count, and valid payload are required")
	}
	if c.AttemptID == "" {
		return errors.New("attempt_id is required")
	}
	return nil
}

type AckRequest struct {
	Error string `json:"error"`
}

type EventAccepted struct {
	Sequence int64 `json:"sequence"`
}

type AttemptStart struct {
	AttemptID        string                   `json:"attempt_id"`
	SessionID        string                   `json:"session_id"`
	RequestID        string                   `json:"request_id"`
	Generation       int64                    `json:"generation"`
	Harness          string                   `json:"harness"`
	Input            json.RawMessage          `json:"input"`
	ModelBinding     *domain.ModelBinding     `json:"model_binding,omitempty"`
	ExecutionProfile *domain.ExecutionProfile `json:"execution_profile,omitempty"`
	WorkspaceRestore *domain.WorkspaceRestore `json:"workspace_restore,omitempty"`
}

func (p AttemptStart) Validate() error {
	if p.AttemptID == "" || p.SessionID == "" || p.RequestID == "" || p.Generation <= 0 ||
		p.Harness == "" || !json.Valid(p.Input) {
		return errors.New("attempt start identity, generation, harness, and valid input are required")
	}
	return nil
}

type RequestInput struct {
	DataUTF8 string `json:"data_utf8"`
}

type CheckpointCreate struct {
	CheckpointID string `json:"checkpoint_id"`
	SessionID    string `json:"session_id"`
	AttemptID    string `json:"attempt_id"`
	Generation   int64  `json:"generation"`
}

func (p CheckpointCreate) Validate() error {
	if p.CheckpointID == "" || p.SessionID == "" || p.AttemptID == "" || p.Generation <= 0 {
		return errors.New("checkpoint_id, session_id, attempt_id, and positive generation are required")
	}
	return nil
}

type CheckpointResult struct {
	Generation               int64  `json:"generation"`
	State                    string `json:"state"`
	WorkspaceManifestDigest  string `json:"workspace_manifest_digest,omitempty"`
	WorkspaceManifestKey     string `json:"workspace_manifest_key,omitempty"`
	WorkspaceObjectDigest    string `json:"workspace_object_digest,omitempty"`
	WorkspaceObjectSizeBytes int64  `json:"workspace_object_size_bytes,omitempty"`
	FailureCode              string `json:"failure_code,omitempty"`
}

func (r CheckpointResult) Validate() error {
	if r.Generation <= 0 {
		return errors.New("positive generation is required")
	}
	switch r.State {
	case "committed":
		if r.WorkspaceManifestDigest == "" || r.WorkspaceManifestKey == "" ||
			r.WorkspaceObjectDigest == "" || r.WorkspaceObjectSizeBytes <= 0 || r.FailureCode != "" {
			return errors.New("committed checkpoint result requires artifact fields and no failure_code")
		}
	case "failed":
		if r.FailureCode == "" || r.WorkspaceManifestDigest != "" || r.WorkspaceManifestKey != "" ||
			r.WorkspaceObjectDigest != "" || r.WorkspaceObjectSizeBytes != 0 {
			return errors.New("failed checkpoint result requires only failure_code")
		}
	default:
		return fmt.Errorf("unsupported checkpoint result state %q", r.State)
	}
	return nil
}
