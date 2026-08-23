package nodeagent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

const maxCheckpointDeliveries = 3

type checkpointResult = nodev1.CheckpointResult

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
	artifacts.SetObserver(a.metrics)
	result, err := artifacts.Prune(a.config.CheckpointCacheGC)
	if err != nil {
		return fmt.Errorf("initial checkpoint cache GC: %w", err)
	}
	if result.Shortfall {
		return fmt.Errorf("initial checkpoint cache GC could free only %d of %d required bytes", result.DeletedBytes, result.TargetBytes)
	}
	a.artifacts = artifacts
	a.manager.SetCheckpointManager(artifacts)
	a.logCacheGC("startup", result, nil)
	return nil
}

func (a *Agent) cacheGCLoop(ctx context.Context) {
	delay := a.config.CheckpointCacheGCInterval
	maximumDelay := delay * 8
	for {
		if !wait(ctx, delay) {
			return
		}
		result, err := a.artifacts.Prune(a.config.CheckpointCacheGC)
		a.logCacheGC("periodic", result, err)
		if err != nil || result.Shortfall {
			delay = min(delay*2, maximumDelay)
		} else {
			delay = a.config.CheckpointCacheGCInterval
		}
	}
}

func (a *Agent) logCacheGC(trigger string, result checkpointartifact.GCResult, err error) {
	a.metrics.ObserveCacheGC(trigger, result, err)
	if err != nil {
		a.logger.Error("checkpoint cache GC failed", "trigger", trigger, "error", err)
		return
	}
	if result.Shortfall {
		a.logger.Error("checkpoint cache GC pressure remains",
			"trigger", trigger, "target_bytes", result.TargetBytes,
			"deleted_bytes", result.DeletedBytes, "cache_bytes", result.AfterBytes)
		return
	}
	if result.Pressure {
		a.logger.Info("checkpoint cache GC completed",
			"trigger", trigger, "deleted_files", result.DeletedFiles,
			"deleted_bytes", result.DeletedBytes, "cache_bytes", result.AfterBytes)
	}
}

func (a *Agent) handleCheckpoint(ctx context.Context, command Command) error {
	var payload CheckpointPayload
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		return fmt.Errorf("decode checkpoint command: %w", err)
	}
	if err := payload.Validate(); err != nil {
		return fmt.Errorf("invalid checkpoint command: %w", err)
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
