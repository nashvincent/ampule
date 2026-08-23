-- Operator-requested retirement is a durable node-ID tombstone. Unlike a
-- graceful agent drain, it survives process restarts and prevents a new
-- incarnation from silently rejoining the fleet under the same identity.
ALTER TABLE execution_nodes
    ADD COLUMN termination_requested_at timestamptz,
    ADD COLUMN registered_at timestamptz;

UPDATE execution_nodes SET registered_at = created_at;

ALTER TABLE execution_nodes
    ALTER COLUMN registered_at SET DEFAULT now(),
    ALTER COLUMN registered_at SET NOT NULL;

CREATE INDEX execution_nodes_pool_inventory_idx
    ON execution_nodes (pool, id, incarnation_id);
