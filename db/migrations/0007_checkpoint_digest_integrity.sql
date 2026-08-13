-- Keep the durable restore pointer self-authenticating even if an internal
-- caller bypasses application validation. Migration 0006 was already applied
-- by local pre-release deployments before this stronger invariant was added.
ALTER TABLE checkpoints
    ADD CONSTRAINT checkpoints_content_address_integrity_check
    CHECK (
        state <> 'committed'
        OR (
            workspace_manifest_digest ~ '^sha256:[0-9a-f]{64}$'
            AND workspace_object_digest ~ '^sha256:[0-9a-f]{64}$'
            AND workspace_manifest_key =
                'workspace/manifests/sha256/' || substr(workspace_manifest_digest, 8) || '.json'
        )
    );
