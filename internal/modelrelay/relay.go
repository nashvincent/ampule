package modelrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ampule-project/ampule/internal/modelaccess"
)

const (
	maxControlBody          = 64 << 10
	maxInferenceBody        = 32 << 20
	maxConcurrentPerBinding = 4
	maxRequestsPerWindow    = 60
	requestWindow           = time.Minute
)

type binding struct {
	attemptID string
	revision  string
	route     modelaccess.Route
	auth      *injectedHeader
	guard     *requestGuard
}

type requestGuard struct {
	mu          sync.Mutex
	inFlight    int
	windowStart time.Time
	requests    int
}

type injectedHeader struct {
	name  string
	value string
}

type Relay struct {
	config   Config
	logger   *slog.Logger
	data     http.Handler
	control  http.Handler
	mu       sync.RWMutex
	bindings map[string]binding
}

type activateRequest struct {
	AttemptID     string `json:"attempt_id"`
	RouteID       string `json:"route_id"`
	RouteRevision string `json:"route_revision"`
}

type deactivateRequest struct {
	AttemptID string `json:"attempt_id"`
}

func New(config Config, logger *slog.Logger) (*Relay, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if logger == nil {
		logger = slog.Default()
	}
	relay := &Relay{config: config, logger: logger, bindings: make(map[string]binding)}
	relay.data = http.HandlerFunc(relay.serveData)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", relay.health)
	mux.HandleFunc("PUT /v1/bindings/{source_ip}", relay.activate)
	mux.HandleFunc("DELETE /v1/bindings/{source_ip}", relay.deactivate)
	relay.control = mux
	return relay, nil
}

func (r *Relay) DataHandler() http.Handler    { return r.data }
func (r *Relay) ControlHandler() http.Handler { return r.control }

func (r *Relay) Run(ctx context.Context) error {
	dataListener, err := net.Listen("tcp", r.config.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen on model relay data address: %w", err)
	}
	defer dataListener.Close()

	controlListener, err := listenUnix(r.config.ControlSocket)
	if err != nil {
		return err
	}
	defer func() {
		controlListener.Close()
		_ = os.Remove(r.config.ControlSocket)
	}()

	dataServer := &http.Server{
		Handler:           r.data,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	controlServer := &http.Server{
		Handler:           r.control,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}

	errorsChannel := make(chan error, 2)
	go func() { errorsChannel <- dataServer.Serve(dataListener) }()
	go func() { errorsChannel <- controlServer.Serve(controlListener) }()

	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		dataErr := dataServer.Shutdown(shutdown)
		controlErr := controlServer.Shutdown(shutdown)
		return errors.Join(dataErr, controlErr)
	case err := <-errorsChannel:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func listenUnix(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create model relay runtime directory: %w", err)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("model relay control path exists and is not a socket: %s", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale model relay control socket: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect model relay control socket: %w", err)
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on model relay control socket: %w", err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		listener.Close()
		return nil, fmt.Errorf("secure model relay control socket: %w", err)
	}
	return listener, nil
}

func (r *Relay) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (r *Relay) activate(w http.ResponseWriter, request *http.Request) {
	sourceIP, ok := parseSourceIP(w, request.PathValue("source_ip"))
	if !ok {
		return
	}
	var input activateRequest
	if !decodeControlJSON(w, request, &input) {
		return
	}
	if !validOpaqueID(input.AttemptID) || input.RouteID == "" || input.RouteRevision == "" {
		writeProblem(w, http.StatusBadRequest, "attempt_id, route_id, and route_revision are required")
		return
	}
	route, exists := r.config.Catalog.Lookup(input.RouteID)
	if !exists {
		writeProblem(w, http.StatusNotFound, "model route does not exist")
		return
	}
	revision, err := route.Revision()
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "model route is invalid")
		return
	}
	if revision != input.RouteRevision {
		writeProblem(w, http.StatusConflict, "model route revision does not match the node catalog")
		return
	}
	auth, err := r.loadAuthentication(route)
	if err != nil {
		r.logger.Error("model route authentication is unavailable", "route_id", route.ID, "error", err)
		writeProblem(w, http.StatusServiceUnavailable, "model route authentication is unavailable")
		return
	}

	r.mu.Lock()
	existing, alreadyBound := r.bindings[sourceIP]
	if alreadyBound && (existing.attemptID != input.AttemptID || existing.route.ID != input.RouteID || existing.revision != input.RouteRevision) {
		r.mu.Unlock()
		writeProblem(w, http.StatusConflict, "guest source is already bound to another attempt or route")
		return
	}
	guard := &requestGuard{windowStart: time.Now()}
	if alreadyBound {
		guard = existing.guard
	}
	r.bindings[sourceIP] = binding{attemptID: input.AttemptID, revision: input.RouteRevision, route: route, auth: auth, guard: guard}
	r.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]string{
		"local_base_url": "http://" + r.config.ListenAddress + route.LocalPath,
	})
}

func (r *Relay) deactivate(w http.ResponseWriter, request *http.Request) {
	sourceIP, ok := parseSourceIP(w, request.PathValue("source_ip"))
	if !ok {
		return
	}
	var input deactivateRequest
	if !decodeControlJSON(w, request, &input) {
		return
	}
	if !validOpaqueID(input.AttemptID) {
		writeProblem(w, http.StatusBadRequest, "attempt_id is required")
		return
	}
	r.mu.Lock()
	existing, exists := r.bindings[sourceIP]
	if !exists {
		r.mu.Unlock()
		writeProblem(w, http.StatusNotFound, "guest source has no active binding")
		return
	}
	if existing.attemptID != input.AttemptID {
		r.mu.Unlock()
		writeProblem(w, http.StatusConflict, "attempt_id does not own the active binding")
		return
	}
	delete(r.bindings, sourceIP)
	r.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (r *Relay) serveData(w http.ResponseWriter, request *http.Request) {
	sourceIP, err := remoteIP(request.RemoteAddr)
	if err != nil {
		writeProblem(w, http.StatusForbidden, "request source is not an active model attempt")
		return
	}
	r.mu.RLock()
	active, exists := r.bindings[sourceIP]
	r.mu.RUnlock()
	if !exists {
		writeProblem(w, http.StatusForbidden, "request source is not an active model attempt")
		return
	}
	if !pathWithinPrefix(request.URL.Path, active.route.LocalPath) {
		writeProblem(w, http.StatusNotFound, "request path is outside the active model route")
		return
	}
	nativePath, ok := authorizedEndpoint(active.route.Protocol, request.Method, request.URL.Path, active.route.LocalPath)
	if !ok {
		writeProblem(w, http.StatusNotFound, "request method or path is not authorized for the active model protocol")
		return
	}
	if !active.guard.acquire(time.Now()) {
		w.Header().Set("Retry-After", "60")
		writeProblem(w, http.StatusTooManyRequests, "active model attempt exceeded its request limit")
		return
	}
	defer active.guard.release()
	if request.Method == http.MethodPost {
		if err := authorizeModelBody(request, active.route.AllowedModels); err != nil {
			writeProblem(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	upstream, err := url.Parse(active.route.UpstreamURL)
	if err != nil {
		writeProblem(w, http.StatusBadGateway, "model route upstream is invalid")
		return
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(proxyRequest *httputil.ProxyRequest) {
			stripUntrustedHeaders(proxyRequest.Out.Header, active)
			proxyRequest.Out.URL.Scheme = upstream.Scheme
			proxyRequest.Out.URL.Host = upstream.Host
			proxyRequest.Out.Host = upstream.Host
			proxyRequest.Out.URL.Path, proxyRequest.Out.URL.RawPath = upstreamPath(upstream, nativePath)
			proxyRequest.Out.URL.RawQuery = joinQuery(upstream.RawQuery, request.URL.RawQuery)
		},
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
		},
		FlushInterval: -1,
		ErrorHandler: func(response http.ResponseWriter, _ *http.Request, proxyErr error) {
			r.logger.Warn("model upstream request failed", "route_id", active.route.ID, "attempt_id", active.attemptID, "error", proxyErr)
			writeProblem(response, http.StatusBadGateway, "model upstream request failed")
		},
	}
	proxy.ServeHTTP(w, request)
}

func (r *Relay) loadAuthentication(route modelaccess.Route) (*injectedHeader, error) {
	switch route.Authentication.Type {
	case "none":
		return nil, nil
	case "static-header":
		if r.config.CredentialsDirectory == "" {
			return nil, fmt.Errorf("CREDENTIALS_DIRECTORY is not configured")
		}
		name := route.Authentication.CredentialRef
		if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
			return nil, fmt.Errorf("credential reference is not a systemd credential name")
		}
		header := textproto.CanonicalMIMEHeaderKey(route.Authentication.Header)
		if header == "" {
			return nil, fmt.Errorf("configured authentication header is invalid")
		}
		contents, err := os.ReadFile(filepath.Join(r.config.CredentialsDirectory, name))
		if err != nil {
			return nil, err
		}
		secret := strings.TrimSuffix(strings.TrimSuffix(string(contents), "\n"), "\r")
		if secret == "" || strings.ContainsAny(secret, "\r\n") {
			return nil, fmt.Errorf("credential is empty or contains a line break")
		}
		value := secret
		if route.Authentication.Scheme != "" {
			value = route.Authentication.Scheme + " " + secret
		}
		return &injectedHeader{name: header, value: value}, nil
	default:
		return nil, fmt.Errorf("unsupported authentication type %q", route.Authentication.Type)
	}
}

func stripUntrustedHeaders(headers http.Header, active binding) {
	for _, name := range []string{
		"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", "Api-Key",
		"Forwarded", "X-Real-Ip", "X-Tenant-Id", "X-Session-Id", "X-Attempt-Id",
	} {
		headers.Del(name)
	}
	for name := range headers {
		canonical := textproto.CanonicalMIMEHeaderKey(name)
		if strings.HasPrefix(canonical, "X-Ampule-") || strings.HasPrefix(canonical, "X-Forwarded-") {
			headers.Del(name)
		}
	}
	if active.auth != nil {
		headers.Del(active.auth.name)
		headers.Set(active.auth.name, active.auth.value)
	}
}

func remoteIP(remoteAddress string) (string, error) {
	host, _, err := net.SplitHostPort(remoteAddress)
	if err != nil {
		return "", err
	}
	parsed := net.ParseIP(strings.Trim(host, "[]"))
	if parsed == nil {
		return "", fmt.Errorf("invalid remote IP")
	}
	return parsed.String(), nil
}

func parseSourceIP(w http.ResponseWriter, raw string) (string, bool) {
	parsed := net.ParseIP(raw)
	if parsed == nil || parsed.IsUnspecified() {
		writeProblem(w, http.StatusBadRequest, "source_ip must be a concrete IP address")
		return "", false
	}
	return parsed.String(), true
}

func validOpaqueID(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\x00\r\n")
}

func pathWithinPrefix(requestPath, prefix string) bool {
	return requestPath == prefix || strings.HasPrefix(requestPath, strings.TrimSuffix(prefix, "/")+"/")
}

func authorizedEndpoint(protocol, method, requestPath, localPath string) (string, bool) {
	nativePath := strings.TrimPrefix(requestPath, localPath)
	if nativePath == "" {
		nativePath = "/"
	}
	if strings.Contains(nativePath, "\\") || path.Clean(nativePath) != nativePath {
		return "", false
	}
	switch protocol {
	case "anthropic-messages":
		if method == http.MethodPost && nativePath == "/v1/messages" {
			return nativePath, true
		}
	case "openai-chat-completions":
		if method == http.MethodPost && nativePath == "/v1/chat/completions" {
			return nativePath, true
		}
	}
	return "", false
}

func authorizeModelBody(request *http.Request, allowedModels []string) error {
	if request.Body == nil {
		return fmt.Errorf("model request body is required")
	}
	contents, err := io.ReadAll(io.LimitReader(request.Body, maxInferenceBody+1))
	if err != nil {
		return fmt.Errorf("read model request body")
	}
	_ = request.Body.Close()
	if len(contents) > maxInferenceBody {
		return fmt.Errorf("model request body exceeds %d bytes", maxInferenceBody)
	}
	model, err := topLevelModel(contents)
	if err != nil {
		return fmt.Errorf("model request body must be valid JSON")
	}
	if model == nil {
		return fmt.Errorf("model request body requires model")
	}
	if *model == "" {
		return fmt.Errorf("model request body requires a non-empty string model")
	}
	allowed := false
	for _, candidate := range allowedModels {
		if *model == candidate {
			allowed = true
			break
		}
	}
	if !allowed {
		return fmt.Errorf("model %q is not allowed by the active route", *model)
	}
	request.Body = io.NopCloser(bytes.NewReader(contents))
	request.ContentLength = int64(len(contents))
	request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(contents)), nil }
	return nil
}

func topLevelModel(contents []byte) (*string, error) {
	decoder := json.NewDecoder(bytes.NewReader(contents))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return nil, fmt.Errorf("request body is not a JSON object")
	}
	var model *string
	modelSeen := false
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if key != "model" {
			continue
		}
		if modelSeen {
			return nil, fmt.Errorf("request body contains duplicate model fields")
		}
		modelSeen = true
		if string(value) == "null" {
			continue
		}
		var parsed string
		if err := json.Unmarshal(value, &parsed); err != nil {
			return nil, fmt.Errorf("model is not a string")
		}
		model = &parsed
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return nil, fmt.Errorf("request body is not a complete JSON object")
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return nil, fmt.Errorf("request body contains trailing JSON")
	}
	return model, nil
}

func (guard *requestGuard) acquire(now time.Time) bool {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if now.Sub(guard.windowStart) >= requestWindow {
		guard.windowStart = now
		guard.requests = 0
	}
	if guard.inFlight >= maxConcurrentPerBinding || guard.requests >= maxRequestsPerWindow {
		return false
	}
	guard.inFlight++
	guard.requests++
	return true
}

func (guard *requestGuard) release() {
	guard.mu.Lock()
	guard.inFlight--
	guard.mu.Unlock()
}

func upstreamPath(upstream *url.URL, nativePath string) (string, string) {
	joined := strings.TrimSuffix(upstream.Path, "/") + nativePath
	rawPath := strings.TrimSuffix(upstream.EscapedPath(), "/") + (&url.URL{Path: nativePath}).EscapedPath()
	if rawPath == (&url.URL{Path: joined}).EscapedPath() {
		rawPath = ""
	}
	return joined, rawPath
}

func joinQuery(first, second string) string {
	if first == "" {
		return second
	}
	if second == "" {
		return first
	}
	return first + "&" + second
}

func decodeControlJSON(w http.ResponseWriter, request *http.Request, destination any) bool {
	decoder := json.NewDecoder(io.LimitReader(request.Body, maxControlBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid JSON request")
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeProblem(w, http.StatusBadRequest, "request must contain one JSON object")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeProblem(w http.ResponseWriter, status int, detail string) {
	writeJSON(w, status, map[string]string{"error": detail})
}
