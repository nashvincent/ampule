package nodeauth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestLocalEnrollmentIssuesBoundShortLivedCredential(t *testing.T) {
	tokens := testTokens(t, "current", map[string][]byte{"current": []byte(strings.Repeat("k", 32))})
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	tokens.now = func() time.Time { return now }
	service := &Service{tokens: tokens, localSecret: []byte(strings.Repeat("s", 32))}
	request := nodev1.EnrollRequest{
		NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a",
		Attestation: nodev1.EnrollmentAttestation{Type: nodev1.AttestationLocalPSK},
	}
	response, err := service.Enroll(context.Background(), request, strings.Repeat("s", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Validate(); err != nil {
		t.Fatal(err)
	}
	identity, err := service.Authenticate("Bearer " + response.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if identity != (Identity{NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a"}) {
		t.Fatalf("identity = %#v", identity)
	}
	if _, err := service.Enroll(context.Background(), request, "wrong"); err == nil {
		t.Fatal("wrong bootstrap credential was accepted")
	}
}

func TestEnrollmentAuthorizerRunsBeforeCredentialIssuance(t *testing.T) {
	tokens := testTokens(t, "current", map[string][]byte{"current": []byte(strings.Repeat("k", 32))})
	service := &Service{tokens: tokens, localSecret: []byte(strings.Repeat("s", 32))}
	request := nodev1.EnrollRequest{
		NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a",
		Attestation: nodev1.EnrollmentAttestation{Type: nodev1.AttestationLocalPSK},
	}
	called := false
	_, err := service.EnrollAuthorized(context.Background(), request, strings.Repeat("s", 32), func(_ context.Context, nodeID, incarnation, pool, lifecycle string) error {
		called = true
		if nodeID != request.NodeID || incarnation != request.IncarnationID || pool != request.Pool || lifecycle != "InService" {
			t.Fatalf("authorization input = %q/%q/%q/%q", nodeID, incarnation, pool, lifecycle)
		}
		return errors.New("fenced")
	})
	if !called || !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("called/error = %v/%v", called, err)
	}
}

func TestAuthenticationRejectsMalformedAuthorization(t *testing.T) {
	service := &Service{tokens: testTokens(t, "current", map[string][]byte{"current": []byte(strings.Repeat("k", 32))})}
	for _, value := range []string{"", "Bearer", "bearer token", "Bearer a b", "Ampule-Bootstrap value"} {
		if _, err := service.Authenticate(value); err == nil {
			t.Fatalf("authorization %q was accepted", value)
		}
	}
}
