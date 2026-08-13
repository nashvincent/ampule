ALTER TABLE node_commands ADD COLUMN client_token text;

CREATE UNIQUE INDEX node_commands_attempt_client_token_unique
    ON node_commands (attempt_id, client_token)
    WHERE client_token IS NOT NULL;
