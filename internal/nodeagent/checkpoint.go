package nodeagent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
)

const maxCheckpointDeliveries = 3

type checkpointResult struct {
	Generation               int64  `json:"generation"`
	State                    string `json:"state"`
	WorkspaceManifestDigest  string `json:"workspace_manifest_digest,omitempty"`
	WorkspaceManifestKey     string `json:"workspace_manifest_key,omitempty"`
	WorkspaceObjectDigest    string `json:"workspace_object_digest,omitempty"`
	WorkspaceObjectSizeBytes int64  `json:"workspace_object_size_bytes,omitempty"`
	FailureCode              string `json:"failure_code,omitempty"`
}

func (a *Agent) configureCheckpointStorage(ctx context.Context) error {
	var store checkpointartifact.Store
	if a.config.CheckpointBucket == "" {
		if a.config.CheckpointLocalDir == "" {
			return fmt.Errorf("checkpoint storage is required")
		}
		store = checkpointartifact.FilesystemStore{Root: a.config.CheckpointLocalDir}
	} else {
		s3Store, err := checkpointartifact.NewS3Store(ctx, checkpointartifact.S3Config{
			Endpoint:             a.config.CheckpointEndpoint,
			Bucket:               a.config.CheckpointBucket,
			Region:               a.config.CheckpointRegion,
			PathStyle:            a.config.CheckpointPathStyle,
			CreateBucket:         a.config.CheckpointCreateBucket,
			CredentialsDirectory: a.config.CredentialsDirectory,
		})
		if err != nil {
			return fmt.Errorf("configure checkpoint object store: %w", err)
		}
		store = s3Store
	}
	artifacts, err := checkpointartifact.NewManager(store, a.config.CheckpointCacheDir, a.config.ExecutionProfile)
	if err != nil {
		return fmt.Errorf("configure checkpoint cache: %w", err)
	}
	a.manager.SetCheckpointManager(artifacts)
	return nil
}

func (a *Agent) handleCheckpoint(ctx context.Context, command Command) error {
	var payload CheckpointPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		return fmt.Errorf("decode checkpoint command: %w", err)
	}
	if payload.AttemptID != command.AttemptID {
		return fmt.Errorf("checkpoint command attempt identity mismatch")
	}
	artifact, createErr := a.manager.CreateCheckpoint(ctx, payload)
	result := checkpointResult{Generation: payload.Generation, State: "committed"}
	if createErr != nil {
		if command.DeliveryCount < maxCheckpointDeliveries {
			return fmt.Errorf("%w: create workspace checkpoint after delivery %d: %v", errRetryCommand, command.DeliveryCount, createErr)
		}
		result.State = "failed"
		result.FailureCode = "checkpoint_create_failed"
		a.logger.Error("workspace checkpoint failed", "checkpoint_id", payload.CheckpointID, "attempt_id", payload.AttemptID, "error", createErr)
	} else {
		result.WorkspaceManifestDigest = artifact.ManifestDigest
		result.WorkspaceManifestKey = artifact.ManifestKey
		result.WorkspaceObjectDigest = artifact.WorkspaceObjectDigest
		result.WorkspaceObjectSizeBytes = artifact.WorkspaceObjectSize
	}
	if err := a.client.PutCheckpointResult(ctx, a.config.NodeID, payload.AttemptID, payload.CheckpointID, result); err != nil {
		return fmt.Errorf("%w: report checkpoint result: %v", errRetryCommand, err)
	}
	return nil
}
