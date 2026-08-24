package nodeagent

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type jailerHelperRunner func(context.Context, string, ...string) ([]byte, error)

func runJailerHelper(ctx context.Context, helperPath string, arguments ...string) ([]byte, error) {
	commandArguments := append([]string{"--non-interactive", helperPath}, arguments...)
	return exec.CommandContext(ctx, "/usr/bin/sudo", commandArguments...).CombinedOutput()
}

// reconcileJailerStartup proves that no VM from a previous node-agent process
// survives before this incarnation registers as schedulable. Registration must
// fail closed when the privileged boundary cannot kill and remove every stale
// jail; otherwise a replacement process could accept new work while an orphan
// still owns host resources.
func reconcileJailerStartup(ctx context.Context, config Config, runner jailerHelperRunner) error {
	if config.FirecrackerLauncher != "jailer" {
		return nil
	}
	reconcileCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	output, err := runner(reconcileCtx, config.JailerHelperPath, "reconcile")
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("reconcile stale Firecracker jails before registration: %s", detail)
	}
	return nil
}
