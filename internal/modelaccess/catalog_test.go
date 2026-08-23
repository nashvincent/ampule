package modelaccess

import (
	"strings"
	"testing"
)

func TestResolveReturnsSafeStableBinding(t *testing.T) {
	catalog, err := New(Config{
		DefaultRoutes: map[string]string{"claude-code": "corp-claude"},
		Routes: []Route{{
			ID: "corp-claude", Protocol: "anthropic-messages", LocalPath: "/claude", UpstreamURL: "https://models.example.test",
			Authentication:      Authentication{Type: "static-header", CredentialRef: "vault:claude", Header: "Authorization", Scheme: "Bearer"},
			CompatibleHarnesses: []string{"claude-code"}, DefaultModel: "claude-sonnet",
			AllowedModels: []string{"claude-sonnet", "claude-haiku"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := catalog.Resolve("claude-code", "")
	if err != nil {
		t.Fatal(err)
	}
	if binding.RouteID != "corp-claude" || binding.Protocol != "anthropic-messages" || binding.DefaultModel != "claude-sonnet" {
		t.Fatalf("binding = %#v", binding)
	}
	if binding.Revision == "" || len(binding.AllowedModels) != 2 {
		t.Fatalf("incomplete binding = %#v", binding)
	}
}

func TestResolveRejectsUnsafeOrIncompatibleBindings(t *testing.T) {
	catalog, err := New(Config{
		Routes: []Route{{
			ID: "claude", Protocol: "anthropic-messages", LocalPath: "/claude", UpstreamURL: "https://models.example.test",
			Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
			DefaultModel: "claude-sonnet", AllowedModels: []string{"claude-sonnet"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct{ harness, route string }{
		"raw process":  {"raw-process", "claude"},
		"incompatible": {"pi", "claude"},
		"unknown":      {"claude-code", "missing"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := catalog.Resolve(test.harness, test.route); err == nil {
				t.Fatal("binding was accepted")
			}
		})
	}
}

func TestNewRejectsDefaultOutsideAllowlist(t *testing.T) {
	_, err := New(Config{Routes: []Route{{
		ID: "broken", Protocol: "anthropic-messages", LocalPath: "/broken", UpstreamURL: "https://models.example.test",
		Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
		DefaultModel: "forbidden", AllowedModels: []string{"allowed"},
	}}})
	if err == nil {
		t.Fatal("invalid route was accepted")
	}
}

func TestNewRejectsDuplicateLocalPaths(t *testing.T) {
	base := Route{
		Protocol: "anthropic-messages", LocalPath: "/shared", UpstreamURL: "https://models.example.test",
		Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
		DefaultModel: "claude-sonnet", AllowedModels: []string{"claude-sonnet"},
	}
	first, second := base, base
	first.ID, second.ID = "first", "second"
	if _, err := New(Config{Routes: []Route{first, second}}); err == nil {
		t.Fatal("duplicate local path was accepted")
	}
}

func TestResolveRejectsProtocolTheHarnessCannotSpeak(t *testing.T) {
	catalog, err := New(Config{Routes: []Route{{
		ID: "wrong-wire", Protocol: "openai-chat-completions", LocalPath: "/wrong-wire", UpstreamURL: "https://models.example.test",
		Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
		DefaultModel: "some-model", AllowedModels: []string{"some-model"},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Resolve("claude-code", "wrong-wire"); err == nil {
		t.Fatal("Claude Code was allowed to bind an OpenAI protocol route")
	}
}

func TestLookupAndRevisionAgreeWithBinding(t *testing.T) {
	route := Route{
		ID: "claude", Protocol: "anthropic-messages", LocalPath: "/claude", UpstreamURL: "https://models.example.test",
		Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
		DefaultModel: "claude-sonnet", AllowedModels: []string{"claude-sonnet"},
	}
	catalog, err := New(Config{DefaultRoutes: map[string]string{"claude-code": "claude"}, Routes: []Route{route}})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := catalog.Resolve("claude-code", "")
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := catalog.Lookup("claude")
	if !ok {
		t.Fatal("route not found")
	}
	revision, err := stored.Revision()
	if err != nil {
		t.Fatal(err)
	}
	if binding.Revision != revision {
		t.Fatalf("binding revision %q != route revision %q", binding.Revision, revision)
	}
}

func TestNewRejectsCredentialBearingOrAmbiguousRouteURLs(t *testing.T) {
	valid := Route{
		ID: "route", Protocol: "anthropic-messages", LocalPath: "/claude", UpstreamURL: "https://models.example.test/gateway",
		Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
		DefaultModel: "claude-sonnet", AllowedModels: []string{"claude-sonnet"},
	}
	tests := map[string]struct {
		localPath   string
		upstreamURL string
	}{
		"URL userinfo":               {upstreamURL: "https://user:secret@models.example.test/gateway"},
		"API key query":              {upstreamURL: "https://models.example.test/gateway?api_key=secret"},
		"signed query":               {upstreamURL: "https://models.example.test/gateway?X-Amz-Signature=secret"},
		"encoded upstream traversal": {upstreamURL: "https://models.example.test/gateway/%2e%2e/admin"},
		"upstream traversal":         {upstreamURL: "https://models.example.test/gateway/../admin"},
		"local backslash":            {localPath: `/claude\\admin`},
		"encoded local separator":    {localPath: "/claude%2fadmin"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			route := valid
			if test.localPath != "" {
				route.LocalPath = test.localPath
			}
			if test.upstreamURL != "" {
				route.UpstreamURL = test.upstreamURL
			}
			if _, err := New(Config{Routes: []Route{route}}); err == nil {
				t.Fatal("unsafe route URL was accepted")
			}
		})
	}
}

func TestNewAllowsNonCredentialUpstreamQuery(t *testing.T) {
	for _, upstreamURL := range []string{
		"https://models.example.test/gateway?api-version=2026-01-01",
		"https://models.example.test/gateway/",
		"https://models.example.test/gateway%20name",
	} {
		route := Route{
			ID: "route", Protocol: "anthropic-messages", LocalPath: "/claude", UpstreamURL: upstreamURL,
			Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
			DefaultModel: "claude-sonnet", AllowedModels: []string{"claude-sonnet"},
		}
		if _, err := New(Config{Routes: []Route{route}}); err != nil {
			t.Errorf("safe upstream URL %q was rejected: %v", upstreamURL, err)
		}
	}
}

func TestProductionPolicyRequiresHTTPSUpstreams(t *testing.T) {
	route := Route{
		ID: "route", Protocol: "anthropic-messages", LocalPath: "/claude", UpstreamURL: "https://models.example.test/gateway",
		Authentication: Authentication{Type: "none"}, CompatibleHarnesses: []string{"claude-code"},
		DefaultModel: "claude-sonnet", AllowedModels: []string{"claude-sonnet"},
	}
	catalog, err := New(Config{Routes: []Route{route}})
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.RequireHTTPSUpstreams(); err != nil {
		t.Fatalf("HTTPS catalog was rejected: %v", err)
	}

	route.UpstreamURL = "http://models.example.test/gateway"
	catalog, err = New(Config{Routes: []Route{route}})
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.RequireHTTPSUpstreams(); err == nil {
		t.Fatal("plaintext model upstream was accepted by the production policy")
	}
}

func TestCredentialQueryDetection(t *testing.T) {
	for _, query := range []string{"access_token=x", "refresh_token=x", "client_secret=x", "x-goog-signature=x", "Authorization=x", "AWSAccessKeyId=x", "sig=x"} {
		if !hasCredentialQuery(query) {
			t.Errorf("credential query %q was not detected", query)
		}
	}
	for _, query := range []string{"api-version=2026-01-01", "region=us-east-1", "deployment=claude"} {
		if hasCredentialQuery(query) {
			t.Errorf("ordinary query %q was treated as a credential", query)
		}
	}
	if !hasCredentialQuery(strings.Repeat("%", 1)) {
		t.Fatal("malformed query was accepted")
	}
}
