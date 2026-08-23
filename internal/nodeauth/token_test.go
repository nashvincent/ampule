package nodeauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTokenBindsNodePoolAndIncarnation(t *testing.T) {
	tokens := testTokens(t, "current", map[string][]byte{"current": []byte(strings.Repeat("a", 32))})
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	tokens.now = func() time.Time { return now }
	want := Identity{NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a"}
	credential, expires, err := tokens.Issue(want)
	if err != nil {
		t.Fatal(err)
	}
	if expires != now.Add(5*time.Minute) {
		t.Fatalf("expires = %s", expires)
	}
	got, err := tokens.Verify(credential)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("identity = %#v, want %#v", got, want)
	}
}

func TestTokenRejectsTamperExpiryAndUnknownKey(t *testing.T) {
	tokens := testTokens(t, "current", map[string][]byte{"current": []byte(strings.Repeat("a", 32))})
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	tokens.now = func() time.Time { return now }
	credential, _, err := tokens.Issue(Identity{NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a"})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(credential, ".")
	parts[2] = base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"attacker"}`))
	if _, err := tokens.Verify(strings.Join(parts, ".")); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("tampered error = %v", err)
	}
	parts = strings.Split(credential, ".")
	parts[1] = "unknown"
	if _, err := tokens.Verify(strings.Join(parts, ".")); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("unknown key error = %v", err)
	}
	tokens.now = func() time.Time { return now.Add(5 * time.Minute) }
	if _, err := tokens.Verify(credential); !errors.Is(err, ErrExpiredCredential) {
		t.Fatalf("expired error = %v", err)
	}
}

func TestSigningKeyRotation(t *testing.T) {
	oldKey := []byte(strings.Repeat("o", 32))
	newKey := []byte(strings.Repeat("n", 32))
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	oldTokens := testTokens(t, "old", map[string][]byte{"old": oldKey})
	oldTokens.now = func() time.Time { return now }
	oldCredential, _, err := oldTokens.Issue(Identity{NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a"})
	if err != nil {
		t.Fatal(err)
	}

	rotating := testTokens(t, "new", map[string][]byte{"old": oldKey, "new": newKey})
	rotating.now = func() time.Time { return now }
	if _, err := rotating.Verify(oldCredential); err != nil {
		t.Fatalf("previous key was not accepted during rotation: %v", err)
	}
	newCredential, _, err := rotating.Issue(Identity{NodeID: "node-a", Pool: "pool-a", IncarnationID: "ninc-a"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(newCredential, "amp1.new.") {
		t.Fatalf("new credential was not signed by active key: %q", newCredential[:min(len(newCredential), 32)])
	}

	retired := testTokens(t, "new", map[string][]byte{"new": newKey})
	retired.now = func() time.Time { return now }
	if _, err := retired.Verify(oldCredential); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("retired key error = %v", err)
	}
}

func TestTokenRejectsValidlySignedInvalidClaims(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	tokens := testTokens(t, "current", map[string][]byte{"current": key})
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	tokens.now = func() time.Time { return now }
	valid := claims{
		Issuer: tokenIssuer, Audience: tokenAudience, NodeID: "node-a", Pool: "pool-a",
		IncarnationID: "ninc-a", Protocol: "1", IssuedAt: now.Unix(), ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}
	tests := map[string]func(*claims){
		"issuer":   func(value *claims) { value.Issuer = "attacker" },
		"audience": func(value *claims) { value.Audience = "other" },
		"protocol": func(value *claims) { value.Protocol = "2" },
		"future": func(value *claims) {
			value.IssuedAt = now.Add(time.Minute).Unix()
			value.ExpiresAt = now.Add(6 * time.Minute).Unix()
		},
		"lifetime": func(value *claims) { value.ExpiresAt = now.Add(time.Hour).Unix() },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			value := valid
			mutate(&value)
			if _, err := tokens.Verify(signTestClaims(t, key, value, "")); !errors.Is(err, ErrInvalidCredential) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if _, err := tokens.Verify(signTestClaims(t, key, valid, `{}`)); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("trailing JSON error = %v", err)
	}
	if _, err := tokens.Verify(strings.Repeat("x", 4097)); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("oversize error = %v", err)
	}
}

func signTestClaims(t *testing.T, key []byte, value claims, suffix string) string {
	t.Helper()
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	payload = append(payload, suffix...)
	unsigned := tokenVersion + ".current." + base64.RawURLEncoding.EncodeToString(payload)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sign(key, unsigned))
}

func testTokens(t *testing.T, active string, keys map[string][]byte) *Tokens {
	t.Helper()
	ring, err := NewKeyRing(active, keys)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := NewTokens(ring, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}
