-- A logical node name may be reused across process or EC2 restarts. Every
-- internal mutation is fenced by the current, random process incarnation.
ALTER TABLE execution_nodes
    ADD COLUMN incarnation_id text,
    ADD COLUMN execution_profile jsonb,
    ADD COLUMN drain_requested_at timestamptz,
    ADD COLUMN drained_at timestamptz;

UPDATE execution_nodes
SET incarnation_id = 'legacy-' || id,
    execution_profile = jsonb_build_object(
        'id', 'legacy-unrestorable',
        'revision', 'sha256:' || repeat('0', 64),
        'architecture', architecture,
        'guest_kernel_digest', 'sha256:' || repeat('0', 64),
        'guest_image_version', 'legacy',
        'guest_image_digest', 'sha256:' || repeat('0', 64),
        'supervisor_version', 'legacy',
        'guest_protocol_version', 'legacy',
        'workspace_format', 'ext4-v1',
        'harness_versions', jsonb_build_object('raw-process', 'legacy')
    )
WHERE incarnation_id IS NULL;

-- A legacy profile is a migration marker, not a runtime compatibility
-- promise. Keep old rows unavailable until a current node process registers
-- its measured profile and a fresh incarnation.
UPDATE execution_nodes
SET state = CASE WHEN active_attempt_id IS NULL THEN 'offline' ELSE 'busy' END;

ALTER TABLE execution_nodes
    ALTER COLUMN incarnation_id SET NOT NULL,
    ALTER COLUMN execution_profile SET NOT NULL,
    DROP CONSTRAINT execution_nodes_state_check,
    ADD CONSTRAINT execution_nodes_state_check
        CHECK (state IN ('ready', 'busy', 'draining', 'offline'));

ALTER TABLE agent_sessions
    ADD COLUMN execution_profile jsonb,
    ADD COLUMN execution_pool text NOT NULL DEFAULT 'local';

ALTER TABLE execution_attempts
    ADD COLUMN node_incarnation_id text,
    ADD COLUMN execution_profile jsonb;

UPDATE execution_attempts a
SET node_incarnation_id = n.incarnation_id,
    execution_profile = n.execution_profile
FROM execution_nodes n
WHERE n.id = a.node_id AND a.node_incarnation_id IS NULL;

CREATE INDEX execution_nodes_profile_schedulable_idx
    ON execution_nodes (pool, architecture, state, last_heartbeat_at);
