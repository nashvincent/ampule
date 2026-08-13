package checkpointartifact

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type S3Config struct {
	Endpoint             string
	Bucket               string
	Region               string
	PathStyle            bool
	CreateBucket         bool
	CredentialsDirectory string
}

type S3Store struct {
	client *s3.Client
	bucket string
}

func NewS3Store(ctx context.Context, settings S3Config) (*S3Store, error) {
	if settings.Bucket == "" || settings.Region == "" {
		return nil, fmt.Errorf("checkpoint bucket and region are required")
	}
	loadOptions := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(settings.Region)}
	accessKey, secretKey, present, err := loadStaticCredentials(settings.CredentialsDirectory)
	if err != nil {
		return nil, err
	}
	if present {
		loadOptions = append(loadOptions, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
		))
	}
	awsSettings, err := awsconfig.LoadDefaultConfig(ctx, loadOptions...)
	if err != nil {
		return nil, fmt.Errorf("load AWS checkpoint configuration: %w", err)
	}
	client := s3.NewFromConfig(awsSettings, func(options *s3.Options) {
		options.UsePathStyle = settings.PathStyle
		if settings.Endpoint != "" {
			options.BaseEndpoint = aws.String(strings.TrimRight(settings.Endpoint, "/"))
		}
	})
	store := &S3Store{client: client, bucket: settings.Bucket}
	if settings.CreateBucket {
		if err := store.ensureBucket(ctx, settings); err != nil {
			return nil, err
		}
	}
	return store, nil
}

func (s *S3Store) Put(ctx context.Context, key string, body io.Reader, size int64, digest string) error {
	if err := ValidateObjectKey(key); err != nil {
		return err
	}
	rawDigest, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:"))
	if err != nil || len(rawDigest) != 32 {
		return fmt.Errorf("invalid checkpoint object digest")
	}
	if existing, headErr := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)}); headErr == nil {
		if existing.ContentLength == nil || *existing.ContentLength != size || existing.Metadata["ampule-sha256"] != strings.TrimPrefix(digest, "sha256:") {
			return fmt.Errorf("existing checkpoint object %q does not match its content address", key)
		}
		return nil
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:         aws.String(s.bucket),
		Key:            aws.String(key),
		Body:           body,
		ContentLength:  aws.Int64(size),
		ChecksumSHA256: aws.String(base64.StdEncoding.EncodeToString(rawDigest)),
		Metadata:       map[string]string{"ampule-sha256": strings.TrimPrefix(digest, "sha256:")},
	})
	if err != nil {
		return fmt.Errorf("put checkpoint object %q: %w", key, err)
	}
	return nil
}

func (s *S3Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidateObjectKey(key); err != nil {
		return nil, err
	}
	result, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return nil, fmt.Errorf("get checkpoint object %q: %w", key, err)
	}
	return result.Body, nil
}

func (s *S3Store) ensureBucket(ctx context.Context, settings S3Config) error {
	if _, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)}); err == nil {
		return nil
	}
	input := &s3.CreateBucketInput{Bucket: aws.String(s.bucket)}
	if settings.Endpoint == "" && settings.Region != "us-east-1" {
		input.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraint(settings.Region),
		}
	}
	if _, err := s.client.CreateBucket(ctx, input); err != nil {
		// Another node may have won a concurrent create. A successful head is
		// authoritative and avoids coupling correctness to provider error codes.
		if _, headErr := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)}); headErr == nil {
			return nil
		}
		return fmt.Errorf("create checkpoint bucket %q: %w", s.bucket, err)
	}
	return nil
}

func loadStaticCredentials(directory string) (string, string, bool, error) {
	if directory == "" {
		return "", "", false, nil
	}
	access, accessErr := readCredential(filepath.Join(directory, "checkpoint-access-key"))
	secret, secretErr := readCredential(filepath.Join(directory, "checkpoint-secret-key"))
	if os.IsNotExist(accessErr) && os.IsNotExist(secretErr) {
		return "", "", false, nil
	}
	if accessErr != nil || secretErr != nil {
		return "", "", false, fmt.Errorf("checkpoint static credentials must provide both access and secret key")
	}
	return access, secret, true, nil
}

func readCredential(name string) (string, error) {
	contents, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(contents), "\n"), "\r")
	if value == "" || strings.ContainsAny(value, "\r\n\x00") {
		return "", fmt.Errorf("credential is empty or contains a line break")
	}
	return value, nil
}
