package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
)

const (
	instanceIdentityCredentialsPath = "identity-credentials/ec2/security-credentials/ec2-instance"
	awsEnrollmentChallengeHeader    = "X-Ampule-Challenge"
	emptyPayloadSHA256              = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	maxIMDSCredentialBytes          = 8 << 10
)

type awsEnrollmentProof struct {
	PresignedURL  string
	SignedHeaders http.Header
}

type awsEnrollmentProofBuilder interface {
	Build(context.Context, string) (awsEnrollmentProof, error)
}

type awsIdentityCredentialSource interface {
	Retrieve(context.Context) (aws.Credentials, error)
}

type awsSigV4ProofBuilder struct {
	credentials awsIdentityCredentialSource
	region      string
	stsEndpoint string
	now         func() time.Time
	signer      *v4.Signer
}

func newAWSSigV4ProofBuilder(region, stsEndpoint string) awsEnrollmentProofBuilder {
	metadataClient := imds.New(imds.Options{
		// Pin the link-local endpoint so process environment cannot redirect the
		// identity credential request to another server.
		Endpoint:          "http://169.254.169.254",
		EnableFallback:    aws.FalseTernary,
		ClientEnableState: imds.ClientEnabled,
		HTTPClient: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	})
	return &awsSigV4ProofBuilder{
		credentials: imdsIdentityCredentialSource{client: metadataClient, now: time.Now},
		region:      region,
		stsEndpoint: strings.TrimRight(stsEndpoint, "/"),
		now:         time.Now,
		signer:      v4.NewSigner(),
	}
}

func (b *awsSigV4ProofBuilder) Build(ctx context.Context, challenge string) (awsEnrollmentProof, error) {
	if challenge == "" || len(challenge) > 4096 || strings.ContainsAny(challenge, "\r\n") {
		return awsEnrollmentProof{}, errors.New("invalid enrollment challenge")
	}
	credentials, err := b.credentials.Retrieve(ctx)
	if err != nil {
		return awsEnrollmentProof{}, fmt.Errorf("retrieve EC2 instance identity credential: %w", err)
	}
	if !credentials.HasKeys() || credentials.SessionToken == "" {
		return awsEnrollmentProof{}, errors.New("EC2 instance identity credential is incomplete")
	}

	endpoint, err := url.Parse(b.stsEndpoint)
	if err != nil {
		return awsEnrollmentProof{}, errors.New("invalid configured STS endpoint")
	}
	if endpoint.Path == "" {
		endpoint.Path = "/"
	}
	query := endpoint.Query()
	query.Set("Action", "GetCallerIdentity")
	query.Set("Version", "2011-06-15")
	query.Set("X-Amz-Expires", "60")
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return awsEnrollmentProof{}, errors.New("construct STS identity proof")
	}
	request.Header.Set(awsEnrollmentChallengeHeader, challenge)

	signedURL, signedHeaders, err := b.signer.PresignHTTP(
		ctx, credentials, request, emptyPayloadSHA256, "sts", b.region, b.now().UTC(),
		func(options *v4.SignerOptions) { options.DisableHeaderHoisting = true },
	)
	if err != nil {
		return awsEnrollmentProof{}, errors.New("sign STS identity proof")
	}
	if signedHeaders.Get(awsEnrollmentChallengeHeader) != challenge {
		return awsEnrollmentProof{}, errors.New("STS identity proof did not sign the enrollment challenge")
	}
	return awsEnrollmentProof{PresignedURL: signedURL, SignedHeaders: signedHeaders.Clone()}, nil
}

type metadataClient interface {
	GetMetadata(context.Context, *imds.GetMetadataInput, ...func(*imds.Options)) (*imds.GetMetadataOutput, error)
}

type imdsIdentityCredentialSource struct {
	client metadataClient
	now    func() time.Time
}

type imdsIdentityCredentialDocument struct {
	Code            string    `json:"Code"`
	Message         string    `json:"Message"`
	Type            string    `json:"Type"`
	LastUpdated     time.Time `json:"LastUpdated"`
	AccessKeyID     string    `json:"AccessKeyId"`
	SecretAccessKey string    `json:"SecretAccessKey"`
	Token           string    `json:"Token"`
	Expiration      time.Time `json:"Expiration"`
}

func (s imdsIdentityCredentialSource) Retrieve(ctx context.Context) (aws.Credentials, error) {
	output, err := s.client.GetMetadata(ctx, &imds.GetMetadataInput{Path: instanceIdentityCredentialsPath})
	if err != nil {
		return aws.Credentials{}, errors.New("request instance identity credential from IMDS")
	}
	if output == nil || output.Content == nil {
		return aws.Credentials{}, errors.New("instance identity credential response from IMDS is empty")
	}
	defer output.Content.Close()
	contents, err := io.ReadAll(io.LimitReader(output.Content, maxIMDSCredentialBytes+1))
	if err != nil {
		return aws.Credentials{}, errors.New("read instance identity credential from IMDS")
	}
	if len(contents) > maxIMDSCredentialBytes {
		return aws.Credentials{}, errors.New("instance identity credential response exceeds 8 KiB")
	}
	var document imdsIdentityCredentialDocument
	decoder := json.NewDecoder(strings.NewReader(string(contents)))
	if err := decoder.Decode(&document); err != nil {
		return aws.Credentials{}, errors.New("decode instance identity credential from IMDS")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return aws.Credentials{}, errors.New("decode instance identity credential from IMDS")
	}
	if document.Code != "Success" || document.AccessKeyID == "" || document.SecretAccessKey == "" ||
		document.Token == "" || document.Expiration.IsZero() {
		return aws.Credentials{}, errors.New("instance identity credential from IMDS is incomplete")
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	if !document.Expiration.After(now()) {
		return aws.Credentials{}, errors.New("instance identity credential from IMDS has expired")
	}
	return aws.Credentials{
		AccessKeyID: document.AccessKeyID, SecretAccessKey: document.SecretAccessKey,
		SessionToken: document.Token, Source: "EC2InstanceIdentityRole",
		CanExpire: true, Expires: document.Expiration,
	}, nil
}
