package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/ampule-project/ampule/internal/identity"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

const maxEnrollmentChallengeTTL = 10 * time.Minute
const minEnrollmentChallengeTTL = time.Second
const maxOutstandingEnrollmentChallenges = 1024

var ErrEnrollmentChallengeRejected = errors.New("node enrollment challenge rejected")

// EnrollmentChallenge is the durable identity and lifecycle metadata for an
// enrollment challenge. It intentionally never contains the plaintext
// challenge returned to the node once at creation time.
type EnrollmentChallenge struct {
	ID              string
	NodeID          string
	IncarnationID   string
	Pool            string
	Attestation     string
	ProtocolVersion string
	PolicyRevision  string
	CreatedAt       time.Time
	ExpiresAt       time.Time
	ConsumedAt      time.Time
}

// CreateEnrollmentChallenge persists only a digest of a freshly generated
// 32-byte challenge. The plaintext challenge exists only in the response.
func (s *Store) CreateEnrollmentChallenge(ctx context.Context, request nodev1.ChallengeRequest, policyRevision string, ttl time.Duration) (nodev1.ChallengeResponse, error) {
	if err := request.Validate(); err != nil {
		return nodev1.ChallengeResponse{}, fmt.Errorf("validate enrollment challenge request: %w", err)
	}
	if ttl < minEnrollmentChallengeTTL || ttl > maxEnrollmentChallengeTTL {
		return nodev1.ChallengeResponse{}, fmt.Errorf("enrollment challenge TTL must be between %s and %s", minEnrollmentChallengeTTL, maxEnrollmentChallengeTTL)
	}
	if policyRevision == "" || len(policyRevision) > 128 {
		return nodev1.ChallengeResponse{}, errors.New("enrollment challenge policy revision is required")
	}

	challengeID, err := identity.New("ench")
	if err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	var challengeBytes [32]byte
	if _, err := rand.Read(challengeBytes[:]); err != nil {
		return nodev1.ChallengeResponse{}, fmt.Errorf("generate enrollment challenge: %w", err)
	}
	digest := sha256.Sum256(challengeBytes[:])
	challenge := base64.RawURLEncoding.EncodeToString(challengeBytes[:])

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	defer tx.Rollback()
	// Challenge issuance is unauthenticated by necessity. Serialize the small
	// active set so arbitrary claimed identities cannot race past its cap.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(788341625998542)`); err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM node_enrollment_challenges
		WHERE node_id = $1 AND incarnation_id = $2 AND pool = $3
		  AND attestation = $4 AND consumed_at IS NULL`,
		request.NodeID, request.IncarnationID, request.Pool, request.Attestation); err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	var outstanding int
	if err := tx.QueryRowContext(ctx, `
		SELECT count(*) FROM node_enrollment_challenges
		WHERE consumed_at IS NULL AND expires_at > now()`).Scan(&outstanding); err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	if outstanding >= maxOutstandingEnrollmentChallenges {
		return nodev1.ChallengeResponse{}, errors.New("enrollment challenge capacity is exhausted")
	}
	var expiresAt time.Time
	err = tx.QueryRowContext(ctx, `
		INSERT INTO node_enrollment_challenges(
			id, challenge_digest, node_id, incarnation_id, pool, attestation,
			protocol_version, policy_revision, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now() + ($9 * interval '1 millisecond'))
		RETURNING expires_at`,
		challengeID, digest[:], request.NodeID, request.IncarnationID, request.Pool,
		request.Attestation, nodev1.Version, policyRevision, ttl.Milliseconds(),
	).Scan(&expiresAt)
	if err != nil {
		return nodev1.ChallengeResponse{}, fmt.Errorf("persist enrollment challenge: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nodev1.ChallengeResponse{}, err
	}
	return nodev1.ChallengeResponse{
		ChallengeID: challengeID, Challenge: challenge, ExpiresAt: expiresAt, ProtocolVersion: nodev1.Version,
	}, nil
}

// ConsumeEnrollmentChallenge atomically marks a matching, live challenge as
// used. All missing, expired, replayed, and metadata-mismatched challenges
// return the same error. Callers must consume before making verifier network
// requests so a proof cannot be replayed concurrently.
func (s *Store) ConsumeEnrollmentChallenge(ctx context.Context, request nodev1.ChallengeRequest, policyRevision, challengeID, challenge string) (EnrollmentChallenge, error) {
	if err := request.Validate(); err != nil {
		return EnrollmentChallenge{}, ErrEnrollmentChallengeRejected
	}
	challengeBytes, err := base64.RawURLEncoding.DecodeString(challenge)
	if err != nil || len(challengeBytes) != 32 {
		return EnrollmentChallenge{}, ErrEnrollmentChallengeRejected
	}
	digest := sha256.Sum256(challengeBytes)
	if policyRevision == "" || len(policyRevision) > 128 {
		return EnrollmentChallenge{}, ErrEnrollmentChallengeRejected
	}

	var record EnrollmentChallenge
	err = s.db.QueryRowContext(ctx, `
		UPDATE node_enrollment_challenges
		SET consumed_at = now()
		WHERE id = $1
		  AND challenge_digest = $2
		  AND node_id = $3
		  AND incarnation_id = $4
		  AND pool = $5
		  AND attestation = $6
		  AND protocol_version = $7
		  AND policy_revision = $8
		  AND consumed_at IS NULL
		  AND expires_at > now()
		RETURNING id, node_id, incarnation_id, pool, attestation, protocol_version, policy_revision,
		          created_at, expires_at, consumed_at`,
		challengeID, digest[:], request.NodeID, request.IncarnationID, request.Pool,
		request.Attestation, nodev1.Version, policyRevision,
	).Scan(
		&record.ID, &record.NodeID, &record.IncarnationID, &record.Pool,
		&record.Attestation, &record.ProtocolVersion, &record.PolicyRevision, &record.CreatedAt,
		&record.ExpiresAt, &record.ConsumedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return EnrollmentChallenge{}, ErrEnrollmentChallengeRejected
	}
	if err != nil {
		return EnrollmentChallenge{}, fmt.Errorf("consume enrollment challenge: %w", err)
	}
	return record, nil
}

// CleanupEnrollmentChallenges removes at most limit challenges whose terminal
// timestamp is older than before. A bounded delete keeps periodic cleanup from
// monopolizing the table.
func (s *Store) CleanupEnrollmentChallenges(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit <= 0 || limit > 10_000 {
		return 0, errors.New("cleanup requires a cutoff and a limit between 1 and 10000")
	}
	result, err := s.db.ExecContext(ctx, `
		WITH candidates AS (
			SELECT id
			FROM node_enrollment_challenges
			WHERE COALESCE(consumed_at, expires_at) < $1
			ORDER BY COALESCE(consumed_at, expires_at), id
			LIMIT $2
		)
		DELETE FROM node_enrollment_challenges AS challenges
		USING candidates
		WHERE challenges.id = candidates.id`, before, limit)
	if err != nil {
		return 0, fmt.Errorf("clean enrollment challenges: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("inspect enrollment challenge cleanup: %w", err)
	}
	return deleted, nil
}
