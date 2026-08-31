package postgres

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// ValidateVerifyFullDatabaseURL enforces the production PostgreSQL transport
// contract before any connection attempt. The caller supplies the trusted CA
// path mounted into the process; credentials from the URL are never included
// in returned errors.
func ValidateVerifyFullDatabaseURL(databaseURL, expectedRootCert string) error {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return fmt.Errorf("DATABASE_URL must be a PostgreSQL URL")
	}
	if parsed.Hostname() == "" {
		return fmt.Errorf("DATABASE_URL must include a database hostname")
	}
	query := parsed.Query()
	if values := query["sslmode"]; len(values) != 1 || values[0] != "verify-full" {
		return fmt.Errorf("DATABASE_URL must set sslmode=verify-full exactly once")
	}
	if expectedRootCert == "" || !filepath.IsAbs(expectedRootCert) {
		return fmt.Errorf("database CA path must be absolute")
	}
	if values := query["sslrootcert"]; len(values) != 1 || filepath.Clean(values[0]) != filepath.Clean(expectedRootCert) {
		return fmt.Errorf("DATABASE_URL must set sslrootcert to the configured database CA path exactly once")
	}
	info, err := os.Stat(expectedRootCert)
	if err != nil {
		return fmt.Errorf("database CA is unavailable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("database CA must be a non-empty regular file")
	}
	return nil
}
