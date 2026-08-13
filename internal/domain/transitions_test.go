package domain

import "testing"

func TestSessionTransitions(t *testing.T) {
	tests := []struct {
		name string
		from SessionState
		to   SessionState
		want bool
	}{
		{"new session becomes active", SessionCreating, SessionActive, true},
		{"paused session resumes", SessionPaused, SessionActive, true},
		{"closed session cannot resume", SessionClosed, SessionActive, false},
		{"state write is not a transition", SessionActive, SessionActive, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SessionTransitionAllowed(tt.from, tt.to); got != tt.want {
				t.Fatalf("SessionTransitionAllowed(%q, %q) = %v, want %v", tt.from, tt.to, got, tt.want)
			}
		})
	}
}

func TestRequestCannotCompleteBeforeRunning(t *testing.T) {
	if RequestTransitionAllowed(RequestAccepted, RequestCompleted) {
		t.Fatal("accepted request must not jump directly to completed")
	}
}

func TestLostAttemptIsTerminal(t *testing.T) {
	if AttemptTransitionAllowed(AttemptLost, AttemptRunning) {
		t.Fatal("a lost attempt must be replaced, not resurrected")
	}
}
