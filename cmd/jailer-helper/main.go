// ampule-jailer-helper is the deliberately narrow privilege boundary between
// the unprivileged node agent and Firecracker's root-requiring jailer setup.
// It accepts opaque IDs only; all filesystem and executable paths are fixed.
package main

import (
	"fmt"
	"os"
	"regexp"
)

var (
	jailIDPattern    = regexp.MustCompile(`^ampule-[a-f0-9]{32}$`)
	attemptIDPattern = regexp.MustCompile(`^att_[a-f0-9]{32}$`)
	sessionIDPattern = regexp.MustCompile(`^ses_[a-f0-9]{32}$`)
)

func main() {
	if os.Geteuid() != 0 {
		fatalf("must run as root through the dedicated sudoers rule")
	}
	if len(os.Args) < 2 {
		fatalf("usage: ampule-jailer-helper reconcile | run <jail-id> <attempt-id> <session-id> | stop|cleanup <jail-id>")
	}
	var err error
	switch os.Args[1] {
	case "reconcile":
		if len(os.Args) != 2 {
			fatalf("reconcile accepts no arguments")
		}
		err = reconcileJails()
	case "run":
		if len(os.Args) != 5 || !validRunIDs(os.Args[2], os.Args[3], os.Args[4]) {
			fatalf("invalid jailed Firecracker identity")
		}
		err = runJailer(os.Args[2], os.Args[3], os.Args[4])
	case "cleanup":
		if len(os.Args) != 3 || !validJailID(os.Args[2]) {
			fatalf("invalid jail cleanup identity")
		}
		err = cleanupJail(os.Args[2])
	case "stop":
		if len(os.Args) != 3 || !validJailID(os.Args[2]) {
			fatalf("invalid jail stop identity")
		}
		err = stopJail(os.Args[2])
	default:
		fatalf("unsupported operation %q", os.Args[1])
	}
	if err != nil {
		fatalf("%s failed: %v", os.Args[1], err)
	}
}

func validJailID(value string) bool {
	return jailIDPattern.MatchString(value)
}

func validRunIDs(jailID, attemptID, sessionID string) bool {
	return validJailID(jailID) && attemptIDPattern.MatchString(attemptID) && sessionIDPattern.MatchString(sessionID)
}

func fatalf(format string, arguments ...any) {
	_, _ = fmt.Fprintf(os.Stderr, "ampule-jailer-helper: "+format+"\n", arguments...)
	os.Exit(1)
}
