ALTER TABLE native_events
    ADD COLUMN IF NOT EXISTS channel text NOT NULL DEFAULT 'lifecycle';

ALTER TABLE native_events
    DROP CONSTRAINT IF EXISTS native_events_channel_check;

ALTER TABLE native_events
    ADD CONSTRAINT native_events_channel_check
    CHECK (channel IN ('harness', 'lifecycle'));
