CREATE TABLE node_enrollment_challenges (
    id                      text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 255),
    challenge_digest        bytea NOT NULL UNIQUE CHECK (octet_length(challenge_digest) = 32),
    node_id                 text NOT NULL CHECK (length(node_id) BETWEEN 1 AND 255),
    incarnation_id          text NOT NULL CHECK (length(incarnation_id) BETWEEN 1 AND 255),
    pool                    text NOT NULL CHECK (length(pool) BETWEEN 1 AND 255),
    attestation             text NOT NULL CHECK (attestation = 'aws-sts-sigv4'),
    protocol_version        text NOT NULL CHECK (length(protocol_version) BETWEEN 1 AND 32),
    policy_revision         text NOT NULL CHECK (length(policy_revision) BETWEEN 1 AND 128),
    created_at              timestamptz NOT NULL DEFAULT now(),
    expires_at              timestamptz NOT NULL,
    consumed_at             timestamptz,
    CHECK (expires_at > created_at),
    CHECK (consumed_at IS NULL OR consumed_at >= created_at)
);

CREATE INDEX node_enrollment_challenges_unconsumed_expiry_idx
    ON node_enrollment_challenges (expires_at)
    WHERE consumed_at IS NULL;

CREATE INDEX node_enrollment_challenges_cleanup_idx
    ON node_enrollment_challenges (COALESCE(consumed_at, expires_at));
