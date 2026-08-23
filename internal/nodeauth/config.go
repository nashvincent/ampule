package nodeauth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

type keyFile struct {
	ActiveKeyID string            `json:"active_key_id"`
	Keys        map[string]string `json:"keys"`
}

type Config struct {
	SigningKeysPath    string
	CredentialTTL      time.Duration
	LocalBootstrapPath string
	AWSEnrollment      *AWSEnrollment
}

func Load(config Config) (*Service, error) {
	keys, err := loadKeyRing(config.SigningKeysPath)
	if err != nil {
		return nil, fmt.Errorf("load node signing keys: %w", err)
	}
	tokens, err := NewTokens(keys, config.CredentialTTL)
	if err != nil {
		return nil, err
	}
	service := &Service{tokens: tokens, aws: config.AWSEnrollment}
	if config.LocalBootstrapPath != "" {
		secret, err := os.ReadFile(config.LocalBootstrapPath)
		if err != nil {
			return nil, fmt.Errorf("read local node bootstrap credential: %w", err)
		}
		secret = bytes.TrimSuffix(secret, []byte("\n"))
		if len(secret) < 32 {
			return nil, errors.New("local node bootstrap credential must contain at least 32 bytes")
		}
		service.localSecret = append([]byte(nil), secret...)
	}
	if len(service.localSecret) == 0 && service.aws == nil {
		return nil, errors.New("a node enrollment verifier is required")
	}
	return service, nil
}

func loadKeyRing(path string) (*KeyRing, error) {
	if path == "" {
		return nil, errors.New("node signing key path is required")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(contents) > 1<<20 {
		return nil, errors.New("node signing key file exceeds 1 MiB")
	}
	var document keyFile
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("signing key file contains more than one JSON value")
		}
		return nil, err
	}
	keys := make(map[string][]byte, len(document.Keys))
	for id, encoded := range document.Keys {
		key, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("decode signing key %q: %w", id, err)
		}
		keys[id] = key
	}
	return NewKeyRing(document.ActiveKeyID, keys)
}
