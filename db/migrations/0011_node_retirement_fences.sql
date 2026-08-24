-- A termination lifecycle hook can arrive before an execution node registers.
-- Keep the retirement decision independently of execution_nodes so registration
-- and termination serialize on the stable provider-derived node identity.
CREATE TABLE node_retirement_fences (
    node_id text PRIMARY KEY,
    pool text NOT NULL,
    provider_instance_id text NOT NULL,
    incarnation_id text,
    requested_at timestamptz NOT NULL DEFAULT now(),
    CHECK (length(node_id) BETWEEN 1 AND 128),
    CHECK (length(pool) BETWEEN 1 AND 128),
    CHECK (length(provider_instance_id) BETWEEN 1 AND 128),
    CHECK (incarnation_id IS NULL OR length(incarnation_id) BETWEEN 1 AND 128)
);

CREATE UNIQUE INDEX node_retirement_fences_provider_instance_idx
    ON node_retirement_fences (pool, provider_instance_id);
