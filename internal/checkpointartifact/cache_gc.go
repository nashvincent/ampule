package checkpointartifact

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type GCPolicy struct {
	HighWatermarkPercent int
	LowWatermarkPercent  int
	MaxBytes             int64
	MinAge               time.Duration
}

func (p GCPolicy) Validate() error {
	if p.HighWatermarkPercent <= 0 || p.HighWatermarkPercent > 100 ||
		p.LowWatermarkPercent < 0 || p.LowWatermarkPercent >= p.HighWatermarkPercent {
		return fmt.Errorf("cache GC watermarks must satisfy 0 <= low < high <= 100")
	}
	if p.MaxBytes <= 0 {
		return fmt.Errorf("cache GC maximum bytes must be positive")
	}
	if p.MinAge < 0 {
		return fmt.Errorf("cache GC minimum age cannot be negative")
	}
	return nil
}

type GCResult struct {
	BeforeBytes  int64
	AfterBytes   int64
	TargetBytes  int64
	DeletedBytes int64
	DeletedFiles int
	Pressure     bool
	Shortfall    bool
}

type filesystemUsage struct {
	totalBytes int64
	usedBytes  int64
}

type cacheCandidate struct {
	path    string
	size    int64
	modTime time.Time
}

func filesystemUsageAt(path string) (filesystemUsage, error) {
	var statistics unix.Statfs_t
	if err := unix.Statfs(path, &statistics); err != nil {
		return filesystemUsage{}, err
	}
	blockSize := int64(statistics.Bsize)
	total := int64(statistics.Blocks) * blockSize
	available := int64(statistics.Bavail) * blockSize
	if total <= 0 || available < 0 || available > total {
		return filesystemUsage{}, fmt.Errorf("invalid filesystem capacity")
	}
	return filesystemUsage{totalBytes: total, usedBytes: total - available}, nil
}

// Prune removes only old immutable cache entries and abandoned partial files.
// The Manager mutex is shared with upload and materialization, so a file in
// active use cannot become an eviction candidate.
func (m *Manager) Prune(policy GCPolicy) (GCResult, error) {
	if err := policy.Validate(); err != nil {
		return GCResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	usage, err := m.diskUsage(m.cacheDir)
	if err != nil {
		return GCResult{}, fmt.Errorf("inspect checkpoint cache filesystem: %w", err)
	}
	candidates, cacheBytes, err := m.scanCache()
	if err != nil {
		return GCResult{}, fmt.Errorf("enumerate checkpoint cache: %w", err)
	}
	result := GCResult{BeforeBytes: cacheBytes, AfterBytes: cacheBytes}
	if usage.totalBytes <= 0 || usage.usedBytes < 0 || usage.usedBytes > usage.totalBytes {
		return result, fmt.Errorf("invalid checkpoint cache filesystem usage")
	}

	filesystemTarget := int64(0)
	if usage.usedBytes*100 >= usage.totalBytes*int64(policy.HighWatermarkPercent) {
		filesystemTarget = usage.usedBytes - usage.totalBytes*int64(policy.LowWatermarkPercent)/100
	}
	cacheTarget := int64(0)
	if cacheBytes > policy.MaxBytes {
		cacheTarget = cacheBytes - policy.MaxBytes
	}
	result.TargetBytes = max(filesystemTarget, cacheTarget)
	result.Pressure = result.TargetBytes > 0
	if !result.Pressure {
		return result, nil
	}

	oldestAllowed := m.now().Add(-policy.MinAge)
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.Before(candidates[j].modTime)
		}
		return candidates[i].path < candidates[j].path
	})
	for _, candidate := range candidates {
		if candidate.modTime.After(oldestAllowed) {
			continue
		}
		if err := os.Remove(candidate.path); err != nil {
			return result, fmt.Errorf("remove checkpoint cache entry: %w", err)
		}
		result.DeletedBytes += candidate.size
		result.DeletedFiles++
		result.AfterBytes = max(0, cacheBytes-result.DeletedBytes)
		if result.DeletedBytes >= result.TargetBytes {
			break
		}
	}
	result.AfterBytes = max(0, cacheBytes-result.DeletedBytes)
	result.Shortfall = result.DeletedBytes < result.TargetBytes
	return result, nil
}

func (m *Manager) scanCache() ([]cacheCandidate, int64, error) {
	var candidates []cacheCandidate
	var total int64
	err := filepath.WalkDir(m.cacheDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		total += info.Size()
		relative, err := filepath.Rel(m.cacheDir, path)
		if err != nil {
			return err
		}
		if cacheEntryIsEvictable(filepath.ToSlash(relative)) {
			candidates = append(candidates, cacheCandidate{path: path, size: info.Size(), modTime: info.ModTime()})
		}
		return nil
	})
	return candidates, total, err
}

func cacheEntryIsEvictable(relative string) bool {
	if strings.HasPrefix(relative, "tmp/") {
		return strings.HasSuffix(relative, ".partial")
	}
	for prefix, suffix := range map[string]string{
		"workspace/blobs/sha256/":     ".ext4.gz",
		"workspace/manifests/sha256/": ".json",
	} {
		if !strings.HasPrefix(relative, prefix) {
			continue
		}
		name := strings.TrimPrefix(relative, prefix)
		if strings.HasPrefix(name, ".download-") && !strings.Contains(name, "/") {
			return true
		}
		if strings.Contains(name, "/") || !strings.HasSuffix(name, suffix) {
			return false
		}
		digest := strings.TrimSuffix(name, suffix)
		decoded, err := hex.DecodeString(digest)
		return err == nil && len(decoded) == 32
	}
	return false
}
