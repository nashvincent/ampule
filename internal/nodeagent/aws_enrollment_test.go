package nodeagent

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
)

type staticIdentityCredentials struct {
	credentials aws.Credentials
	calls       int
}

func (s *staticIdentityCredentials) Retrieve(context.Context) (aws.Credentials, error) {
	s.calls++
	return s.credentials, nil
}

func TestAWSSigV4ProofSignsChallengeWithIdentityCredential(t *testing.T) {
	source := &staticIdentityCredentials{credentials: aws.Credentials{
		AccessKeyID: "ASIATESTIDENTITY", SecretAccessKey: "test-secret",
		SessionToken: "test-session-token", CanExpire: true,
		Expires: time.Date(2026, time.August, 23, 13, 0, 0, 0, time.UTC),
	}}
	builder := &awsSigV4ProofBuilder{
		credentials: source, region: "us-east-1", stsEndpoint: "https://sts.us-east-1.amazonaws.com",
		now:    func() time.Time { return time.Date(2026, time.August, 23, 12, 0, 0, 0, time.UTC) },
		signer: v4SignerForTest(),
	}
	proof, err := builder.Build(context.Background(), "challenge-value")
	if err != nil {
		t.Fatal(err)
	}
	if source.calls != 1 {
		t.Fatalf("credential calls = %d", source.calls)
	}
	parsed, err := url.Parse(proof.PresignedURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scheme != "https" || parsed.Host != "sts.us-east-1.amazonaws.com" || parsed.Path != "/" {
		t.Fatalf("signed STS target = %s", parsed.Redacted())
	}
	query := parsed.Query()
	if query.Get("Action") != "GetCallerIdentity" || query.Get("Version") != "2011-06-15" || query.Get("X-Amz-Expires") != "60" {
		t.Fatalf("signed STS query is missing fixed parameters: %v", query)
	}
	if query.Get("X-Amz-Credential") == "" || query.Get("X-Amz-Signature") == "" || query.Get("X-Amz-Security-Token") != "test-session-token" {
		t.Fatal("signed STS query is missing temporary-credential proof")
	}
	if proof.SignedHeaders.Get(awsEnrollmentChallengeHeader) != "challenge-value" {
		t.Fatalf("signed challenge = %q", proof.SignedHeaders.Get(awsEnrollmentChallengeHeader))
	}
	if len(proof.SignedHeaders) != 2 || proof.SignedHeaders.Get("Host") != "sts.us-east-1.amazonaws.com" {
		t.Fatalf("signed headers = %v", proof.SignedHeaders)
	}
	if !strings.Contains(query.Get("X-Amz-SignedHeaders"), strings.ToLower(awsEnrollmentChallengeHeader)) {
		t.Fatalf("signed header list = %q", query.Get("X-Amz-SignedHeaders"))
	}
}

func TestAWSSigV4ProofRejectsUnsafeChallenge(t *testing.T) {
	builder := &awsSigV4ProofBuilder{}
	for _, challenge := range []string{"", "bad\nchallenge", strings.Repeat("x", 4097)} {
		if _, err := builder.Build(context.Background(), challenge); err == nil {
			t.Fatalf("challenge of length %d was accepted", len(challenge))
		}
	}
}

type fakeMetadataClient struct {
	path string
	body string
}

func (c *fakeMetadataClient) GetMetadata(_ context.Context, input *imds.GetMetadataInput, _ ...func(*imds.Options)) (*imds.GetMetadataOutput, error) {
	c.path = input.Path
	return &imds.GetMetadataOutput{Content: io.NopCloser(strings.NewReader(c.body))}, nil
}

func TestIMDSIdentityCredentialSourceUsesIdentityRolePath(t *testing.T) {
	client := &fakeMetadataClient{body: `{
		"Code":"Success", "LastUpdated":"2026-08-23T12:00:00Z", "Type":"AWS-HMAC",
		"AccessKeyId":"ASIATEST", "SecretAccessKey":"secret", "Token":"session",
		"Expiration":"2026-08-23T13:00:00Z"
	}`}
	credentials, err := (imdsIdentityCredentialSource{
		client: client,
		now:    func() time.Time { return time.Date(2026, time.August, 23, 12, 0, 0, 0, time.UTC) },
	}).Retrieve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if client.path != instanceIdentityCredentialsPath {
		t.Fatalf("metadata path = %q", client.path)
	}
	if credentials.AccessKeyID != "ASIATEST" || credentials.SecretAccessKey != "secret" || credentials.SessionToken != "session" || !credentials.CanExpire {
		t.Fatal("identity credentials were not decoded")
	}
}

func TestIMDSIdentityCredentialSourceBoundsAndValidatesResponse(t *testing.T) {
	tests := map[string]string{
		"oversized":  strings.Repeat("x", maxIMDSCredentialBytes+1),
		"malformed":  `{`,
		"incomplete": `{"Code":"Success","AccessKeyId":"key"}`,
		"trailing": `{"Code":"Success","AccessKeyId":"key","SecretAccessKey":"secret","Token":"token",` +
			`"Expiration":"2026-08-23T13:00:00Z"} {}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			client := &fakeMetadataClient{body: body}
			if _, err := (imdsIdentityCredentialSource{client: client}).Retrieve(context.Background()); err == nil {
				t.Fatal("unsafe IMDS credential response was accepted")
			}
		})
	}
}

// Kept behind a helper so tests and production use the same SDK signer while
// the fixture remains easy to identify during review.
func v4SignerForTest() *v4.Signer { return v4.NewSigner() }
