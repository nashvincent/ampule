package nodeauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestChallengeFromSignedHeadersIsExactAndBounded(t *testing.T) {
	valid := map[string][]string{"Host": {"sts.us-east-1.amazonaws.com"}, awsChallengeHeader: {"challenge"}}
	if got, err := challengeFromSignedHeaders(valid); err != nil || got != "challenge" {
		t.Fatalf("challenge = %q, error = %v", got, err)
	}
	tests := []map[string][]string{
		nil,
		{"Host": {"sts.us-east-1.amazonaws.com"}},
		{"Host": {"sts.us-east-1.amazonaws.com"}, awsChallengeHeader: {""}},
		{"Host": {"sts.us-east-1.amazonaws.com"}, awsChallengeHeader: {"a", "b"}},
		{"Host": {"sts.us-east-1.amazonaws.com"}, awsChallengeHeader: {strings.Repeat("x", 4097)}},
		{"Host": {"sts.us-east-1.amazonaws.com"}, awsChallengeHeader: {"challenge"}, "X-Other": {"value"}},
		{"Host": {"sts.us-east-1.amazonaws.com"}, "host": {"duplicate"}},
	}
	for i, headers := range tests {
		if _, err := challengeFromSignedHeaders(headers); !errors.Is(err, ErrEnrollmentRejected) {
			t.Fatalf("case %d error = %v, want ErrEnrollmentRejected", i, err)
		}
	}
}

func TestValidatePresignedSTSProofRejectMatrix(t *testing.T) {
	policy := testAWSFleetPolicy()
	challenge := "challenge-value"
	issuedAt := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	expiresAt := issuedAt.Add(time.Minute)
	now := issuedAt.Add(5 * time.Second)
	valid := validAWSSigV4Proof(policy, challenge, issuedAt)
	if _, err := validatePresignedSTSProof(policy, valid, challenge, issuedAt, expiresAt, now); err != nil {
		t.Fatalf("valid proof rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*AWSFleetPolicy, *nodev1.AWSSigV4Proof, *string, *time.Time, *time.Time, *time.Time)
	}{
		{"http", mutateProofURL(func(u *url.URL) { u.Scheme = "http" })},
		{"userinfo", mutateProofURL(func(u *url.URL) { u.User = url.User("attacker") })},
		{"fragment", mutateProofURL(func(u *url.URL) { u.Fragment = "fragment" })},
		{"path", mutateProofURL(func(u *url.URL) { u.Path = "/other" })},
		{"port", mutateProofURL(func(u *url.URL) { u.Host += ":443" })},
		{"host", mutateProofURL(func(u *url.URL) { u.Host = "evil.example" })},
		{"extra query", mutateProofQuery(func(q url.Values) { q.Set("Extra", "true") })},
		{"duplicate query", mutateProofRawQuery(func(u *url.URL) { u.RawQuery += "&Action=GetCallerIdentity" })},
		{"action", mutateProofQuery(func(q url.Values) { q.Set("Action", "AssumeRole") })},
		{"version", mutateProofQuery(func(q url.Values) { q.Set("Version", "old") })},
		{"algorithm", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Algorithm", "AWS4-RSA-SHA256") })},
		{"signed headers", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-SignedHeaders", "host") })},
		{"short session token", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Security-Token", "short") })},
		{"bad signature", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Signature", "xyz") })},
		{"credential region", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Credential", "ASIAX/20260823/eu-west-1/sts/aws4_request") })},
		{"credential service", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Credential", "ASIAX/20260823/us-east-1/s3/aws4_request") })},
		{"credential date", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Credential", "ASIAX/20260822/us-east-1/sts/aws4_request") })},
		{"bad date", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Date", "not-a-date") })},
		{"zero expiry", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Expires", "0") })},
		{"long expiry", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Expires", "61") })},
		{"wrong host header", func(_ *AWSFleetPolicy, p *nodev1.AWSSigV4Proof, _ *string, _, _, _ *time.Time) {
			p.SignedHeaders["Host"] = []string{"evil.example"}
		}},
		{"wrong challenge header", func(_ *AWSFleetPolicy, p *nodev1.AWSSigV4Proof, _ *string, _, _, _ *time.Time) {
			p.SignedHeaders[awsChallengeHeader] = []string{"other"}
		}},
		{"zero issued", func(_ *AWSFleetPolicy, _ *nodev1.AWSSigV4Proof, _ *string, issued, _, _ *time.Time) {
			*issued = time.Time{}
		}},
		{"expired challenge", func(_ *AWSFleetPolicy, _ *nodev1.AWSSigV4Proof, _ *string, _, _, now *time.Time) { *now = expiresAt }},
		{"before challenge", func(_ *AWSFleetPolicy, _ *nodev1.AWSSigV4Proof, _ *string, _, _, now *time.Time) {
			*now = issuedAt.Add(-31 * time.Second)
		}},
		{"signature predates challenge", mutateProofQuery(func(q url.Values) {
			q.Set("X-Amz-Date", "20260823T115929Z")
			q.Set("X-Amz-Credential", "ASIAX/20260823/us-east-1/sts/aws4_request")
		})},
		{"signature in future", mutateProofQuery(func(q url.Values) { q.Set("X-Amz-Date", "20260823T120036Z") })},
		{"signature expired", func(_ *AWSFleetPolicy, _ *nodev1.AWSSigV4Proof, _ *string, _, _, now *time.Time) {
			*now = issuedAt.Add(60 * time.Second)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := policy
			proof := cloneAWSProof(valid)
			c, issued, expires, clock := challenge, issuedAt, expiresAt, now
			tt.mutate(&p, &proof, &c, &issued, &expires, &clock)
			if _, err := validatePresignedSTSProof(p, proof, c, issued, expires, clock); !errors.Is(err, ErrEnrollmentRejected) {
				t.Fatalf("error = %v, want ErrEnrollmentRejected", err)
			}
		})
	}
}

func TestParseInstanceIdentityCallerExactARN(t *testing.T) {
	valid := "arn:aws:sts::123456789012:assumed-role/aws:ec2-instance/i-0123456789abcdef0"
	caller, err := parseInstanceIdentityCaller("123456789012", valid)
	if err != nil {
		t.Fatal(err)
	}
	if caller != (AWSCallerIdentity{Partition: "aws", AccountID: "123456789012", InstanceID: "i-0123456789abcdef0"}) {
		t.Fatalf("caller = %#v", caller)
	}
	for _, arn := range []string{
		"", "arn:aws:iam::123456789012:role/x",
		"arn:aws:sts:us-east-1:123456789012:assumed-role/aws:ec2-instance/i-0123456789abcdef0",
		"arn:aws:sts::999999999999:assumed-role/aws:ec2-instance/i-0123456789abcdef0",
		"arn:aws:sts::123456789012:assumed-role/other/i-0123456789abcdef0",
		"arn:aws:sts::123456789012:assumed-role/aws:ec2-instance/i-invalid",
		"arn:aws:sts::123456789012:assumed-role/aws:ec2-instance/i-0123456789abcdef0/suffix",
	} {
		if _, err := parseInstanceIdentityCaller("123456789012", arn); !errors.Is(err, ErrEnrollmentRejected) {
			t.Fatalf("ARN %q error = %v, want ErrEnrollmentRejected", arn, err)
		}
	}
}

func TestAWSSTSProofVerifierResponseAndErrorClassification(t *testing.T) {
	policy := testAWSFleetPolicy()
	challenge := "challenge-value"
	issuedAt := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	proof := validAWSSigV4Proof(policy, challenge, issuedAt)
	validXML := `<GetCallerIdentityResponse><GetCallerIdentityResult><Arn>arn:aws:sts::123456789012:assumed-role/aws:ec2-instance/i-0123456789abcdef0</Arn><Account>123456789012</Account><UserId>x</UserId></GetCallerIdentityResult></GetCallerIdentityResponse>`
	tests := []struct {
		name       string
		response   *http.Response
		roundErr   error
		want       error
		wantCaller AWSCallerIdentity
	}{
		{name: "valid", response: proofHTTPResponse(http.StatusOK, validXML), wantCaller: AWSCallerIdentity{Partition: "aws", AccountID: "123456789012", InstanceID: "i-0123456789abcdef0"}},
		{name: "transport unavailable", roundErr: errors.New("dial failed"), want: ErrEnrollmentUnavailable},
		{name: "throttled unavailable", response: proofHTTPResponse(http.StatusTooManyRequests, "slow down"), want: ErrEnrollmentUnavailable},
		{name: "server unavailable", response: proofHTTPResponse(http.StatusServiceUnavailable, "down"), want: ErrEnrollmentUnavailable},
		{name: "forbidden rejected", response: proofHTTPResponse(http.StatusForbidden, "no"), want: ErrEnrollmentRejected},
		{name: "redirect rejected", response: proofHTTPResponse(http.StatusFound, ""), want: ErrEnrollmentRejected},
		{name: "invalid xml", response: proofHTTPResponse(http.StatusOK, "not xml"), want: ErrEnrollmentRejected},
		{name: "trailing xml", response: proofHTTPResponse(http.StatusOK, validXML+`<extra/>`), want: ErrEnrollmentRejected},
		{name: "wrong arn", response: proofHTTPResponse(http.StatusOK, strings.Replace(validXML, "aws:ec2-instance", "other", 1)), want: ErrEnrollmentRejected},
		{name: "oversized", response: proofHTTPResponse(http.StatusOK, strings.Repeat("x", maxAWSSTSBodyBytes+1)), want: ErrEnrollmentRejected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.Method != http.MethodGet || request.Header.Get(awsChallengeHeader) != challenge {
					t.Fatalf("unexpected replay request: %s challenge=%q", request.Method, request.Header.Get(awsChallengeHeader))
				}
				if tt.roundErr != nil {
					return nil, tt.roundErr
				}
				response := tt.response
				response.Request = request
				return response, nil
			})}
			verifier := NewAWSSTSProofVerifier(client)
			verifier.now = func() time.Time { return issuedAt.Add(5 * time.Second) }
			caller, err := verifier.Verify(context.Background(), policy, proof, challenge, issuedAt, issuedAt.Add(time.Minute))
			if tt.want != nil {
				if !errors.Is(err, tt.want) {
					t.Fatalf("error = %v, want %v", err, tt.want)
				}
				return
			}
			if err != nil || caller != tt.wantCaller {
				t.Fatalf("caller = %#v, error = %v", caller, err)
			}
		})
	}
}

func TestAWSSTSProofVerifierNeverFollowsRedirects(t *testing.T) {
	policy := testAWSFleetPolicy()
	challenge := "challenge-value"
	issuedAt := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	proof := validAWSSigV4Proof(policy, challenge, issuedAt)
	validXML := `<GetCallerIdentityResponse><GetCallerIdentityResult><Arn>arn:aws:sts::123456789012:assumed-role/aws:ec2-instance/i-0123456789abcdef0</Arn><Account>123456789012</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`
	var calls atomic.Int32
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			response := proofHTTPResponse(http.StatusFound, "")
			response.Header.Set("Location", proof.PresignedURL)
			response.Request = request
			return response, nil
		}
		response := proofHTTPResponse(http.StatusOK, validXML)
		response.Request = request
		return response, nil
	})}
	verifier := NewAWSSTSProofVerifier(client)
	verifier.now = func() time.Time { return issuedAt.Add(5 * time.Second) }
	if _, err := verifier.Verify(context.Background(), policy, proof, challenge, issuedAt, issuedAt.Add(time.Minute)); !errors.Is(err, ErrEnrollmentRejected) {
		t.Fatalf("redirect error = %v, want ErrEnrollmentRejected", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("round trips = %d, verifier followed a redirect", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func proofHTTPResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d status", status), Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func validAWSSigV4Proof(policy AWSFleetPolicy, challenge string, signedAt time.Time) nodev1.AWSSigV4Proof {
	query := url.Values{
		"Action": {"GetCallerIdentity"}, "Version": {"2011-06-15"},
		"X-Amz-Algorithm":  {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential": {"ASIAX/" + signedAt.Format("20060102") + "/" + policy.Region + "/sts/aws4_request"},
		"X-Amz-Date":       {signedAt.Format("20060102T150405Z")}, "X-Amz-Expires": {"60"},
		"X-Amz-Security-Token": {"temporary-session-token"},
		"X-Amz-SignedHeaders":  {"host;x-ampule-challenge"},
		"X-Amz-Signature":      {strings.Repeat("a", 64)},
	}
	return nodev1.AWSSigV4Proof{
		ChallengeID: "ench_test", PresignedURL: policy.STSEndpoint + "/?" + query.Encode(),
		SignedHeaders: map[string][]string{"Host": {strings.TrimPrefix(policy.STSEndpoint, "https://")}, awsChallengeHeader: {challenge}},
	}
}

func cloneAWSProof(proof nodev1.AWSSigV4Proof) nodev1.AWSSigV4Proof {
	clone := proof
	clone.SignedHeaders = make(map[string][]string, len(proof.SignedHeaders))
	for key, values := range proof.SignedHeaders {
		clone.SignedHeaders[key] = append([]string(nil), values...)
	}
	return clone
}

func mutateProofURL(mutate func(*url.URL)) func(*AWSFleetPolicy, *nodev1.AWSSigV4Proof, *string, *time.Time, *time.Time, *time.Time) {
	return func(_ *AWSFleetPolicy, proof *nodev1.AWSSigV4Proof, _ *string, _, _, _ *time.Time) {
		u, _ := url.Parse(proof.PresignedURL)
		mutate(u)
		proof.PresignedURL = u.String()
	}
}

func mutateProofQuery(mutate func(url.Values)) func(*AWSFleetPolicy, *nodev1.AWSSigV4Proof, *string, *time.Time, *time.Time, *time.Time) {
	return mutateProofURL(func(u *url.URL) {
		query := u.Query()
		mutate(query)
		u.RawQuery = query.Encode()
	})
}

func mutateProofRawQuery(mutate func(*url.URL)) func(*AWSFleetPolicy, *nodev1.AWSSigV4Proof, *string, *time.Time, *time.Time, *time.Time) {
	return mutateProofURL(mutate)
}
