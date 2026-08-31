package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func enrollmentChallengeRequest() nodev1.ChallengeRequest {
	return nodev1.ChallengeRequest{
		NodeID: "i-0123456789abcdef0", IncarnationID: "ninc_aws", Pool: "aws-agents",
		Attestation: nodev1.AttestationAWSSigV4,
	}
}

func TestEnrollmentChallengePostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request := enrollmentChallengeRequest()

	created, err := store.CreateEnrollmentChallenge(ctx, request, "r1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := created.Validate(); err != nil {
		t.Fatalf("created challenge response: %v", err)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(created.Challenge)
	if err != nil || len(decoded) != 32 {
		t.Fatalf("challenge is not 32 random bytes: decoded=%d err=%v", len(decoded), err)
	}
	wantDigest := sha256.Sum256(decoded)
	var storedDigest []byte
	if err := store.db.QueryRowContext(ctx, `
		SELECT challenge_digest FROM node_enrollment_challenges WHERE id = $1`, created.ChallengeID).Scan(&storedDigest); err != nil {
		t.Fatal(err)
	}
	if string(storedDigest) != string(wantDigest[:]) {
		t.Fatal("stored challenge digest does not match the plaintext challenge")
	}
	if string(storedDigest) == created.Challenge || string(storedDigest) == string(decoded) {
		t.Fatal("plaintext challenge was stored instead of its digest")
	}

	mismatch := request
	mismatch.Pool = "other-pool"
	if _, err := store.ConsumeEnrollmentChallenge(ctx, mismatch, "r1", created.ChallengeID, created.Challenge); !errors.Is(err, ErrEnrollmentChallengeRejected) {
		t.Fatalf("metadata mismatch error = %v", err)
	}
	record, err := store.ConsumeEnrollmentChallenge(ctx, request, "r1", created.ChallengeID, created.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	if record.ID != created.ChallengeID || record.NodeID != request.NodeID ||
		record.IncarnationID != request.IncarnationID || record.Pool != request.Pool ||
		record.Attestation != request.Attestation || record.ProtocolVersion != nodev1.Version ||
		record.CreatedAt.IsZero() || record.ExpiresAt.IsZero() || record.ConsumedAt.IsZero() {
		t.Fatalf("consumed challenge metadata = %+v", record)
	}
	if _, err := store.ConsumeEnrollmentChallenge(ctx, request, "r1", created.ChallengeID, created.Challenge); !errors.Is(err, ErrEnrollmentChallengeRejected) {
		t.Fatalf("replay error = %v", err)
	}
	if _, err := store.ConsumeEnrollmentChallenge(ctx, request, "r1", "ench_missing", created.Challenge); !errors.Is(err, ErrEnrollmentChallengeRejected) {
		t.Fatalf("missing challenge error = %v", err)
	}
}

func TestEnrollmentChallengeExpiresPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request := enrollmentChallengeRequest()
	created, err := store.CreateEnrollmentChallenge(ctx, request, "r1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
		UPDATE node_enrollment_challenges
		SET created_at = now() - interval '2 hours',
		    expires_at = now() - interval '1 hour'
		WHERE id = $1`, created.ChallengeID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConsumeEnrollmentChallenge(ctx, request, "r1", created.ChallengeID, created.Challenge); !errors.Is(err, ErrEnrollmentChallengeRejected) {
		t.Fatalf("expired challenge error = %v", err)
	}
}

func TestEnrollmentChallengeReplacementBoundsOneClaimedIdentityPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request := enrollmentChallengeRequest()
	first, err := store.CreateEnrollmentChallenge(ctx, request, "r1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.CreateEnrollmentChallenge(ctx, request, "r1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if first.ChallengeID == second.ChallengeID {
		t.Fatal("replacement reused challenge identity")
	}
	if _, err := store.ConsumeEnrollmentChallenge(ctx, request, "r1", first.ChallengeID, first.Challenge); !errors.Is(err, ErrEnrollmentChallengeRejected) {
		t.Fatalf("replaced challenge remained usable: %v", err)
	}
	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM node_enrollment_challenges`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("outstanding rows = %d, want 1", rows)
	}
}

func TestEnrollmentChallengeConcurrentConsumePostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request := enrollmentChallengeRequest()
	created, err := store.CreateEnrollmentChallenge(ctx, request, "r1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	const consumers = 16
	start := make(chan struct{})
	results := make(chan error, consumers)
	var workers sync.WaitGroup
	workers.Add(consumers)
	for range consumers {
		go func() {
			defer workers.Done()
			<-start
			_, consumeErr := store.ConsumeEnrollmentChallenge(ctx, request, "r1", created.ChallengeID, created.Challenge)
			results <- consumeErr
		}()
	}
	close(start)
	workers.Wait()
	close(results)

	succeeded := 0
	rejected := 0
	for consumeErr := range results {
		switch {
		case consumeErr == nil:
			succeeded++
		case errors.Is(consumeErr, ErrEnrollmentChallengeRejected):
			rejected++
		default:
			t.Fatalf("unexpected concurrent consume error: %v", consumeErr)
		}
	}
	if succeeded != 1 || rejected != consumers-1 {
		t.Fatalf("concurrent consumption succeeded=%d rejected=%d", succeeded, rejected)
	}
}

func TestEnrollmentChallengeCleanupIsBoundedPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request := enrollmentChallengeRequest()
	for index := range 3 {
		request.IncarnationID = fmt.Sprintf("ninc_cleanup_%d", index)
		created, err := store.CreateEnrollmentChallenge(ctx, request, "r1", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, `
			UPDATE node_enrollment_challenges
			SET created_at = now() - interval '2 hours',
			    expires_at = now() - interval '1 hour'
			WHERE id = $1`, created.ChallengeID); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := store.CleanupEnrollmentChallenges(ctx, time.Now().UTC(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("deleted = %d, want 2", deleted)
	}
	var remaining int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM node_enrollment_challenges`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining = %d, want 1", remaining)
	}
}
