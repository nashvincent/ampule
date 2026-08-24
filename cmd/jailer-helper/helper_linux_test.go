//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStopJailWritesCgroupKillAndWaitsForEmptyProof(t *testing.T) {
	root := t.TempDir()
	jailID := "ampule-11111111111111111111111111111111"
	cgroup := filepath.Join(root, jailID)
	if err := os.Mkdir(cgroup, 0o750); err != nil {
		t.Fatal(err)
	}
	for path, contents := range map[string]string{
		"cgroup.events": "populated 1\n",
		"cgroup.kill":   "",
	} {
		if err := os.WriteFile(filepath.Join(cgroup, path), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	updated := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			contents, err := os.ReadFile(filepath.Join(cgroup, "cgroup.kill"))
			if err != nil {
				updated <- err
				return
			}
			if string(contents) == "1\n" {
				updated <- os.WriteFile(filepath.Join(cgroup, "cgroup.events"), []byte("populated 0\n"), 0o600)
				return
			}
			time.Sleep(time.Millisecond)
		}
		updated <- os.ErrDeadlineExceeded
	}()
	if err := stopJailAt(root, jailID); err != nil {
		t.Fatal(err)
	}
	if err := <-updated; err != nil {
		t.Fatal(err)
	}
}
