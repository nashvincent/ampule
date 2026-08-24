package nodeauth

import (
	"context"
	"errors"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

const awsEnrollmentChallengeTTL = 60 * time.Second

type EnrollmentChallengeStore interface {
	CreateEnrollmentChallenge(context.Context, nodev1.ChallengeRequest, string, time.Duration) (nodev1.ChallengeResponse, error)
	ConsumeEnrollmentChallenge(context.Context, nodev1.ChallengeRequest, string, string, string) (postgres.EnrollmentChallenge, error)
}

type AWSProofVerifier interface {
	Verify(context.Context, AWSFleetPolicy, nodev1.AWSSigV4Proof, string, time.Time, time.Time) (AWSCallerIdentity, error)
}

type AWSEnrollment struct {
	challenges EnrollmentChallengeStore
	catalog    *AWSFleetCatalog
	proofs     AWSProofVerifier
	inspector  AWSFleetInspector
	ttl        time.Duration
}

func NewAWSEnrollment(challenges EnrollmentChallengeStore, catalog *AWSFleetCatalog, proofs AWSProofVerifier, inspector AWSFleetInspector) (*AWSEnrollment, error) {
	if challenges == nil || catalog == nil || proofs == nil || inspector == nil {
		return nil, errors.New("AWS node enrollment requires challenge storage, fleet policy, proof verification, and fleet inspection")
	}
	return &AWSEnrollment{challenges: challenges, catalog: catalog, proofs: proofs, inspector: inspector, ttl: awsEnrollmentChallengeTTL}, nil
}

func (e *AWSEnrollment) IssueChallenge(ctx context.Context, request nodev1.ChallengeRequest) (nodev1.ChallengeResponse, error) {
	if e == nil || request.Validate() != nil {
		return nodev1.ChallengeResponse{}, ErrEnrollmentRejected
	}
	if _, ok := e.catalog.Policy(request.Pool); !ok {
		return nodev1.ChallengeResponse{}, ErrEnrollmentRejected
	}
	response, err := e.challenges.CreateEnrollmentChallenge(ctx, request, e.catalog.Revision(), e.ttl)
	if err != nil {
		return nodev1.ChallengeResponse{}, ErrEnrollmentUnavailable
	}
	return response, nil
}

func (e *AWSEnrollment) Verify(ctx context.Context, request nodev1.EnrollRequest) (Identity, string, error) {
	if e == nil || request.Validate() != nil || request.Attestation.Type != nodev1.AttestationAWSSigV4 || request.Attestation.AWSSigV4 == nil {
		return Identity{}, "", ErrEnrollmentRejected
	}
	policy, ok := e.catalog.Policy(request.Pool)
	if !ok {
		return Identity{}, "", ErrEnrollmentRejected
	}
	proof := *request.Attestation.AWSSigV4
	challenge, err := challengeFromSignedHeaders(proof.SignedHeaders)
	if err != nil {
		return Identity{}, "", ErrEnrollmentRejected
	}
	challengeRequest := nodev1.ChallengeRequest{
		NodeID: request.NodeID, IncarnationID: request.IncarnationID, Pool: request.Pool,
		Attestation: nodev1.AttestationAWSSigV4,
	}
	record, err := e.challenges.ConsumeEnrollmentChallenge(ctx, challengeRequest, e.catalog.Revision(), proof.ChallengeID, challenge)
	if err != nil {
		if errors.Is(err, postgres.ErrEnrollmentChallengeRejected) {
			return Identity{}, "", ErrEnrollmentRejected
		}
		return Identity{}, "", ErrEnrollmentUnavailable
	}
	caller, err := e.proofs.Verify(ctx, policy, proof, challenge, record.CreatedAt, record.ExpiresAt)
	if err != nil {
		return Identity{}, "", err
	}
	evidence, err := e.inspector.Inspect(ctx, policy, caller.InstanceID)
	if err != nil {
		if errors.Is(err, ErrEnrollmentRejected) {
			return Identity{}, "", ErrEnrollmentRejected
		}
		return Identity{}, "", ErrEnrollmentUnavailable
	}
	identity, lifecycle, err := authorizeAWSInstance(policy, caller, evidence)
	if err != nil {
		return Identity{}, "", ErrEnrollmentRejected
	}
	identity.IncarnationID = request.IncarnationID
	if identity.NodeID != request.NodeID || identity.Pool != request.Pool {
		return Identity{}, "", ErrEnrollmentRejected
	}
	return identity, lifecycle, nil
}
