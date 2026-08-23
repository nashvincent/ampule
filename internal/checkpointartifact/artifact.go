package checkpointartifact

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
)

const (
	maxManifestBytes  = 64 << 10
	maxWorkspaceBytes = int64(1) << 40
)

type Manager struct {
	store     Store
	cacheDir  string
	mu        sync.Mutex
	profile   domain.ExecutionProfile
	diskUsage func(string) (filesystemUsage, error)
	now       func() time.Time
	observer  Observer
}

type Observer interface {
	ObserveCheckpointOperation(operation, outcome string, duration time.Duration)
	ObserveCheckpointCacheAccess(artifact, outcome string)
}

func NewManager(store Store, cacheDir string, profile domain.ExecutionProfile) (*Manager, error) {
	if store == nil || !filepath.IsAbs(cacheDir) {
		return nil, fmt.Errorf("checkpoint store and absolute cache directory are required")
	}
	if err := os.MkdirAll(filepath.Join(cacheDir, "tmp"), 0o750); err != nil {
		return nil, err
	}
	if err := executionprofile.Validate(profile); err != nil {
		return nil, fmt.Errorf("checkpoint execution profile: %w", err)
	}
	return &Manager{
		store: store, cacheDir: cacheDir, profile: profile,
		diskUsage: filesystemUsageAt, now: time.Now,
	}, nil
}

func (m *Manager) SetObserver(observer Observer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observer = observer
}

// CreateAndUpload seals a full ext4 disk. The gzip header is fixed so the same
// bytes produce the same blob and manifest digests. The manifest is uploaded
// last; callers may publish the returned result only after this returns.
func (m *Manager) CreateAndUpload(ctx context.Context, workspacePath string) (result Result, err error) {
	started := time.Now()
	defer func() { m.observeOperation("upload", err, time.Since(started)) }()
	m.mu.Lock()
	defer m.mu.Unlock()

	source, err := os.Open(workspacePath)
	if err != nil {
		return Result{}, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return Result{}, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxWorkspaceBytes {
		return Result{}, fmt.Errorf("workspace must be a non-empty regular disk image")
	}
	if err := source.Sync(); err != nil {
		return Result{}, err
	}

	temporary, err := os.CreateTemp(filepath.Join(m.cacheDir, "tmp"), "blob-*.partial")
	if err != nil {
		return Result{}, err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	compressedHash := sha256.New()
	counter := &countingWriter{writer: io.MultiWriter(temporary, compressedHash)}
	compressor, err := gzip.NewWriterLevel(counter, gzip.BestSpeed)
	if err != nil {
		temporary.Close()
		return Result{}, err
	}
	compressor.Header.ModTime = time.Unix(0, 0).UTC()
	compressor.Header.OS = 255
	uncompressedHash := sha256.New()
	uncompressedSize, copyErr := io.Copy(compressor, io.TeeReader(&contextReader{ctx: ctx, reader: source}, uncompressedHash))
	closeErr := compressor.Close()
	if copyErr != nil || closeErr != nil {
		temporary.Close()
		return Result{}, fmt.Errorf("compress workspace: %w", firstError(copyErr, closeErr))
	}
	if uncompressedSize != info.Size() {
		temporary.Close()
		return Result{}, fmt.Errorf("workspace changed while checkpointing")
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return Result{}, err
	}
	if err := temporary.Close(); err != nil {
		return Result{}, err
	}

	blobDigest := digestFromHash(compressedHash.Sum(nil))
	blobKey := BlobKey(blobDigest)
	blobCache := m.cachePath(blobKey)
	if err := m.installCacheFile(temporaryPath, blobCache, blobDigest, counter.count); err != nil {
		return Result{}, err
	}
	manifest := Manifest{
		SchemaVersion: SchemaVersion,
		MediaType:     MediaType,
		Blob: BlobDescriptor{
			Digest: blobDigest, SizeBytes: counter.count, Key: blobKey, Compression: "gzip",
		},
		Workspace: DiskDescriptor{
			Digest: digestFromHash(uncompressedHash.Sum(nil)), SizeBytes: uncompressedSize, Format: "ext4",
		},
		ExecutionProfile: m.profile,
	}
	manifestBytes, manifestDigest, err := manifest.Marshal()
	if err != nil {
		return Result{}, err
	}
	manifestKey := ManifestKey(manifestDigest)
	manifestCache := m.cachePath(manifestKey)
	if err := m.installBytes(manifestCache, manifestBytes, manifestDigest); err != nil {
		return Result{}, err
	}
	if err := m.uploadFile(ctx, blobKey, blobCache, counter.count, blobDigest); err != nil {
		return Result{}, fmt.Errorf("upload workspace blob: %w", err)
	}
	if err := m.uploadFile(ctx, manifestKey, manifestCache, int64(len(manifestBytes)), manifestDigest); err != nil {
		return Result{}, fmt.Errorf("upload workspace manifest: %w", err)
	}
	return Result{
		ManifestDigest: manifestDigest, ManifestKey: manifestKey,
		WorkspaceObjectDigest: blobDigest, WorkspaceObjectSize: counter.count,
	}, nil
}

// Materialize verifies the manifest, compressed blob, and uncompressed ext4
// digest before atomically replacing destination with a writable private copy.
func (m *Manager) Materialize(ctx context.Context, restore Restore, destination string) (err error) {
	started := time.Now()
	defer func() { m.observeOperation("restore", err, time.Since(started)) }()
	m.mu.Lock()
	defer m.mu.Unlock()
	if restore.CheckpointID == "" || !validDigest(restore.ManifestDigest) || ValidateObjectKey(restore.ManifestKey) != nil || restore.ManifestKey != ManifestKey(restore.ManifestDigest) {
		return fmt.Errorf("invalid workspace restore descriptor")
	}
	manifestPath, err := m.ensureCached(ctx, restore.ManifestKey, restore.ManifestDigest, -1, maxManifestBytes)
	if err != nil {
		return fmt.Errorf("cache workspace manifest: %w", err)
	}
	encoded, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	var manifest Manifest
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return fmt.Errorf("decode workspace manifest: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("workspace manifest has trailing data")
	}
	if err := manifest.Validate(); err != nil {
		return err
	}
	if manifest.SchemaVersion != LegacySchemaVersion && !executionprofile.Equal(manifest.ExecutionProfile, m.profile) {
		return fmt.Errorf("checkpoint execution profile %s@%s is not supported by this node", manifest.ExecutionProfile.ID, manifest.ExecutionProfile.Revision)
	}
	if manifest.Workspace.SizeBytes > maxWorkspaceBytes {
		return fmt.Errorf("workspace checkpoint exceeds materialization limit")
	}
	blobPath, err := m.ensureCached(ctx, manifest.Blob.Key, manifest.Blob.Digest, manifest.Blob.SizeBytes, manifest.Blob.SizeBytes)
	if err != nil {
		return fmt.Errorf("cache workspace blob: %w", err)
	}
	return materializeGzip(blobPath, destination, manifest.Workspace)
}

func (m *Manager) ensureCached(ctx context.Context, key, digest string, expectedSize, maxSize int64) (cachedPath string, err error) {
	artifact := cacheArtifactKind(key)
	outcome := "miss"
	defer func() {
		if err != nil {
			outcome = "error"
		}
		m.observeCacheAccess(artifact, outcome)
	}()
	destination := m.cachePath(key)
	if info, err := os.Stat(destination); err == nil {
		if (expectedSize < 0 || info.Size() == expectedSize) && info.Size() <= maxSize && verifyFile(destination, digest, info.Size()) == nil {
			outcome = "hit"
			return destination, nil
		}
		outcome = "repair"
		if err := os.Remove(destination); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	reader, err := m.store.Get(ctx, key)
	if err != nil {
		return "", err
	}
	defer reader.Close()
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return "", err
	}
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".download-*")
	if err != nil {
		return "", err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(temporary, hasher), io.LimitReader(&contextReader{ctx: ctx, reader: reader}, maxSize+1))
	if copyErr != nil {
		temporary.Close()
		return "", copyErr
	}
	if written > maxSize || (expectedSize >= 0 && written != expectedSize) || digestFromHash(hasher.Sum(nil)) != digest {
		temporary.Close()
		return "", fmt.Errorf("downloaded checkpoint object failed size or digest verification")
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return "", err
	}
	if err := temporary.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(temporaryPath, 0o440); err != nil {
		return "", err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return "", err
	}
	if err := syncDirectory(filepath.Dir(destination)); err != nil {
		return "", err
	}
	return destination, nil
}

func cacheArtifactKind(key string) string {
	switch {
	case strings.HasPrefix(key, "workspace/manifests/"):
		return "manifest"
	case strings.HasPrefix(key, "workspace/blobs/"):
		return "blob"
	default:
		return "other"
	}
}

func (m *Manager) observeOperation(operation string, err error, duration time.Duration) {
	if m.observer == nil {
		return
	}
	outcome := "success"
	if err != nil {
		outcome = "error"
	}
	m.observer.ObserveCheckpointOperation(operation, outcome, duration)
}

func (m *Manager) observeCacheAccess(artifact, outcome string) {
	if m.observer != nil {
		m.observer.ObserveCheckpointCacheAccess(artifact, outcome)
	}
}

func materializeGzip(blobPath, destination string, disk DiskDescriptor) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return err
	}
	source, err := os.Open(blobPath)
	if err != nil {
		return err
	}
	defer source.Close()
	decompressor, err := gzip.NewReader(source)
	if err != nil {
		return err
	}
	defer decompressor.Close()
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".workspace-*.partial")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(temporary, hasher), io.LimitReader(decompressor, disk.SizeBytes+1))
	if copyErr != nil {
		temporary.Close()
		return copyErr
	}
	if written != disk.SizeBytes || digestFromHash(hasher.Sum(nil)) != disk.Digest {
		temporary.Close()
		return fmt.Errorf("materialized workspace failed size or digest verification")
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporaryPath, 0o640); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}

func (m *Manager) cachePath(key string) string {
	return filepath.Join(m.cacheDir, filepath.FromSlash(key))
}

func (m *Manager) installCacheFile(source, destination, digest string, size int64) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return err
	}
	if err := os.Chmod(source, 0o440); err != nil {
		return err
	}
	if err := os.Rename(source, destination); err != nil {
		if verifyFile(destination, digest, size) == nil {
			return nil
		}
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}

func (m *Manager) installBytes(destination string, value []byte, digest string) error {
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return err
	}
	if verifyFile(destination, digest, int64(len(value))) == nil {
		return nil
	}
	temporary, err := os.CreateTemp(filepath.Join(m.cacheDir, "tmp"), "manifest-*.partial")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if _, err := temporary.Write(value); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return m.installCacheFile(name, destination, digest, int64(len(value)))
}

func (m *Manager) uploadFile(ctx context.Context, key, name string, size int64, digest string) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	return m.store.Put(ctx, key, file, size, digest)
}

type countingWriter struct {
	writer io.Writer
	count  int64
}

func (w *countingWriter) Write(value []byte) (int, error) {
	written, err := w.writer.Write(value)
	w.count += int64(written)
	return written, err
}

func firstError(first, second error) error {
	if first != nil {
		return first
	}
	return second
}
