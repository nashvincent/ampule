-- A terminal guest process is not a durable Request until its quiesced
-- workspace has been committed to the portable object store.
ALTER TABLE execution_attempts
    ADD COLUMN terminal_event text,
    ADD COLUMN terminal_exit_code integer,
    ADD COLUMN terminal_request_state text
        CHECK (terminal_request_state IN ('completed', 'cancelled', 'failed')),
    ADD COLUMN terminal_native_sequence bigint,
    ADD COLUMN terminal_event_sequence bigint,
    ADD COLUMN terminal_received_at timestamptz;

-- The original schema reserved separate workspace and harness-session
-- manifests. Harness state now lives below /workspace, and the content
-- address is not known when the upload row is reserved.
ALTER TABLE checkpoints
    ALTER COLUMN workspace_manifest_key DROP NOT NULL,
    ALTER COLUMN session_manifest_key DROP NOT NULL,
    ADD COLUMN workspace_manifest_digest text,
    ADD COLUMN workspace_object_digest text,
    ADD COLUMN workspace_object_size_bytes bigint
        CHECK (workspace_object_size_bytes > 0),
    ADD COLUMN failure_code text,
    ADD COLUMN failed_at timestamptz;

-- The pre-MVP table shape could contain local-only placeholder rows but did
-- not record enough information to authenticate or restore a portable object.
-- Preserve their audit rows as failed and stop advertising them as restore
-- points before validating the new state-dependent invariant.
UPDATE agent_sessions
SET latest_checkpoint_id = NULL, updated_at = now()
WHERE latest_checkpoint_id IS NOT NULL;

UPDATE checkpoints
SET state = 'failed',
    workspace_manifest_key = NULL,
    session_manifest_key = NULL,
    committed_at = NULL,
    failure_code = 'legacy_checkpoint_not_portable',
    failed_at = now()
WHERE workspace_manifest_digest IS NULL
   OR workspace_object_digest IS NULL
   OR workspace_object_size_bytes IS NULL;

-- Older schemas did not enforce that a checkpoint's duplicated session and
-- generation matched its referenced attempt. Normalize product-created legacy
-- rows before installing the composite identity fence. They also permitted
-- multiple nonportable rows to reference one attempt through distinct copied
-- session/generation values. Retain the newest audit row for each attempt.
ALTER TABLE checkpoints
    DROP CONSTRAINT checkpoints_session_id_generation_key;

DELETE FROM checkpoints c
USING (
    SELECT id, row_number() OVER (
        PARTITION BY attempt_id ORDER BY created_at DESC, id DESC
    ) AS retained_rank
    FROM checkpoints
) ranked
WHERE c.id = ranked.id AND ranked.retained_rank > 1;

UPDATE checkpoints c
SET session_id = a.session_id,
    generation = a.generation
FROM execution_attempts a
WHERE c.attempt_id = a.id
  AND (c.session_id <> a.session_id OR c.generation <> a.generation);

ALTER TABLE checkpoints
    ADD CONSTRAINT checkpoints_session_id_generation_key
    UNIQUE (session_id, generation);

ALTER TABLE execution_attempts
    ADD CONSTRAINT execution_attempts_session_id_generation_unique
    UNIQUE (session_id, id, generation);

ALTER TABLE checkpoints
    ADD CONSTRAINT checkpoints_attempt_identity_fk
    FOREIGN KEY (session_id, attempt_id, generation)
    REFERENCES execution_attempts(session_id, id, generation)
    ON DELETE RESTRICT,
    ADD CONSTRAINT checkpoints_result_integrity_check
    CHECK (
        (state = 'uploading' AND workspace_manifest_digest IS NULL
             AND workspace_manifest_key IS NULL AND workspace_object_digest IS NULL
             AND workspace_object_size_bytes IS NULL AND committed_at IS NULL
             AND failure_code IS NULL AND failed_at IS NULL)
        OR
        (state = 'committed' AND workspace_manifest_digest IS NOT NULL
             AND workspace_manifest_key IS NOT NULL AND workspace_object_digest IS NOT NULL
             AND workspace_object_size_bytes IS NOT NULL AND committed_at IS NOT NULL
             AND failure_code IS NULL AND failed_at IS NULL)
        OR
        (state = 'failed' AND workspace_manifest_digest IS NULL
             AND workspace_manifest_key IS NULL AND workspace_object_digest IS NULL
             AND workspace_object_size_bytes IS NULL AND committed_at IS NULL
             AND failure_code IS NOT NULL AND failed_at IS NOT NULL)
    );

CREATE UNIQUE INDEX checkpoints_attempt_unique
    ON checkpoints (attempt_id);

ALTER TABLE node_commands
    DROP CONSTRAINT node_commands_kind_check;

ALTER TABLE node_commands
    ADD CONSTRAINT node_commands_kind_check
    CHECK (kind IN (
        'attempt.start',
        'request.input',
        'request.input_eof',
        'attempt.stop',
        'checkpoint.create'
    ));

CREATE UNIQUE INDEX node_commands_attempt_checkpoint_unique
    ON node_commands (attempt_id, kind)
    WHERE kind = 'checkpoint.create';
