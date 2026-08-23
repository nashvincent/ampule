package nodeauth

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

const (
	awsChallengeHeader  = "X-Ampule-Challenge"
	maxAWSProofURLBytes = 16 << 10
	maxAWSSTSBodyBytes  = 64 << 10
)

var ErrEnrollmentUnavailable = errors.New("node enrollment verifier unavailable")

type AWSCallerIdentity struct {
	Partition  string
	AccountID  string
	InstanceID string
}

type AWSSTSProofVerifier struct {
	client *http.Client
	now    func() time.Time
}

func NewAWSSTSProofVerifier(client *http.Client) *AWSSTSProofVerifier {
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = 5 * time.Second
		client = &http.Client{
			Transport: transport,
			Timeout:   10 * time.Second,
		}
	}
	bounded := *client
	bounded.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	if bounded.Timeout <= 0 || bounded.Timeout > 10*time.Second {
		bounded.Timeout = 10 * time.Second
	}
	return &AWSSTSProofVerifier{client: &bounded, now: time.Now}
}

func challengeFromSignedHeaders(headers map[string][]string) (string, error) {
	if len(headers) != 2 {
		return "", ErrEnrollmentRejected
	}
	var challenge string
	var host string
	for name, values := range headers {
		if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 4096 {
			return "", ErrEnrollmentRejected
		}
		switch {
		case strings.EqualFold(name, awsChallengeHeader):
			if challenge != "" {
				return "", ErrEnrollmentRejected
			}
			challenge = values[0]
		case strings.EqualFold(name, "Host"):
			if host != "" {
				return "", ErrEnrollmentRejected
			}
			host = values[0]
		default:
			return "", ErrEnrollmentRejected
		}
	}
	if challenge == "" || host == "" {
		return "", ErrEnrollmentRejected
	}
	return challenge, nil
}

func (v *AWSSTSProofVerifier) Verify(ctx context.Context, policy AWSFleetPolicy, proof nodev1.AWSSigV4Proof, challenge string, issuedAt, expiresAt time.Time) (AWSCallerIdentity, error) {
	if v == nil || v.client == nil || v.now == nil || challenge == "" || len(proof.PresignedURL) > maxAWSProofURLBytes {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	parsed, err := validatePresignedSTSProof(policy, proof, challenge, issuedAt, expiresAt, v.now().UTC())
	if err != nil {
		return AWSCallerIdentity{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	request.Header.Set(awsChallengeHeader, challenge)
	response, err := v.client.Do(request)
	if err != nil {
		return AWSCallerIdentity{}, fmt.Errorf("%w: verify AWS caller", ErrEnrollmentUnavailable)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxAWSSTSBodyBytes))
		if response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests {
			return AWSCallerIdentity{}, ErrEnrollmentUnavailable
		}
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	limited := &io.LimitedReader{R: response.Body, N: maxAWSSTSBodyBytes + 1}
	var document getCallerIdentityResponse
	decoder := xml.NewDecoder(limited)
	if err := decoder.Decode(&document); err != nil || limited.N <= 0 {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	if document.Result.UserID == "" || len(document.Result.UserID) > 512 {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	return parseInstanceIdentityCaller(document.Result.Account, document.Result.ARN)
}

func validatePresignedSTSProof(policy AWSFleetPolicy, proof nodev1.AWSSigV4Proof, challenge string, issuedAt, expiresAt, now time.Time) (*url.URL, error) {
	parsed, err := url.Parse(proof.PresignedURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" ||
		parsed.Path != "/" || parsed.RawPath != "" || parsed.Hostname() == "" || parsed.Port() != "" {
		return nil, ErrEnrollmentRejected
	}
	expected, err := url.Parse(policy.STSEndpoint)
	if err != nil || parsed.Scheme != expected.Scheme || parsed.Host != expected.Host {
		return nil, ErrEnrollmentRejected
	}
	hostValues := proof.SignedHeaders["Host"]
	if len(hostValues) != 1 || hostValues[0] != expected.Host {
		return nil, ErrEnrollmentRejected
	}
	challengeValues := proof.SignedHeaders[awsChallengeHeader]
	if len(challengeValues) != 1 || challengeValues[0] != challenge {
		return nil, ErrEnrollmentRejected
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return nil, ErrEnrollmentRejected
	}
	allowed := map[string]struct{}{
		"Action": {}, "Version": {}, "X-Amz-Algorithm": {}, "X-Amz-Credential": {},
		"X-Amz-Date": {}, "X-Amz-Expires": {}, "X-Amz-Security-Token": {},
		"X-Amz-SignedHeaders": {}, "X-Amz-Signature": {},
	}
	for key, values := range query {
		if _, ok := allowed[key]; !ok || len(values) != 1 || values[0] == "" {
			return nil, ErrEnrollmentRejected
		}
	}
	if len(query) != len(allowed) || query.Get("Action") != "GetCallerIdentity" || query.Get("Version") != "2011-06-15" ||
		query.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" || query.Get("X-Amz-SignedHeaders") != "host;x-ampule-challenge" {
		return nil, ErrEnrollmentRejected
	}
	if token := query.Get("X-Amz-Security-Token"); len(token) < 16 || len(token) > 4096 {
		return nil, ErrEnrollmentRejected
	}
	signature, err := hex.DecodeString(query.Get("X-Amz-Signature"))
	if err != nil || len(signature) != 32 {
		return nil, ErrEnrollmentRejected
	}
	credential := strings.Split(query.Get("X-Amz-Credential"), "/")
	if len(credential) != 5 || credential[0] == "" || len(credential[0]) > 128 || credential[2] != policy.Region ||
		credential[3] != "sts" || credential[4] != "aws4_request" {
		return nil, ErrEnrollmentRejected
	}
	signedAt, err := time.Parse("20060102T150405Z", query.Get("X-Amz-Date"))
	if err != nil || credential[1] != signedAt.Format("20060102") {
		return nil, ErrEnrollmentRejected
	}
	seconds, err := strconv.Atoi(query.Get("X-Amz-Expires"))
	if err != nil || seconds < 1 || seconds > 60 {
		return nil, ErrEnrollmentRejected
	}
	if issuedAt.IsZero() || expiresAt.IsZero() || !expiresAt.After(issuedAt) || now.Before(issuedAt.Add(-30*time.Second)) ||
		!now.Before(expiresAt) || signedAt.Before(issuedAt.Add(-30*time.Second)) || signedAt.After(expiresAt) ||
		now.Before(signedAt.Add(-30*time.Second)) || !now.Before(signedAt.Add(time.Duration(seconds)*time.Second)) {
		return nil, ErrEnrollmentRejected
	}
	return parsed, nil
}

type getCallerIdentityResponse struct {
	Result struct {
		ARN     string `xml:"Arn"`
		Account string `xml:"Account"`
		UserID  string `xml:"UserId"`
	} `xml:"GetCallerIdentityResult"`
}

func parseInstanceIdentityCaller(account, arn string) (AWSCallerIdentity, error) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "sts" || parts[3] != "" ||
		parts[4] != account || !awsAccountPattern.MatchString(account) {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	const prefix = "assumed-role/aws:ec2-instance/"
	if !strings.HasPrefix(parts[5], prefix) {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	instanceID := strings.TrimPrefix(parts[5], prefix)
	if !awsInstancePattern.MatchString(instanceID) {
		return AWSCallerIdentity{}, ErrEnrollmentRejected
	}
	return AWSCallerIdentity{Partition: parts[1], AccountID: account, InstanceID: instanceID}, nil
}
