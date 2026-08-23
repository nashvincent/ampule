package operatorauth

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCredentialLoadsFromFileAndAuthenticatesExactScheme(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential")
	secret := "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	credential, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := credential.Authenticate("Ampule-Operator " + secret); err != nil {
		t.Fatal(err)
	}
	for _, authorization := range []string{"", "Bearer " + secret, "Ampule-Operator wrong", "Ampule-Operator " + secret + " "} {
		if err := credential.Authenticate(authorization); err == nil {
			t.Fatalf("accepted %q", authorization)
		}
	}
}

func TestCredentialRejectsWeakOrMultilineFile(t *testing.T) {
	for name, value := range map[string]string{
		"short":     "too-short",
		"multiline": "0123456789abcdef0123456789abcdef\nsecond-line",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "credential")
			if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("invalid credential was loaded")
			}
		})
	}
}

func TestCredentialReloadsRotatedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential")
	first := "0123456789abcdef0123456789abcdef"
	second := "fedcba9876543210fedcba9876543210"
	if err := os.WriteFile(path, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	credential, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := credential.Authenticate("Ampule-Operator " + second); err != nil {
		t.Fatal("rotated credential was not accepted")
	}
	if err := credential.Authenticate("Ampule-Operator " + first); err == nil {
		t.Fatal("old credential remained valid after rotation")
	}
}
