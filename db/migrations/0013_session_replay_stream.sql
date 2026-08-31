CREATE TABLE session_stream_events (
    sequence                bigserial PRIMARY KEY,
    session_id              text NOT NULL REFERENCES agent_sessions(id) ON DELETE CASCADE,
    attempt_id              text REFERENCES execution_attempts(id) ON DELETE SET NULL,
    channel                 text NOT NULL CHECK (channel IN ('harness', 'lifecycle')),
    payload                 json NOT NULL,
    created_at              timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX session_stream_events_session_sequence_idx
    ON session_stream_events (session_id, sequence);

-- Existing installations had two independently sequenced logs. Preserve all
-- records in deterministic timestamp/source order before switching readers.
INSERT INTO session_stream_events(session_id, attempt_id, channel, payload, created_at)
SELECT session_id, attempt_id, channel, payload, created_at
FROM (
    SELECT session_id, attempt_id, channel, payload, created_at, 0 AS source, sequence AS source_sequence
    FROM native_events
    UNION ALL
    SELECT session_id, attempt_id, 'lifecycle' AS channel,
           (payload || jsonb_build_object('event', kind))::json AS payload,
           created_at, 1 AS source, sequence AS source_sequence
    FROM lifecycle_events
) AS historical
ORDER BY created_at, source, source_sequence;

CREATE FUNCTION mirror_native_event_to_session_stream() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO session_stream_events(session_id, attempt_id, channel, payload, created_at)
    VALUES (NEW.session_id, NEW.attempt_id, NEW.channel, NEW.payload, NEW.created_at);
    RETURN NEW;
END;
$$;

CREATE TRIGGER native_event_session_stream
AFTER INSERT ON native_events
FOR EACH ROW EXECUTE FUNCTION mirror_native_event_to_session_stream();

CREATE FUNCTION mirror_lifecycle_event_to_session_stream() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO session_stream_events(session_id, attempt_id, channel, payload, created_at)
    VALUES (
        NEW.session_id, NEW.attempt_id, 'lifecycle',
        (NEW.payload || jsonb_build_object('event', NEW.kind))::json,
        NEW.created_at
    );
    RETURN NEW;
END;
$$;

CREATE TRIGGER lifecycle_event_session_stream
AFTER INSERT ON lifecycle_events
FOR EACH ROW EXECUTE FUNCTION mirror_lifecycle_event_to_session_stream();
