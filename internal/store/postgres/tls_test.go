package postgres

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateVerifyFullDatabaseURL(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "rds-ca.pem")
	if err := os.WriteFile(caPath, []byte("test CA"), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := "postgres://ampule:secret@database.example.internal:5432/ampule?sslmode=verify-full&sslrootcert=" + caPath
	if err := ValidateVerifyFullDatabaseURL(valid, caPath); err != nil {
		t.Fatalf("valid URL rejected: %v", err)
	}

	tests := map[string]string{
		"disabled TLS":       strings.Replace(valid, "verify-full", "disable", 1),
		"weaker TLS":         strings.Replace(valid, "verify-full", "require", 1),
		"wrong CA":           strings.Replace(valid, caPath, "/tmp/untrusted.pem", 1),
		"duplicate mode":     valid + "&sslmode=verify-full",
		"missing hostname":   "postgres:///ampule?sslmode=verify-full&sslrootcert=" + caPath,
		"non-PostgreSQL URL": "https://database.example.internal/ampule?sslmode=verify-full&sslrootcert=" + caPath,
	}
	for name, databaseURL := range tests {
		t.Run(name, func(t *testing.T) {
			if err := ValidateVerifyFullDatabaseURL(databaseURL, caPath); err == nil {
				t.Fatal("unsafe database URL was accepted")
			}
		})
	}
}

func TestValidateVerifyFullDatabaseURLRequiresReadableCA(t *testing.T) {
	caPath := filepath.Join(t.TempDir(), "missing.pem")
	databaseURL := "postgres://ampule:secret@database.example.internal/ampule?sslmode=verify-full&sslrootcert=" + caPath
	if err := ValidateVerifyFullDatabaseURL(databaseURL, caPath); err == nil {
		t.Fatal("missing CA was accepted")
	}
}
