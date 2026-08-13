BEGIN;

CREATE TABLE agent_sessions (
    id                      text PRIMARY KEY,
    harness                 text NOT NULL,
    state                   text NOT NULL CHECK (state IN ('creating', 'active', 'paused', 'closing', 'closed', 'failed')),
    active_attempt_id       text,
    latest_checkpoint_id    text,
    labels                  jsonb NOT NULL DEFAULT '{}'::jsonb,
    version                 bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now(),
    closed_at               timestamptz
);

CREATE TABLE requests (
    id                      text PRIMARY KEY,
    session_id              text NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    client_token            text NOT NULL,
    state                   text NOT NULL CHECK (state IN ('accepted', 'running', 'waiting_input', 'completed', 'cancelled', 'failed')),
    native_input            jsonb NOT NULL,
    attempt_id              text,
    native_stream_key       text,
    version                 bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now(),
    completed_at            timestamptz,
    UNIQUE (session_id, client_token)
);

CREATE TABLE execution_attempts (
    id                      text PRIMARY KEY,
    session_id              text NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    generation              bigint NOT NULL CHECK (generation > 0),
    state                   text NOT NULL CHECK (state IN ('provisioning', 'booting', 'running', 'checkpointing', 'stopped', 'lost')),
    node_id                 text,
    restored_checkpoint_id  text,
    supervisor_version      text NOT NULL,
    guest_protocol_version  text NOT NULL,
    lease_expires_at        timestamptz,
    started_at              timestamptz,
    stopped_at              timestamptz,
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now(),
    UNIQUE (session_id, generation)
);

ALTER TABLE requests
    ADD CONSTRAINT requests_attempt_fk
    FOREIGN KEY (attempt_id) REFERENCES execution_attempts(id) ON DELETE SET NULL;

CREATE TABLE checkpoints (
    id                      text PRIMARY KEY,
    session_id              text NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    attempt_id              text NOT NULL REFERENCES execution_attempts(id) ON DELETE RESTRICT,
    generation              bigint NOT NULL CHECK (generation > 0),
    state                   text NOT NULL CHECK (state IN ('uploading', 'committed', 'failed')),
    workspace_manifest_key  text NOT NULL,
    session_manifest_key    text NOT NULL,
    native_stream_cursor    text,
    created_at              timestamptz NOT NULL DEFAULT now(),
    committed_at            timestamptz,
    UNIQUE (session_id, generation)
);

CREATE TABLE operations (
    id                      text PRIMARY KEY,
    session_id              text REFERENCES agent_sessions(id) ON DELETE CASCADE,
    idempotency_key         text NOT NULL,
    kind                    text NOT NULL,
    state                   text NOT NULL CHECK (state IN ('pending', 'running', 'succeeded', 'failed')),
    result                  jsonb,
    problem                 jsonb,
    created_at              timestamptz NOT NULL DEFAULT now(),
    updated_at              timestamptz NOT NULL DEFAULT now(),
    UNIQUE (session_id, kind, idempotency_key)
);

CREATE TABLE lifecycle_events (
    sequence                bigserial PRIMARY KEY,
    session_id              text NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    attempt_id              text REFERENCES execution_attempts(id) ON DELETE SET NULL,
    kind                    text NOT NULL,
    payload                 jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at              timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX requests_session_created_idx ON requests (session_id, created_at, id);
CREATE INDEX attempts_session_generation_idx ON execution_attempts (session_id, generation DESC);
CREATE INDEX checkpoints_session_generation_idx ON checkpoints (session_id, generation DESC);
CREATE INDEX lifecycle_events_session_sequence_idx ON lifecycle_events (session_id, sequence);

COMMIT;
