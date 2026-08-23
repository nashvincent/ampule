package modelrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/modelaccess"
)

func TestRelayRunServesControlOnlyOnUnixSocket(t *testing.T) {
	route := testRoute("http://127.0.0.1:19082", modelaccess.Authentication{Type: "none"})
	catalog, err := modelaccess.New(modelaccess.Config{
		DefaultRoutes: map[string]string{"claude-code": route.ID}, Routes: []modelaccess.Route{route},
	})
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp("/tmp", "ampule-relay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "model-relay.sock")
	relay, err := New(Config{
		Catalog: catalog, ListenAddress: "127.0.0.1:0", ControlSocket: socket,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- relay.Run(ctx) }()
	t.Cleanup(cancel)

	deadline := time.Now().Add(time.Second)
	for {
		if info, statErr := os.Stat(socket); statErr == nil && info.Mode()&os.ModeSocket != 0 {
			if info.Mode().Perm() != 0o660 {
				t.Fatalf("control socket mode = %o, want 660", info.Mode().Perm())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("control socket did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}

	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	response, err := client.Get("http://unix/healthz")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", response.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("relay did not stop after cancellation")
	}
}

func TestRelayStreamsBeforeUpstreamCompletion(t *testing.T) {
	firstFlushed := make(chan struct{})
	releaseUpstream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		close(firstFlushed)
		<-releaseUpstream
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	defer upstream.Close()

	relay, route := newTestRelay(t, testRoute(upstream.URL, modelaccess.Authentication{Type: "none"}), "")
	activateTestBinding(t, relay, "127.0.0.1", "att_stream", route)
	server := httptest.NewServer(relay.DataHandler())
	defer server.Close()

	responseChannel := make(chan *http.Response, 1)
	errorChannel := make(chan error, 1)
	go func() {
		response, err := http.Post(server.URL+"/claude/v1/messages", "application/json", strings.NewReader(`{"model":"claude-sonnet"}`))
		if err != nil {
			errorChannel <- err
			return
		}
		responseChannel <- response
	}()

	select {
	case <-firstFlushed:
	case <-time.After(time.Second):
		t.Fatal("upstream did not flush its first event")
	}

	var response *http.Response
	select {
	case response = <-responseChannel:
	case err := <-errorChannel:
		t.Fatal(err)
	case <-time.After(time.Second):
		t.Fatal("relay buffered the streaming response until upstream completion")
	}
	defer response.Body.Close()
	first := make([]byte, len("data: first\n\n"))
	if _, err := io.ReadFull(response.Body, first); err != nil {
		t.Fatal(err)
	}
	if string(first) != "data: first\n\n" {
		t.Fatalf("first streamed bytes = %q", first)
	}
	close(releaseUpstream)
	remainder, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(remainder) != "data: second\n\n" {
		t.Fatalf("remaining streamed bytes = %q", remainder)
	}
}

func TestRelayPreservesNativePathQueryAndBody(t *testing.T) {
	type observedRequest struct {
		method   string
		path     string
		rawQuery string
		body     string
	}
	observed := make(chan observedRequest, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		observed <- observedRequest{request.Method, request.URL.EscapedPath(), request.URL.RawQuery, string(body)}
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()

	route := testRoute(upstream.URL+"/gateway/root", modelaccess.Authentication{Type: "none"})
	relay, route := newTestRelay(t, route, "")
	activateTestBinding(t, relay, "127.0.0.1", "att_exact", route)
	server := httptest.NewServer(relay.DataHandler())
	defer server.Close()

	body := []byte(`{"model":"claude-sonnet","messages":[{"role":"user","content":"unchanged"}]}`)
	request, err := http.NewRequest(http.MethodPost, server.URL+"/claude/v1/messages?request=two&request=three", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d", response.StatusCode)
	}
	want := observedRequest{
		method: http.MethodPost, path: "/gateway/root/v1/messages",
		rawQuery: "request=two&request=three", body: string(body),
	}
	if got := <-observed; got != want {
		t.Fatalf("upstream request = %#v, want %#v", got, want)
	}
}

func TestRelayStripsGuestAuthorityAndInjectsNodeCredential(t *testing.T) {
	headers := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		headers <- request.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	credentials := t.TempDir()
	if err := os.WriteFile(filepath.Join(credentials, "claude-upstream-key"), []byte("node-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	auth := modelaccess.Authentication{
		Type: "static-header", CredentialRef: "claude-upstream-key", Header: "Authorization", Scheme: "Bearer",
	}
	relay, route := newTestRelay(t, testRoute(upstream.URL, auth), credentials)
	activateTestBinding(t, relay, "127.0.0.1", "att_auth", route)
	server := httptest.NewServer(relay.DataHandler())
	defer server.Close()

	request, _ := http.NewRequest(http.MethodPost, server.URL+"/claude/v1/messages", strings.NewReader(`{"model":"claude-sonnet"}`))
	request.Header.Set("Authorization", "Bearer guest-forgery")
	request.Header.Set("Proxy-Authorization", "Basic guest-forgery")
	request.Header.Set("X-Api-Key", "guest-forgery")
	request.Header.Set("Cookie", "session=guest-forgery")
	request.Header.Set("Forwarded", "for=203.0.113.8")
	request.Header.Set("X-Forwarded-For", "203.0.113.8")
	request.Header.Set("X-Ampule-Tenant", "forged-tenant")
	request.Header.Set("X-Tenant-Id", "forged-tenant")
	request.Header.Set("X-Harmless", "preserved")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()

	got := <-headers
	if got.Get("Authorization") != "Bearer node-secret" {
		t.Fatalf("Authorization = %q", got.Get("Authorization"))
	}
	for _, forbidden := range []string{
		"Proxy-Authorization", "X-Api-Key", "Cookie", "Forwarded", "X-Forwarded-For", "X-Ampule-Tenant", "X-Tenant-Id",
	} {
		if got.Get(forbidden) != "" {
			t.Errorf("untrusted header %s reached upstream: %q", forbidden, got.Get(forbidden))
		}
	}
	if got.Get("X-Harmless") != "preserved" {
		t.Fatalf("ordinary protocol header was not preserved: %#v", got)
	}
}

func TestRelayRejectsInactiveAndOutOfRouteRequests(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	relay, route := newTestRelay(t, testRoute(upstream.URL, modelaccess.Authentication{Type: "none"}), "")
	server := httptest.NewServer(relay.DataHandler())
	defer server.Close()

	assertStatus(t, http.MethodGet, server.URL+"/claude/v1/messages", nil, http.StatusForbidden)
	activateTestBinding(t, relay, "127.0.0.1", "att_paths", route)
	assertStatus(t, http.MethodGet, server.URL+"/pi/v1/chat/completions", nil, http.StatusNotFound)
	if upstreamCalls.Load() != 0 {
		t.Fatalf("rejected requests reached upstream %d times", upstreamCalls.Load())
	}
}

func TestRelayAuthorizesOnlyFixedNativeProtocolEndpoints(t *testing.T) {
	tests := []struct {
		name      string
		protocol  string
		method    string
		path      string
		localPath string
		wantPath  string
		wantOK    bool
	}{
		{"Anthropic messages", "anthropic-messages", http.MethodPost, "/claude/v1/messages", "/claude", "/v1/messages", true},
		{"OpenAI chat completions", "openai-chat-completions", http.MethodPost, "/pi/v1/chat/completions", "/pi", "/v1/chat/completions", true},
		{"wrong method", "anthropic-messages", http.MethodGet, "/claude/v1/messages", "/claude", "", false},
		{"extra endpoint", "anthropic-messages", http.MethodPost, "/claude/v1/messages/batches", "/claude", "", false},
		{"arbitrary endpoint", "anthropic-messages", http.MethodPost, "/claude/admin", "/claude", "", false},
		{"dot traversal", "anthropic-messages", http.MethodPost, "/claude/v1/../messages", "/claude", "", false},
		{"backslash traversal", "anthropic-messages", http.MethodPost, `/claude/v1\\messages`, "/claude", "", false},
		{"unknown protocol", "custom", http.MethodPost, "/custom/v1/messages", "/custom", "", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotPath, gotOK := authorizedEndpoint(test.protocol, test.method, test.path, test.localPath)
			if gotOK != test.wantOK || gotPath != test.wantPath {
				t.Fatalf("authorizedEndpoint() = (%q, %t), want (%q, %t)", gotPath, gotOK, test.wantPath, test.wantOK)
			}
		})
	}
}

func TestRelayEnforcesModelAllowlistBeforeCallingUpstream(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	relay, route := newTestRelay(t, testRoute(upstream.URL, modelaccess.Authentication{Type: "none"}), "")
	activateTestBinding(t, relay, "127.0.0.1", "att_models", route)
	server := httptest.NewServer(relay.DataHandler())
	defer server.Close()

	for name, body := range map[string]string{
		"forbidden":       `{"model":"claude-opus"}`,
		"missing":         `{"messages":[]}`,
		"non-string":      `{"model":42}`,
		"duplicate":       `{"model":"claude-sonnet","model":"claude-opus"}`,
		"invalid JSON":    `{"model":`,
		"trailing object": `{"model":"claude-sonnet"}{}`,
	} {
		t.Run(name, func(t *testing.T) {
			assertStatus(t, http.MethodPost, server.URL+"/claude/v1/messages", strings.NewReader(body), http.StatusUnprocessableEntity)
		})
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("rejected model requests reached upstream %d times", upstreamCalls.Load())
	}
	assertStatus(t, http.MethodPost, server.URL+"/claude/v1/messages", strings.NewReader(`{"model":"claude-sonnet"}`), http.StatusNoContent)
	if upstreamCalls.Load() != 1 {
		t.Fatalf("allowed model request reached upstream %d times", upstreamCalls.Load())
	}
}

func TestPerBindingRequestGuardLimitsConcurrencyAndRate(t *testing.T) {
	now := time.Unix(100, 0)
	guard := &requestGuard{windowStart: now}
	for i := 0; i < maxConcurrentPerBinding; i++ {
		if !guard.acquire(now) {
			t.Fatalf("concurrent request %d was rejected", i+1)
		}
	}
	if guard.acquire(now) {
		t.Fatalf("concurrent request %d was accepted", maxConcurrentPerBinding+1)
	}
	for i := 0; i < maxConcurrentPerBinding; i++ {
		guard.release()
	}

	guard = &requestGuard{windowStart: now}
	for i := 0; i < maxRequestsPerWindow; i++ {
		if !guard.acquire(now) {
			t.Fatalf("request %d in the rate window was rejected", i+1)
		}
		guard.release()
	}
	if guard.acquire(now) {
		t.Fatalf("request %d in the rate window was accepted", maxRequestsPerWindow+1)
	}
	if !guard.acquire(now.Add(requestWindow)) {
		t.Fatal("request was not accepted after rate window rollover")
	}
	guard.release()
}

func TestControlBindingRequiresExactOwnerAndRouteRevision(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	relay, route := newTestRelay(t, testRoute(upstream.URL, modelaccess.Authentication{Type: "none"}), "")
	revision, err := route.Revision()
	if err != nil {
		t.Fatal(err)
	}

	activateURL := "/v1/bindings/172.16.0.2"
	assertControlStatus(t, relay, http.MethodPut, activateURL, map[string]string{
		"attempt_id": "att_one", "route_id": route.ID, "route_revision": "sha256:stale",
	}, http.StatusConflict)

	response := controlRequest(t, relay, http.MethodPut, activateURL, map[string]string{
		"attempt_id": "att_one", "route_id": route.ID, "route_revision": revision,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("activate status = %d: %s", response.Code, response.Body.String())
	}
	var activated map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &activated); err != nil {
		t.Fatal(err)
	}
	if activated["local_base_url"] != "http://127.0.0.1:18083/claude" {
		t.Fatalf("local_base_url = %q", activated["local_base_url"])
	}

	// Exact retries are idempotent, but neither another attempt nor a stale
	// owner is allowed to replace/remove the live binding.
	assertControlStatus(t, relay, http.MethodPut, activateURL, map[string]string{
		"attempt_id": "att_one", "route_id": route.ID, "route_revision": revision,
	}, http.StatusOK)
	assertControlStatus(t, relay, http.MethodPut, activateURL, map[string]string{
		"attempt_id": "att_two", "route_id": route.ID, "route_revision": revision,
	}, http.StatusConflict)
	assertControlStatus(t, relay, http.MethodDelete, activateURL, map[string]string{
		"attempt_id": "att_two",
	}, http.StatusConflict)
	assertControlStatus(t, relay, http.MethodDelete, activateURL, map[string]string{
		"attempt_id": "att_one",
	}, http.StatusNoContent)
	assertControlStatus(t, relay, http.MethodDelete, activateURL, map[string]string{
		"attempt_id": "att_one",
	}, http.StatusNotFound)
}

func TestControlRejectsUnknownRouteMissingCredentialAndUnknownFields(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer upstream.Close()
	auth := modelaccess.Authentication{
		Type: "static-header", CredentialRef: "missing", Header: "x-api-key",
	}
	relay, route := newTestRelay(t, testRoute(upstream.URL, auth), t.TempDir())
	revision, _ := route.Revision()
	path := "/v1/bindings/172.16.0.2"
	assertControlStatus(t, relay, http.MethodPut, path, map[string]string{
		"attempt_id": "att", "route_id": "unknown", "route_revision": revision,
	}, http.StatusNotFound)
	assertControlStatus(t, relay, http.MethodPut, path, map[string]string{
		"attempt_id": "att", "route_id": route.ID, "route_revision": revision,
	}, http.StatusServiceUnavailable)
	assertControlStatus(t, relay, http.MethodPut, path, map[string]string{
		"attempt_id": "att", "route_id": route.ID, "route_revision": revision, "secret": "forbidden",
	}, http.StatusBadRequest)
}

func TestRelayPassesRedirectThroughWithoutFollowingIt(t *testing.T) {
	var redirectTargetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirectTargetCalls.Add(1)
	}))
	defer target.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/capture")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	relay, route := newTestRelay(t, testRoute(upstream.URL, modelaccess.Authentication{Type: "none"}), "")
	activateTestBinding(t, relay, "127.0.0.1", "att_redirect", route)
	server := httptest.NewServer(relay.DataHandler())
	defer server.Close()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Post(server.URL+"/claude/v1/messages", "application/json", strings.NewReader(`{"model":"claude-sonnet"}`))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if redirectTargetCalls.Load() != 0 {
		t.Fatal("relay followed an upstream redirect")
	}
}

func TestRelayDoesNotRetryFailedUpstreamRequest(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("upstream response does not support hijacking")
			return
		}
		connection, _, err := hijacker.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = connection.Close()
	}))
	defer upstream.Close()
	relay, route := newTestRelay(t, testRoute(upstream.URL, modelaccess.Authentication{Type: "none"}), "")
	activateTestBinding(t, relay, "127.0.0.1", "att_once", route)
	server := httptest.NewServer(relay.DataHandler())
	defer server.Close()

	assertStatus(t, http.MethodPost, server.URL+"/claude/v1/messages", strings.NewReader(`{"model":"claude-sonnet"}`), http.StatusBadGateway)
	if calls.Load() != 1 {
		t.Fatalf("failed request reached upstream %d times", calls.Load())
	}
}

func testRoute(upstream string, authentication modelaccess.Authentication) modelaccess.Route {
	return modelaccess.Route{
		ID: "claude", Protocol: "anthropic-messages", LocalPath: "/claude", UpstreamURL: upstream,
		Authentication: authentication, CompatibleHarnesses: []string{"claude-code"},
		DefaultModel: "claude-sonnet", AllowedModels: []string{"claude-sonnet"},
	}
}

func newTestRelay(t *testing.T, route modelaccess.Route, credentialsDirectory string) (*Relay, modelaccess.Route) {
	t.Helper()
	catalog, err := modelaccess.New(modelaccess.Config{
		DefaultRoutes: map[string]string{"claude-code": route.ID}, Routes: []modelaccess.Route{route},
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := catalog.Lookup(route.ID)
	if !ok {
		t.Fatal("normalized route not found")
	}
	relay, err := New(Config{
		Catalog: catalog, ListenAddress: "127.0.0.1:18083",
		ControlSocket: filepath.Join(t.TempDir(), "relay.sock"), CredentialsDirectory: credentialsDirectory,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return relay, stored
}

func TestRelayProductionPolicyRejectsPlaintextUpstream(t *testing.T) {
	route := testRoute("http://models.example.test", modelaccess.Authentication{Type: "none"})
	catalog, err := modelaccess.New(modelaccess.Config{
		DefaultRoutes: map[string]string{"claude-code": route.ID}, Routes: []modelaccess.Route{route},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(Config{
		Catalog: catalog, ListenAddress: "127.0.0.1:18083",
		ControlSocket: filepath.Join(t.TempDir(), "relay.sock"), RequireHTTPSUpstreams: true,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Fatal("relay accepted a plaintext upstream with production HTTPS policy enabled")
	}
}

func activateTestBinding(t *testing.T, relay *Relay, sourceIP, attemptID string, route modelaccess.Route) {
	t.Helper()
	revision, err := route.Revision()
	if err != nil {
		t.Fatal(err)
	}
	assertControlStatus(t, relay, http.MethodPut, "/v1/bindings/"+url.PathEscape(sourceIP), map[string]string{
		"attempt_id": attemptID, "route_id": route.ID, "route_revision": revision,
	}, http.StatusOK)
}

func controlRequest(t *testing.T, relay *Relay, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, "http://unix"+path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	relay.ControlHandler().ServeHTTP(response, request)
	return response
}

func assertControlStatus(t *testing.T, relay *Relay, method, path string, body any, want int) {
	t.Helper()
	response := controlRequest(t, relay, method, path, body)
	if response.Code != want {
		t.Fatalf("%s %s status = %d, want %d: %s", method, path, response.Code, want, response.Body.String())
	}
}

func assertStatus(t *testing.T, method, address string, body io.Reader, want int) {
	t.Helper()
	request, err := http.NewRequest(method, address, body)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		contents, _ := io.ReadAll(response.Body)
		t.Fatalf("%s %s status = %d, want %d: %s", method, address, response.StatusCode, want, contents)
	}
}
