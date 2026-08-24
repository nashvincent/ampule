package main

import "testing"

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
