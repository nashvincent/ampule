-- The binding is a safe, immutable snapshot of route identity and model policy.
-- Upstream URLs and credential material remain in administrator/node config.
ALTER TABLE agent_sessions
    ADD COLUMN model_binding jsonb;
