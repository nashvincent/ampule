package nodeauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

const (
	tokenVersion  = "amp1"
	tokenAudience = "ampule-node-api"
	tokenIssuer   = "ampule-control-plane"
)

var (
	ErrInvalidCredential = errors.New("invalid node credential")
	ErrExpiredCredential = errors.New("node credential expired")
)

type Identity struct {
	NodeID        string
	Pool          string
	IncarnationID string
}

func (i Identity) Validate() error {
	for name, value := range map[string]string{
		"node ID": i.NodeID, "pool": i.Pool, "incarnation ID": i.IncarnationID,
	} {
		if strings.TrimSpace(value) == "" || len(value) > 128 || strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("invalid %s", name)
		}
	}
	return nil
}

type KeyRing struct {
	active string
	keys   map[string][]byte
}

func NewKeyRing(active string, keys map[string][]byte) (*KeyRing, error) {
	if active == "" || len(active) > 64 || strings.ContainsAny(active, ".\r\n") {
		return nil, errors.New("invalid active signing key ID")
	}
	cloned := make(map[string][]byte, len(keys))
	for id, key := range keys {
		if id == "" || len(id) > 64 || strings.ContainsAny(id, ".\r\n") {
			return nil, errors.New("invalid signing key ID")
		}
		if len(key) < 32 {
			return nil, fmt.Errorf("signing key %q must contain at least 32 bytes", id)
		}
		cloned[id] = append([]byte(nil), key...)
	}
	if _, ok := cloned[active]; !ok {
		return nil, errors.New("active signing key is absent")
	}
	return &KeyRing{active: active, keys: cloned}, nil
}

type claims struct {
	Issuer        string `json:"iss"`
	Audience      string `json:"aud"`
	NodeID        string `json:"sub"`
	Pool          string `json:"pool"`
	IncarnationID string `json:"inc"`
	Protocol      string `json:"proto"`
	IssuedAt      int64  `json:"iat"`
	ExpiresAt     int64  `json:"exp"`
}

type Tokens struct {
	keys *KeyRing
	ttl  time.Duration
	now  func() time.Time
	skew time.Duration
}

func NewTokens(keys *KeyRing, ttl time.Duration) (*Tokens, error) {
	if keys == nil {
		return nil, errors.New("signing key ring is required")
	}
	if ttl < time.Minute || ttl > 24*time.Hour {
		return nil, errors.New("node credential TTL must be between one minute and 24 hours")
	}
	return &Tokens{keys: keys, ttl: ttl, now: time.Now, skew: 30 * time.Second}, nil
}

func (t *Tokens) Issue(identity Identity) (string, time.Time, error) {
	if err := identity.Validate(); err != nil {
		return "", time.Time{}, err
	}
	now := t.now().UTC()
	expires := now.Add(t.ttl)
	payload, err := json.Marshal(claims{
		Issuer: tokenIssuer, Audience: tokenAudience, NodeID: identity.NodeID,
		Pool: identity.Pool, IncarnationID: identity.IncarnationID,
		Protocol: nodev1.Version,
		IssuedAt: now.Unix(), ExpiresAt: expires.Unix(),
	})
	if err != nil {
		return "", time.Time{}, err
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(payload)
	unsigned := tokenVersion + "." + t.keys.active + "." + encodedPayload
	signature := sign(t.keys.keys[t.keys.active], unsigned)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(signature), expires, nil
}

func (t *Tokens) Verify(token string) (Identity, error) {
	if len(token) == 0 || len(token) > 4096 {
		return Identity{}, ErrInvalidCredential
	}
	parts := strings.Split(token, ".")
	if len(parts) != 4 || parts[0] != tokenVersion {
		return Identity{}, ErrInvalidCredential
	}
	key, ok := t.keys.keys[parts[1]]
	if !ok {
		return Identity{}, ErrInvalidCredential
	}
	provided, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || len(provided) != sha256.Size || !hmac.Equal(provided, sign(key, strings.Join(parts[:3], "."))) {
		return Identity{}, ErrInvalidCredential
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Identity{}, ErrInvalidCredential
	}
	var value claims
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return Identity{}, ErrInvalidCredential
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Identity{}, ErrInvalidCredential
	}
	if value.Issuer != tokenIssuer || value.Audience != tokenAudience || value.Protocol != nodev1.Version ||
		value.IssuedAt <= 0 || value.ExpiresAt <= value.IssuedAt || value.ExpiresAt-value.IssuedAt > int64(t.ttl/time.Second)+1 {
		return Identity{}, ErrInvalidCredential
	}
	now := t.now().UTC()
	if now.Add(t.skew).Before(time.Unix(value.IssuedAt, 0)) {
		return Identity{}, ErrInvalidCredential
	}
	if !now.Before(time.Unix(value.ExpiresAt, 0)) {
		return Identity{}, ErrExpiredCredential
	}
	identity := Identity{NodeID: value.NodeID, Pool: value.Pool, IncarnationID: value.IncarnationID}
	if err := identity.Validate(); err != nil {
		return Identity{}, ErrInvalidCredential
	}
	return identity, nil
}

func sign(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}
