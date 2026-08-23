package modelaccess

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ampule-project/ampule/internal/domain"
)

// Catalog is slow-moving administrator configuration. It is intentionally not
// a public session resource and contains no credential values.
type Catalog struct {
	defaultRoutes map[string]string
	routes        map[string]Route
}

type Config struct {
	DefaultRoutes map[string]string `json:"defaultRoutes"`
	Routes        []Route           `json:"routes"`
}

type Route struct {
	ID                  string         `json:"id"`
	Protocol            string         `json:"protocol"`
	LocalPath           string         `json:"localPath"`
	UpstreamURL         string         `json:"upstreamURL"`
	Authentication      Authentication `json:"authentication"`
	CompatibleHarnesses []string       `json:"compatibleHarnesses"`
	DefaultModel        string         `json:"defaultModel"`
	AllowedModels       []string       `json:"allowedModels"`
}

// Authentication names how the trusted execution node obtains upstream
// authority. CredentialRef is an opaque node-local reference, never a secret.
type Authentication struct {
	Type          string `json:"type"`
	CredentialRef string `json:"credentialRef,omitempty"`
	Header        string `json:"header,omitempty"`
	Scheme        string `json:"scheme,omitempty"`
}

func Load(path string) (*Catalog, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read model-route catalog: %w", err)
	}
	var config Config
	decoder := json.NewDecoder(strings.NewReader(string(contents)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return nil, fmt.Errorf("decode model-route catalog: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("decode model-route catalog: trailing JSON value")
	}
	return New(config)
}

func New(config Config) (*Catalog, error) {
	catalog := &Catalog{
		defaultRoutes: make(map[string]string, len(config.DefaultRoutes)),
		routes:        make(map[string]Route, len(config.Routes)),
	}
	localPaths := make(map[string]string, len(config.Routes))
	for _, route := range config.Routes {
		normalized, err := validateRoute(route)
		if err != nil {
			return nil, err
		}
		if _, exists := catalog.routes[normalized.ID]; exists {
			return nil, fmt.Errorf("model route %q is duplicated", normalized.ID)
		}
		if otherID, exists := localPaths[normalized.LocalPath]; exists {
			return nil, fmt.Errorf("model routes %q and %q use the same localPath %q", otherID, normalized.ID, normalized.LocalPath)
		}
		localPaths[normalized.LocalPath] = normalized.ID
		catalog.routes[normalized.ID] = normalized
	}
	for harness, routeID := range config.DefaultRoutes {
		harness = strings.TrimSpace(harness)
		routeID = strings.TrimSpace(routeID)
		route, exists := catalog.routes[routeID]
		if harness == "" || !exists {
			return nil, fmt.Errorf("default model route for %q refers to unknown route %q", harness, routeID)
		}
		if !contains(route.CompatibleHarnesses, harness) {
			return nil, fmt.Errorf("default model route %q is incompatible with harness %q", routeID, harness)
		}
		if !protocolCompatible(harness, route.Protocol) {
			return nil, fmt.Errorf("default model route %q protocol %q is unsupported by harness %q", routeID, route.Protocol, harness)
		}
		catalog.defaultRoutes[harness] = routeID
	}
	return catalog, nil
}

// Lookup returns a defensive copy of the full administrator route for trusted
// relay components. It must never be serialized into a public AgentSession.
func (c *Catalog) Lookup(id string) (Route, bool) {
	route, exists := c.routes[id]
	if !exists {
		return Route{}, false
	}
	route.CompatibleHarnesses = append([]string(nil), route.CompatibleHarnesses...)
	route.AllowedModels = append([]string(nil), route.AllowedModels...)
	return route, true
}

// RequireHTTPSUpstreams validates the production relay transport policy over
// the whole immutable catalog before the relay accepts guest bindings.
func (c *Catalog) RequireHTTPSUpstreams() error {
	for _, route := range c.routes {
		parsed, err := url.Parse(route.UpstreamURL)
		if err != nil || parsed.Scheme != "https" {
			return fmt.Errorf("model route %q requires an HTTPS upstream", route.ID)
		}
	}
	return nil
}

// Resolve returns only the safe session binding. The full route remains in the
// administrator catalog and is not persisted into AgentSession or node commands.
func (c *Catalog) Resolve(harness, requestedRoute string) (*domain.ModelBinding, error) {
	if harness == "raw-process" {
		if requestedRoute != "" {
			return nil, fmt.Errorf("raw-process sessions cannot bind a model route")
		}
		return nil, nil
	}
	if requestedRoute == "" {
		requestedRoute = c.defaultRoutes[harness]
		if requestedRoute == "" {
			return nil, fmt.Errorf("harness %q has no default model route", harness)
		}
	}
	route, exists := c.routes[requestedRoute]
	if !exists {
		return nil, fmt.Errorf("model route %q does not exist", requestedRoute)
	}
	if !contains(route.CompatibleHarnesses, harness) {
		return nil, fmt.Errorf("model route %q is incompatible with harness %q", requestedRoute, harness)
	}
	if !protocolCompatible(harness, route.Protocol) {
		return nil, fmt.Errorf("model route %q protocol %q is unsupported by harness %q", requestedRoute, route.Protocol, harness)
	}
	revision, err := routeRevision(route)
	if err != nil {
		return nil, err
	}
	return &domain.ModelBinding{
		RouteID:       route.ID,
		Revision:      revision,
		Protocol:      route.Protocol,
		DefaultModel:  route.DefaultModel,
		AllowedModels: append([]string(nil), route.AllowedModels...),
	}, nil
}

// Revision is the stable identifier shared by the control plane and relay for
// one exact route configuration.
func (r Route) Revision() (string, error) {
	normalized, err := validateRoute(r)
	if err != nil {
		return "", err
	}
	return routeRevision(normalized)
}

func validateRoute(route Route) (Route, error) {
	route.ID = strings.TrimSpace(route.ID)
	route.Protocol = strings.TrimSpace(route.Protocol)
	route.LocalPath = strings.TrimSpace(route.LocalPath)
	route.UpstreamURL = strings.TrimSpace(route.UpstreamURL)
	route.DefaultModel = strings.TrimSpace(route.DefaultModel)
	route.Authentication.Type = strings.TrimSpace(route.Authentication.Type)
	route.Authentication.CredentialRef = strings.TrimSpace(route.Authentication.CredentialRef)
	route.Authentication.Header = strings.TrimSpace(route.Authentication.Header)
	route.Authentication.Scheme = strings.TrimSpace(route.Authentication.Scheme)
	if route.ID == "" || route.Protocol == "" || route.LocalPath == "" || route.UpstreamURL == "" {
		return Route{}, fmt.Errorf("model route id, protocol, localPath, and upstreamURL are required")
	}
	localPath, err := url.Parse(route.LocalPath)
	if err != nil || route.LocalPath == "/" || path.Clean(route.LocalPath) != route.LocalPath || !strings.HasPrefix(route.LocalPath, "/") || strings.HasPrefix(route.LocalPath, "//") || strings.Contains(route.LocalPath, "\\") || localPath.IsAbs() || localPath.Host != "" || localPath.RawPath != "" || localPath.RawQuery != "" || localPath.Fragment != "" {
		return Route{}, fmt.Errorf("model route %q has invalid localPath", route.ID)
	}
	parsed, err := url.Parse(route.UpstreamURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.Fragment != "" || unsafeUpstreamPath(parsed.Path) || hasCredentialQuery(parsed.RawQuery) {
		return Route{}, fmt.Errorf("model route %q has invalid upstreamURL", route.ID)
	}
	switch route.Authentication.Type {
	case "none":
		if route.Authentication.CredentialRef != "" || route.Authentication.Header != "" || route.Authentication.Scheme != "" {
			return Route{}, fmt.Errorf("model route %q none authentication cannot configure credentials or headers", route.ID)
		}
	case "static-header":
		if route.Authentication.CredentialRef == "" || route.Authentication.Header == "" {
			return Route{}, fmt.Errorf("model route %q static-header authentication requires credentialRef and header", route.ID)
		}
		if route.Authentication.CredentialRef == "." || route.Authentication.CredentialRef == ".." || filepath.Base(route.Authentication.CredentialRef) != route.Authentication.CredentialRef {
			return Route{}, fmt.Errorf("model route %q has invalid credentialRef", route.ID)
		}
		if textproto.CanonicalMIMEHeaderKey(route.Authentication.Header) == "" {
			return Route{}, fmt.Errorf("model route %q has invalid authentication header", route.ID)
		}
		if strings.ContainsAny(route.Authentication.Scheme, " \t\r\n") {
			return Route{}, fmt.Errorf("model route %q has invalid authentication scheme", route.ID)
		}
	default:
		return Route{}, fmt.Errorf("model route %q has unsupported authentication type %q", route.ID, route.Authentication.Type)
	}
	route.CompatibleHarnesses = normalizedUnique(route.CompatibleHarnesses)
	route.AllowedModels = normalizedUnique(route.AllowedModels)
	if len(route.CompatibleHarnesses) == 0 || len(route.AllowedModels) == 0 || route.DefaultModel == "" {
		return Route{}, fmt.Errorf("model route %q requires compatibleHarnesses, defaultModel, and allowedModels", route.ID)
	}
	if !contains(route.AllowedModels, route.DefaultModel) {
		return Route{}, fmt.Errorf("model route %q defaultModel is not allowed", route.ID)
	}
	return route, nil
}

func unsafeUpstreamPath(value string) bool {
	if strings.Contains(value, "\\") || strings.Contains(value, "//") {
		return true
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func hasCredentialQuery(rawQuery string) bool {
	if rawQuery == "" {
		return false
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return true
	}
	for key := range values {
		normalized := strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(strings.TrimSpace(key)))
		switch {
		case normalized == "key", normalized == "apikey", normalized == "token", normalized == "auth", normalized == "sig", normalized == "sas":
			return true
		case strings.Contains(normalized, "credential"), strings.Contains(normalized, "secret"):
			return true
		case strings.Contains(normalized, "signature"), strings.Contains(normalized, "authorization"):
			return true
		case strings.Contains(normalized, "password"), strings.HasSuffix(normalized, "token"):
			return true
		case strings.Contains(normalized, "apikey"), strings.Contains(normalized, "accesskey"), strings.HasSuffix(normalized, "subscriptionkey"):
			return true
		}
	}
	return false
}

func routeRevision(route Route) (string, error) {
	encoded, err := json.Marshal(route)
	if err != nil {
		return "", fmt.Errorf("encode model route revision: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func normalizedUnique(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	sort.Strings(normalized)
	return normalized
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func protocolCompatible(harness, protocol string) bool {
	switch harness {
	case "claude-code":
		return protocol == "anthropic-messages"
	case "pi":
		return protocol == "openai-chat-completions"
	default:
		return false
	}
}
