-- PostgreSQL jsonb normalizes object key order and whitespace. Native harness
-- records are an opaque product payload, so retain their received JSON text.
ALTER TABLE native_events
    ALTER COLUMN payload TYPE json USING payload::json;
