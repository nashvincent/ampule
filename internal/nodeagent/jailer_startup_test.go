package nodeagent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestStartupReconcilesJailsBeforeRegistrationCanProceed(t *testing.T) {
	config := validTestConfig(t)
	config.FirecrackerLauncher = "jailer"
	config.JailerHelperPath = "/usr/local/libexec/ampule-jailer-helper"
	config.JailerChrootBase = "/srv/ampule/jailer"
	var gotPath string
	var gotArguments []string
	err := reconcileJailerStartup(context.Background(), config, func(_ context.Context, path string, arguments ...string) ([]byte, error) {
		gotPath = path
		gotArguments = append([]string(nil), arguments...)
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != config.JailerHelperPath || !reflect.DeepEqual(gotArguments, []string{"reconcile"}) {
		t.Fatalf("helper invocation = %q %q", gotPath, gotArguments)
	}
}

func TestStartupReconciliationFailsClosed(t *testing.T) {
	config := validTestConfig(t)
	config.FirecrackerLauncher = "jailer"
	config.JailerHelperPath = "/usr/local/libexec/ampule-jailer-helper"
	config.JailerChrootBase = "/srv/ampule/jailer"
	err := reconcileJailerStartup(context.Background(), config, func(context.Context, string, ...string) ([]byte, error) {
		return []byte("jail cgroup remained populated"), errors.New("exit status 1")
	})
	if err == nil || !strings.Contains(err.Error(), "jail cgroup remained populated") {
		t.Fatalf("expected fail-closed reconciliation error, got %v", err)
	}
}

func TestDirectLauncherDoesNotInvokeStartupReconciliation(t *testing.T) {
	config := validTestConfig(t)
	called := false
	err := reconcileJailerStartup(context.Background(), config, func(context.Context, string, ...string) ([]byte, error) {
		called = true
		return nil, nil
	})
	if err != nil || called {
		t.Fatalf("direct launcher reconciliation = (%v, called %t)", err, called)
	}
}
