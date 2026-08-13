package checkpointartifact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
)

const (
	SchemaVersion       = 2
	LegacySchemaVersion = 1
	MediaType           = "application/vnd.ampule.workspace-checkpoint.v2+json"
	LegacyMediaType     = "application/vnd.ampule.workspace-checkpoint.v1+json"
)

type Manifest struct {
	SchemaVersion    int                     `json:"schema_version"`
	MediaType        string                  `json:"media_type"`
	Blob             BlobDescriptor          `json:"blob"`
	Workspace        DiskDescriptor          `json:"workspace"`
	ExecutionProfile domain.ExecutionProfile `json:"execution_profile"`
}

type BlobDescriptor struct {
	Digest      string `json:"digest"`
	SizeBytes   int64  `json:"size_bytes"`
	Key         string `json:"key"`
	Compression string `json:"compression"`
}

type DiskDescriptor struct {
	Digest    string `json:"digest"`
	SizeBytes int64  `json:"size_bytes"`
	Format    string `json:"format"`
}

type Restore struct {
	CheckpointID   string `json:"checkpoint_id"`
	ManifestDigest string `json:"manifest_digest"`
	ManifestKey    string `json:"manifest_key"`
}

type Result struct {
	ManifestDigest        string
	ManifestKey           string
	WorkspaceObjectDigest string
	WorkspaceObjectSize   int64
}

func (m Manifest) Validate() error {
	legacy := m.SchemaVersion == LegacySchemaVersion && m.MediaType == LegacyMediaType
	if !legacy && (m.SchemaVersion != SchemaVersion || m.MediaType != MediaType) {
		return fmt.Errorf("unsupported workspace checkpoint manifest")
	}
	if !validDigest(m.Blob.Digest) || m.Blob.SizeBytes <= 0 || m.Blob.Compression != "gzip" {
		return fmt.Errorf("invalid workspace checkpoint blob descriptor")
	}
	if m.Blob.Key != BlobKey(m.Blob.Digest) {
		return fmt.Errorf("workspace checkpoint blob key is not content-addressed")
	}
	if !validDigest(m.Workspace.Digest) || m.Workspace.SizeBytes <= 0 || m.Workspace.Format != "ext4" {
		return fmt.Errorf("invalid workspace checkpoint disk descriptor")
	}
	if !legacy {
		if err := executionprofile.Validate(m.ExecutionProfile); err != nil {
			return fmt.Errorf("invalid checkpoint execution profile: %w", err)
		}
	}
	return nil
}

func (m Manifest) Marshal() ([]byte, string, error) {
	if err := m.Validate(); err != nil {
		return nil, "", err
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return nil, "", err
	}
	return encoded, digestBytes(encoded), nil
}

func BlobKey(digest string) string {
	return "workspace/blobs/sha256/" + strings.TrimPrefix(digest, "sha256:") + ".ext4.gz"
}

func ManifestKey(digest string) string {
	return "workspace/manifests/sha256/" + strings.TrimPrefix(digest, "sha256:") + ".json"
}

func ValidateObjectKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || strings.Contains(key, "\\") || path.Clean(key) != key || strings.HasPrefix(key, "../") {
		return fmt.Errorf("invalid checkpoint object key")
	}
	return nil
}

func validDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}

func digestBytes(value []byte) string {
	digest := sha256.Sum256(value)
	return "sha256:" + hex.EncodeToString(digest[:])
}
