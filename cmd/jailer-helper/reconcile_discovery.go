package main

import (
	"fmt"
	"os"
	"sort"
)

func discoverJailIDs(roots ...string) ([]string, error) {
	seen := make(map[string]struct{})
	for _, root := range roots {
		info, err := os.Lstat(root)
		if err != nil {
			return nil, fmt.Errorf("inspect jail root %s: %w", root, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("jail root %s is not a real directory", root)
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			return nil, fmt.Errorf("enumerate jail root %s: %w", root, err)
		}
		for _, entry := range entries {
			entryInfo, err := entry.Info()
			if err != nil {
				return nil, fmt.Errorf("inspect jail-root entry %s: %w", entry.Name(), err)
			}
			if !entryInfo.IsDir() {
				continue
			}
			if entryInfo.Mode()&os.ModeSymlink != 0 || !validJailID(entry.Name()) {
				return nil, fmt.Errorf("unexpected directory %q below jail root %s", entry.Name(), root)
			}
			seen[entry.Name()] = struct{}{}
		}
	}
	ids := make([]string, 0, len(seen))
	for jailID := range seen {
		ids = append(ids, jailID)
	}
	sort.Strings(ids)
	return ids, nil
}

type jailOperation func(string) error

func reconcileDiscoveredJails(ids []string, stop, cleanup jailOperation) error {
	for _, jailID := range ids {
		if err := stop(jailID); err != nil {
			return fmt.Errorf("stop stale jail %s: %w", jailID, err)
		}
		if err := cleanup(jailID); err != nil {
			return fmt.Errorf("clean stale jail %s: %w", jailID, err)
		}
	}
	return nil
}
