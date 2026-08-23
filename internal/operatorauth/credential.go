// Package operatorauth authenticates the small, operator-only capacity API.
package operatorauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	scheme             = "Ampule-Operator "
	minimumSecretBytes = 32
	maximumSecretBytes = 4096
)

var ErrUnauthorized = errors.New("operator authentication failed")

// Credential retains only a digest of the file-loaded bearer secret.
type Credential struct {
	path   string
	digest [sha256.Size]byte
}

func Load(path string) (*Credential, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("operator credential path is required")
	}
	digest, err := digestFile(path)
	if err != nil {
		return nil, err
	}
	return &Credential{path: path, digest: digest}, nil
}

// Authenticate accepts exactly the value of one Authorization header.
func (c *Credential) Authenticate(authorization string) error {
	if c == nil || !strings.HasPrefix(authorization, scheme) {
		return ErrUnauthorized
	}
	want := c.digest
	if c.path != "" {
		current, err := digestFile(c.path)
		if err != nil {
			return ErrUnauthorized
		}
		want = current
	}
	secret := strings.TrimPrefix(authorization, scheme)
	if secret == "" || strings.TrimSpace(secret) != secret {
		return ErrUnauthorized
	}
	digest := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare(want[:], digest[:]) != 1 {
		return ErrUnauthorized
	}
	return nil
}

func digestFile(path string) ([sha256.Size]byte, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return [sha256.Size]byte{}, fmt.Errorf("read operator credential: %w", err)
	}
	secret := strings.TrimSpace(string(contents))
	if len(secret) < minimumSecretBytes || len(secret) > maximumSecretBytes || strings.ContainsAny(secret, "\r\n\x00") {
		return [sha256.Size]byte{}, fmt.Errorf("operator credential must contain %d-%d bytes on one line", minimumSecretBytes, maximumSecretBytes)
	}
	return sha256.Sum256([]byte(secret)), nil
}
