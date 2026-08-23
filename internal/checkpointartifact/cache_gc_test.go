package checkpointartifact

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newGCManager(t *testing.T) *Manager {
	t.Helper()
	manager, err := NewManager(FilesystemStore{Root: t.TempDir()}, filepath.Join(t.TempDir(), "cache"), artifactTestProfile(t))
	if err != nil {
		t.Fatal(err)
	}
	manager.diskUsage = func(string) (filesystemUsage, error) {
		return filesystemUsage{totalBytes: 1000, usedBytes: 100}, nil
	}
	manager.now = func() time.Time { return time.Unix(10_000, 0) }
	return manager
}

func writeGCCacheFile(t *testing.T, manager *Manager, relative string, size int64, age time.Duration) string {
	t.Helper()
	path := filepath.Join(manager.cacheDir, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o440); err != nil {
		t.Fatal(err)
	}
	modified := manager.now().Add(-age)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
	return path
}

func gcBlobName(index int) string {
	return fmt.Sprintf("workspace/blobs/sha256/%064x.ext4.gz", index)
}

func TestCacheEntryEvictionScope(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		gcBlobName(1): true,
		"workspace/manifests/sha256/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.json":       true,
		"workspace/blobs/sha256/.download-stale":                                                                 true,
		"workspace/manifests/sha256/.download-stale":                                                             true,
		"tmp/blob-stale.partial":                                                                                 true,
		"workspace/future-format/object":                                                                         false,
		"workspace/blobs/sha256/not-a-digest.ext4.gz":                                                            false,
		"workspace/blobs/sha256/nested/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.ext4.gz": false,
	}
	for relative, want := range tests {
		if got := cacheEntryIsEvictable(relative); got != want {
			t.Errorf("cacheEntryIsEvictable(%q) = %v, want %v", relative, got, want)
		}
	}
}

func TestCacheGCEnforcesAbsoluteCapOldestFirstAndProtectsYoungFiles(t *testing.T) {
	t.Parallel()
	manager := newGCManager(t)
	oldest := writeGCCacheFile(t, manager, gcBlobName(1), 10, 3*time.Hour)
	older := writeGCCacheFile(t, manager, gcBlobName(2), 10, 2*time.Hour)
	young := writeGCCacheFile(t, manager, gcBlobName(3), 10, time.Minute)

	result, err := manager.Prune(GCPolicy{HighWatermarkPercent: 90, LowWatermarkPercent: 70, MaxBytes: 15, MinAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Pressure || result.TargetBytes != 15 || result.DeletedBytes != 20 || result.DeletedFiles != 2 || result.Shortfall {
		t.Fatalf("GC result = %+v", result)
	}
	for _, removed := range []string{oldest, older} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("old cache entry retained: %s", removed)
		}
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("young cache entry was not protected: %v", err)
	}
}

func TestCacheGCReturnsFilesystemToLowWatermark(t *testing.T) {
	t.Parallel()
	manager := newGCManager(t)
	manager.diskUsage = func(string) (filesystemUsage, error) {
		return filesystemUsage{totalBytes: 1000, usedBytes: 900}, nil
	}
	for index := 1; index <= 4; index++ {
		writeGCCacheFile(t, manager, gcBlobName(index), 100, time.Duration(index)*time.Hour)
	}
	result, err := manager.Prune(GCPolicy{HighWatermarkPercent: 80, LowWatermarkPercent: 60, MaxBytes: 1000, MinAge: 0})
	if err != nil {
		t.Fatal(err)
	}
	if result.TargetBytes != 300 || result.DeletedBytes != 300 || result.DeletedFiles != 3 || result.Shortfall {
		t.Fatalf("watermark GC result = %+v", result)
	}
}

func TestCacheGCFailureRetainsArtifacts(t *testing.T) {
	t.Parallel()
	manager := newGCManager(t)
	artifact := writeGCCacheFile(t, manager, gcBlobName(1), 10, time.Hour)
	manager.diskUsage = func(string) (filesystemUsage, error) { return filesystemUsage{}, errors.New("statfs failed") }
	if _, err := manager.Prune(GCPolicy{HighWatermarkPercent: 80, LowWatermarkPercent: 60, MaxBytes: 1, MinAge: 0}); err == nil {
		t.Fatal("filesystem inspection failure was ignored")
	}
	if _, err := os.Stat(artifact); err != nil {
		t.Fatalf("artifact was deleted after incomplete inspection: %v", err)
	}
}

func TestCacheGCRetainsUnknownFilesAndReportsShortfall(t *testing.T) {
	t.Parallel()
	manager := newGCManager(t)
	unknown := writeGCCacheFile(t, manager, "workspace/future-format/object", 20, time.Hour)
	result, err := manager.Prune(GCPolicy{HighWatermarkPercent: 90, LowWatermarkPercent: 70, MaxBytes: 1, MinAge: 0})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Pressure || !result.Shortfall || result.DeletedFiles != 0 {
		t.Fatalf("unknown-format GC result = %+v", result)
	}
	if _, err := os.Stat(unknown); err != nil {
		t.Fatalf("unknown file was deleted: %v", err)
	}
}

func TestCacheGCWaitsForActiveArtifactOperation(t *testing.T) {
	t.Parallel()
	manager := newGCManager(t)
	manager.mu.Lock()
	finished := make(chan struct{})
	go func() {
		_, _ = manager.Prune(GCPolicy{HighWatermarkPercent: 90, LowWatermarkPercent: 70, MaxBytes: 1000, MinAge: 0})
		close(finished)
	}()
	select {
	case <-finished:
		manager.mu.Unlock()
		t.Fatal("cache GC did not wait for the active artifact lock")
	case <-time.After(50 * time.Millisecond):
	}
	manager.mu.Unlock()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("cache GC did not continue after artifact operation completed")
	}
}
