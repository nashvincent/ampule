package nodeauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"
	"time"

	"github.com/ampule-project/ampule/internal/capacity"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

var ErrEnrollmentRejected = errors.New("node enrollment rejected")

type Service struct {
	tokens      *Tokens
	localSecret []byte
	aws         *AWSEnrollment
}

func (s *Service) Enroll(ctx context.Context, request nodev1.EnrollRequest, bootstrapCredential string) (nodev1.EnrollResponse, error) {
	return s.EnrollAuthorized(ctx, request, bootstrapCredential, nil)
}

// EnrollAuthorized verifies provider evidence, invokes the control plane's
// durable lifecycle authorizer, and only then issues a bearer credential.
// This ordering prevents a terminating, not-yet-registered instance from
// obtaining a credential in the fence-before-registration race.
func (s *Service) EnrollAuthorized(ctx context.Context, request nodev1.EnrollRequest, bootstrapCredential string, authorize func(context.Context, string, string, string, string) error) (nodev1.EnrollResponse, error) {
	if s == nil || s.tokens == nil || request.Validate() != nil {
		return nodev1.EnrollResponse{}, ErrEnrollmentRejected
	}
	identity := Identity{NodeID: request.NodeID, Pool: request.Pool, IncarnationID: request.IncarnationID}
	providerLifecycle := "InService"
	switch request.Attestation.Type {
	case nodev1.AttestationLocalPSK:
		if len(s.localSecret) == 0 || !sameSecret([]byte(bootstrapCredential), s.localSecret) {
			return nodev1.EnrollResponse{}, ErrEnrollmentRejected
		}
	case nodev1.AttestationAWSSigV4:
		var err error
		identity, providerLifecycle, err = s.aws.Verify(ctx, request)
		if err != nil {
			return nodev1.EnrollResponse{}, err
		}
	default:
		return nodev1.EnrollResponse{}, ErrEnrollmentRejected
	}
	if providerLifecycle != "InService" && authorize == nil {
		return nodev1.EnrollResponse{}, ErrEnrollmentRejected
	}
	if authorize != nil {
		if err := authorize(ctx, identity.NodeID, identity.IncarnationID, identity.Pool, providerLifecycle); err != nil {
			return nodev1.EnrollResponse{}, ErrEnrollmentRejected
		}
	}
	token, expires, err := s.tokens.Issue(identity)
	if err != nil {
		return nodev1.EnrollResponse{}, err
	}
	return nodev1.EnrollResponse{
		AccessToken: token, TokenType: "Bearer", ExpiresAt: expires,
		ExpiresInSeconds: int64(s.tokens.ttl / time.Second), ProtocolVersion: nodev1.Version,
	}, nil
}

func (s *Service) IssueChallenge(ctx context.Context, request nodev1.ChallengeRequest) (nodev1.ChallengeResponse, error) {
	if s == nil || s.aws == nil {
		return nodev1.ChallengeResponse{}, ErrEnrollmentRejected
	}
	return s.aws.IssueChallenge(ctx, request)
}

func (s *Service) Authenticate(authorization string) (Identity, error) {
	if s == nil || s.tokens == nil {
		return Identity{}, ErrInvalidCredential
	}
	parts := strings.Split(authorization, " ")
	if len(parts) != 2 || parts[0] != "Bearer" || parts[1] == "" {
		return Identity{}, ErrInvalidCredential
	}
	return s.tokens.Verify(parts[1])
}

func ParseBootstrapAuthorization(value string) (string, error) {
	parts := strings.Split(value, " ")
	if len(parts) != 2 || parts[0] != "Ampule-Bootstrap" || parts[1] == "" {
		return "", ErrEnrollmentRejected
	}
	return parts[1], nil
}

func sameSecret(provided, expected []byte) bool {
	providedHash := sha256.Sum256(provided)
	expectedHash := sha256.Sum256(expected)
	return subtle.ConstantTimeCompare(providedHash[:], expectedHash[:]) == 1
}

func (s *Service) CredentialTTL() time.Duration {
	if s == nil || s.tokens == nil {
		return 0
	}
	return s.tokens.ttl
}

// AWSFleetPolicyIdentity returns only the immutable, non-secret AWS identity
// owned by the server's admission catalog. Policies without a pinned launch
// template are not safe operator targets and are treated as unconfigured.
func (s *Service) AWSFleetPolicyIdentity(pool string) (capacity.AWSFleetPolicyIdentity, bool) {
	if s == nil || s.aws == nil || s.aws.catalog == nil {
		return capacity.AWSFleetPolicyIdentity{}, false
	}
	policy, ok := s.aws.catalog.Policy(pool)
	if !ok || policy.LaunchTemplateID == "" || policy.LaunchTemplateVersion == "" || policy.TerminationHookName == "" {
		return capacity.AWSFleetPolicyIdentity{}, false
	}
	return capacity.AWSFleetPolicyIdentity{
		CatalogRevision:       s.aws.catalog.Revision(),
		Pool:                  policy.Pool,
		Partition:             policy.Partition,
		AccountID:             policy.AccountID,
		Region:                policy.Region,
		AutoScalingGroup:      policy.AutoScalingGroup,
		LaunchTemplateID:      policy.LaunchTemplateID,
		LaunchTemplateVersion: policy.LaunchTemplateVersion,
		TerminationHookName:   policy.TerminationHookName,
	}, true
}
