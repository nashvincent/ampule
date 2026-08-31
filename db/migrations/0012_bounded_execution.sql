ALTER TABLE requests
    ADD COLUMN native_output_bytes bigint NOT NULL DEFAULT 0 CHECK (native_output_bytes >= 0),
    ADD COLUMN native_output_events bigint NOT NULL DEFAULT 0 CHECK (native_output_events >= 0),
    ADD COLUMN output_limit_reached boolean NOT NULL DEFAULT false;

ALTER TABLE node_commands DROP CONSTRAINT node_commands_kind_check;
ALTER TABLE node_commands
    ADD CONSTRAINT node_commands_kind_check
    CHECK (kind IN ('attempt.start', 'request.input', 'request.input_eof', 'attempt.stop', 'attempt.fail', 'checkpoint.create'));

CREATE INDEX execution_attempts_running_started_idx
    ON execution_attempts (started_at, id)
    WHERE state = 'running';
