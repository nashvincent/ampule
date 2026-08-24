package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestJailerHelperAcceptsOnlyCanonicalOpaqueIDs(t *testing.T) {
	validJail := "ampule-0123456789abcdef0123456789abcdef"
	validAttempt := "att_0123456789abcdef0123456789abcdef"
	validSession := "ses_fedcba9876543210fedcba9876543210"
	if !validRunIDs(validJail, validAttempt, validSession) {
		t.Fatal("canonical identities were rejected")
	}
	for _, values := range [][3]string{
		{"../../root", validAttempt, validSession},
		{validJail, "att_../../root", validSession},
		{validJail, validAttempt, "ses_test"},
		{validJail + "0", validAttempt, validSession},
	} {
		if validRunIDs(values[0], values[1], values[2]) {
			t.Fatalf("unsafe identities accepted: %q", values)
		}
	}
}

func TestDiscoverJailIDsUnionsAndSortsTrustedDirectories(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	one := "ampule-11111111111111111111111111111111"
	two := "ampule-22222222222222222222222222222222"
	for _, path := range []string{filepath.Join(first, two), filepath.Join(second, one), filepath.Join(second, two)} {
		if err := os.Mkdir(path, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(first, "cgroup.events"), []byte("not a jail"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := discoverJailIDs(first, second)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{one, two}; !reflect.DeepEqual(got, want) {
		t.Fatalf("jail IDs = %q, want %q", got, want)
	}
}

func TestDiscoverJailIDsFailsClosedOnUnexpectedDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "unowned-workload"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := discoverJailIDs(root); err == nil {
		t.Fatal("unexpected directory was ignored")
	}
}

func TestReconcileDiscoveredJailsStopsBeforeCleanupAndFailsClosed(t *testing.T) {
	ids := []string{"ampule-11111111111111111111111111111111", "ampule-22222222222222222222222222222222"}
	var calls []string
	err := reconcileDiscoveredJails(ids, func(id string) error {
		calls = append(calls, "stop:"+id)
		if id == ids[1] {
			return errors.New("still populated")
		}
		return nil
	}, func(id string) error {
		calls = append(calls, "cleanup:"+id)
		return nil
	})
	if err == nil {
		t.Fatal("populated stale jail did not fail reconciliation")
	}
	want := []string{"stop:" + ids[0], "cleanup:" + ids[0], "stop:" + ids[1]}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("reconcile calls = %q, want %q", calls, want)
	}
}
