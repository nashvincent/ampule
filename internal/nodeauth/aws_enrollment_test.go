package nodeauth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestAWSEnrollmentChallengeAndOneUseVerification(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	store := &fakeEnrollmentChallengeStore{record: postgres.EnrollmentChallenge{CreatedAt: now, ExpiresAt: now.Add(time.Minute)}}
	proofs := &fakeAWSProofVerifier{caller: AWSCallerIdentity{Partition: "aws", AccountID: "123456789012", InstanceID: "i-0123456789abcdef0"}}
	inspector := &fakeAWSFleetInspector{evidence: validAWSInstanceEvidence()}
	enrollment := mustAWSEnrollment(t, store, proofs, inspector)
	challengeRequest := validChallengeRequest()

	challenge, err := enrollment.IssueChallenge(context.Background(), challengeRequest)
	if err != nil {
		t.Fatal(err)
	}
	if store.createTTL != awsEnrollmentChallengeTTL || store.created != challengeRequest || store.createRevision != "r1" {
		t.Fatalf("created = %#v revision=%q ttl=%s", store.created, store.createRevision, store.createTTL)
	}
	if err := challenge.Validate(); err != nil {
		t.Fatalf("challenge response: %v", err)
	}

	request := validAWSEnrollRequest(challenge.ChallengeID, challenge.Challenge, now)
	identity, lifecycle, err := enrollment.Verify(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	want := Identity{NodeID: request.NodeID, Pool: request.Pool, IncarnationID: request.IncarnationID}
	if identity != want {
		t.Fatalf("identity = %#v, want %#v", identity, want)
	}
	if lifecycle != "InService" {
		t.Fatalf("lifecycle = %q", lifecycle)
	}
	if store.consumes != 1 || proofs.calls != 1 || inspector.calls != 1 {
		t.Fatalf("calls: consume=%d proof=%d inspect=%d", store.consumes, proofs.calls, inspector.calls)
	}
	if proofs.challenge != challenge.Challenge || inspector.instanceID != proofs.caller.InstanceID {
		t.Fatal("challenge or derived instance was not passed through verification")
	}

	if _, _, err := enrollment.Verify(context.Background(), request); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("replay error = %v, want ErrEnrollmentRejected", err)
	}
	if proofs.calls != 1 || inspector.calls != 1 {
		t.Fatal("replayed challenge reached external verifiers")
	}
}

func TestAWSEnrollmentRejectsDerivedVersusClaimedIdentity(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	store := &fakeEnrollmentChallengeStore{record: postgres.EnrollmentChallenge{CreatedAt: now, ExpiresAt: now.Add(time.Minute)}}
	proofs := &fakeAWSProofVerifier{caller: AWSCallerIdentity{Partition: "aws", AccountID: "123456789012", InstanceID: "i-0123456789abcdef0"}}
	inspector := &fakeAWSFleetInspector{evidence: validAWSInstanceEvidence()}
	enrollment := mustAWSEnrollment(t, store, proofs, inspector)
	request := validAWSEnrollRequest("ench_test", "challenge-value", now)
	request.NodeID = "claimed-node"
	if _, _, err := enrollment.Verify(context.Background(), request); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("error = %v, want ErrEnrollmentRejected", err)
	}
}

func TestAWSEnrollmentUnavailableVersusRejectedClassification(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	baseStore := func() *fakeEnrollmentChallengeStore {
		return &fakeEnrollmentChallengeStore{record: postgres.EnrollmentChallenge{CreatedAt: now, ExpiresAt: now.Add(time.Minute)}}
	}
	baseProof := func() *fakeAWSProofVerifier {
		return &fakeAWSProofVerifier{caller: AWSCallerIdentity{Partition: "aws", AccountID: "123456789012", InstanceID: "i-0123456789abcdef0"}}
	}
	baseInspector := func() *fakeAWSFleetInspector { return &fakeAWSFleetInspector{evidence: validAWSInstanceEvidence()} }

	tests := []struct {
		name  string
		setup func(*fakeEnrollmentChallengeStore, *fakeAWSProofVerifier, *fakeAWSFleetInspector)
		want  error
	}{
		{"challenge rejected", func(s *fakeEnrollmentChallengeStore, _ *fakeAWSProofVerifier, _ *fakeAWSFleetInspector) {
			s.consumeErr = postgres.ErrEnrollmentChallengeRejected
		}, ErrEnrollmentRejected},
		{"challenge store unavailable", func(s *fakeEnrollmentChallengeStore, _ *fakeAWSProofVerifier, _ *fakeAWSFleetInspector) {
			s.consumeErr = errors.New("database down")
		}, ErrEnrollmentUnavailable},
		{"proof rejected", func(_ *fakeEnrollmentChallengeStore, p *fakeAWSProofVerifier, _ *fakeAWSFleetInspector) {
			p.err = ErrEnrollmentRejected
		}, ErrEnrollmentRejected},
		{"proof unavailable", func(_ *fakeEnrollmentChallengeStore, p *fakeAWSProofVerifier, _ *fakeAWSFleetInspector) {
			p.err = ErrEnrollmentUnavailable
		}, ErrEnrollmentUnavailable},
		{"fleet rejected", func(_ *fakeEnrollmentChallengeStore, _ *fakeAWSProofVerifier, i *fakeAWSFleetInspector) {
			i.err = ErrEnrollmentRejected
		}, ErrEnrollmentRejected},
		{"fleet unavailable", func(_ *fakeEnrollmentChallengeStore, _ *fakeAWSProofVerifier, i *fakeAWSFleetInspector) {
			i.err = errors.New("AWS down")
		}, ErrEnrollmentUnavailable},
		{"evidence mismatch", func(_ *fakeEnrollmentChallengeStore, _ *fakeAWSProofVerifier, i *fakeAWSFleetInspector) {
			i.evidence.State = "stopped"
		}, ErrEnrollmentRejected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, proof, inspector := baseStore(), baseProof(), baseInspector()
			tt.setup(store, proof, inspector)
			enrollment := mustAWSEnrollment(t, store, proof, inspector)
			request := validAWSEnrollRequest("ench_test", "challenge-value", now)
			if _, _, err := enrollment.Verify(context.Background(), request); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestAWSEnrollmentChallengeClassificationAndConfiguration(t *testing.T) {
	proof := &fakeAWSProofVerifier{}
	inspector := &fakeAWSFleetInspector{}
	store := &fakeEnrollmentChallengeStore{}
	catalog := testAWSFleetCatalog()
	for name, args := range map[string][]any{
		"store":     {nil, catalog, proof, inspector},
		"catalog":   {store, nil, proof, inspector},
		"proof":     {store, catalog, nil, inspector},
		"inspector": {store, catalog, proof, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewAWSEnrollment(asChallengeStore(args[0]), asCatalog(args[1]), asProofVerifier(args[2]), asFleetInspector(args[3])); err == nil {
				t.Fatal("incomplete configuration accepted")
			}
		})
	}

	enrollment := mustAWSEnrollment(t, store, proof, inspector)
	if _, err := enrollment.IssueChallenge(context.Background(), nodev1.ChallengeRequest{}); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("invalid request error = %v", err)
	}
	unknown := validChallengeRequest()
	unknown.Pool = "unknown"
	if _, err := enrollment.IssueChallenge(context.Background(), unknown); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("unknown pool error = %v", err)
	}
	store.createErr = errors.New("database down")
	if _, err := enrollment.IssueChallenge(context.Background(), validChallengeRequest()); !errors.Is(err, ErrEnrollmentUnavailable) {
		t.Fatalf("create error = %v", err)
	}
}

type fakeEnrollmentChallengeStore struct {
	created        nodev1.ChallengeRequest
	createRevision string
	createTTL      time.Duration
	createErr      error
	consumeErr     error
	record         postgres.EnrollmentChallenge
	consumes       int
	challenge      nodev1.ChallengeResponse
}

func (f *fakeEnrollmentChallengeStore) CreateEnrollmentChallenge(_ context.Context, request nodev1.ChallengeRequest, revision string, ttl time.Duration) (nodev1.ChallengeResponse, error) {
	f.created, f.createRevision, f.createTTL = request, revision, ttl
	if f.createErr != nil {
		return nodev1.ChallengeResponse{}, f.createErr
	}
	if f.challenge.ChallengeID == "" {
		f.challenge = nodev1.ChallengeResponse{ChallengeID: "ench_test", Challenge: "challenge-value", ExpiresAt: time.Now().Add(time.Minute), ProtocolVersion: nodev1.Version}
	}
	return f.challenge, nil
}

func (f *fakeEnrollmentChallengeStore) ConsumeEnrollmentChallenge(_ context.Context, _ nodev1.ChallengeRequest, revision, challengeID, challenge string) (postgres.EnrollmentChallenge, error) {
	f.consumes++
	if f.consumeErr != nil {
		return postgres.EnrollmentChallenge{}, f.consumeErr
	}
	if f.consumes > 1 || revision != "r1" || challengeID != "ench_test" || challenge != "challenge-value" {
		return postgres.EnrollmentChallenge{}, postgres.ErrEnrollmentChallengeRejected
	}
	return f.record, nil
}

type fakeAWSProofVerifier struct {
	caller    AWSCallerIdentity
	err       error
	calls     int
	challenge string
}

func (f *fakeAWSProofVerifier) Verify(_ context.Context, _ AWSFleetPolicy, _ nodev1.AWSSigV4Proof, challenge string, _, _ time.Time) (AWSCallerIdentity, error) {
	f.calls++
	f.challenge = challenge
	return f.caller, f.err
}

type fakeAWSFleetInspector struct {
	evidence   AWSInstanceEvidence
	err        error
	calls      int
	instanceID string
}

func (f *fakeAWSFleetInspector) Inspect(_ context.Context, _ AWSFleetPolicy, instanceID string) (AWSInstanceEvidence, error) {
	f.calls++
	f.instanceID = instanceID
	return f.evidence, f.err
}

func mustAWSEnrollment(t *testing.T, store EnrollmentChallengeStore, proofs AWSProofVerifier, inspector AWSFleetInspector) *AWSEnrollment {
	t.Helper()
	enrollment, err := NewAWSEnrollment(store, testAWSFleetCatalog(), proofs, inspector)
	if err != nil {
		t.Fatal(err)
	}
	return enrollment
}

func testAWSFleetCatalog() *AWSFleetCatalog {
	policy := testAWSFleetPolicy()
	return &AWSFleetCatalog{revision: "r1", byPool: map[string]AWSFleetPolicy{policy.Pool: policy}}
}

func validChallengeRequest() nodev1.ChallengeRequest {
	return nodev1.ChallengeRequest{
		NodeID: "aws/aws/123456789012/us-east-1/i-0123456789abcdef0", IncarnationID: "ninc-test",
		Pool: "pool-a", Attestation: nodev1.AttestationAWSSigV4,
	}
}

func validAWSEnrollRequest(challengeID, challenge string, signedAt time.Time) nodev1.EnrollRequest {
	challengeRequest := validChallengeRequest()
	policy := testAWSFleetPolicy()
	proof := validAWSSigV4Proof(policy, challenge, signedAt)
	proof.ChallengeID = challengeID
	return nodev1.EnrollRequest{
		NodeID: challengeRequest.NodeID, IncarnationID: challengeRequest.IncarnationID, Pool: challengeRequest.Pool,
		Attestation: nodev1.EnrollmentAttestation{Type: nodev1.AttestationAWSSigV4, AWSSigV4: &proof},
	}
}

func validAWSInstanceEvidence() AWSInstanceEvidence {
	return AWSInstanceEvidence{
		InstanceID: "i-0123456789abcdef0", AMI: "ami-0123456789abcdef0", State: "running",
		AutoScalingGroup: "ampule-a", AutoScalingLifecycle: "InService", AutoScalingHealth: "HEALTHY",
	}
}

func asChallengeStore(value any) EnrollmentChallengeStore {
	if value == nil {
		return nil
	}
	return value.(EnrollmentChallengeStore)
}
func asCatalog(value any) *AWSFleetCatalog {
	if value == nil {
		return nil
	}
	return value.(*AWSFleetCatalog)
}
func asProofVerifier(value any) AWSProofVerifier {
	if value == nil {
		return nil
	}
	return value.(AWSProofVerifier)
}
func asFleetInspector(value any) AWSFleetInspector {
	if value == nil {
		return nil
	}
	return value.(AWSFleetInspector)
}
