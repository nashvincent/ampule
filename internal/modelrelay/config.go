package modelrelay

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ampule-project/ampule/internal/modelaccess"
)

const (
	defaultRoutesPath    = "/etc/ampule/model-routes.json"
	defaultListenAddress = "172.16.0.1:18083"
	defaultControlSocket = "/run/ampule/model-relay.sock"
)

// Config contains only node-local relay configuration. Route credential values
// are read from CredentialsDirectory and are never part of the route catalog.
type Config struct {
	Catalog               *modelaccess.Catalog
	ListenAddress         string
	ControlSocket         string
	CredentialsDirectory  string
	RequireHTTPSUpstreams bool
}

func LoadConfig() (Config, error) {
	routesPath := envOr("AMPULE_MODEL_ROUTES_PATH", defaultRoutesPath)
	catalog, err := modelaccess.Load(routesPath)
	if err != nil {
		return Config{}, err
	}
	config := Config{
		Catalog:              catalog,
		ListenAddress:        envOr("AMPULE_MODEL_RELAY_LISTEN", defaultListenAddress),
		ControlSocket:        envOr("AMPULE_MODEL_RELAY_CONTROL_SOCKET", defaultControlSocket),
		CredentialsDirectory: os.Getenv("CREDENTIALS_DIRECTORY"),
	}
	if raw := os.Getenv("AMPULE_MODEL_RELAY_REQUIRE_HTTPS_UPSTREAMS"); raw != "" {
		requireHTTPS, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("AMPULE_MODEL_RELAY_REQUIRE_HTTPS_UPSTREAMS must be true or false")
		}
		config.RequireHTTPSUpstreams = requireHTTPS
	}
	if err := config.Validate(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func (c Config) Validate() error {
	if c.Catalog == nil {
		return fmt.Errorf("model-route catalog is required")
	}
	if c.RequireHTTPSUpstreams {
		if err := c.Catalog.RequireHTTPSUpstreams(); err != nil {
			return err
		}
	}
	host, port, err := net.SplitHostPort(c.ListenAddress)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("model relay listen address must be an explicit host and port: %q", c.ListenAddress)
	}
	address := net.ParseIP(strings.Trim(host, "[]"))
	if address == nil || address.IsUnspecified() {
		return fmt.Errorf("model relay listen address must use a concrete IP: %q", c.ListenAddress)
	}
	if !filepath.IsAbs(c.ControlSocket) {
		return fmt.Errorf("model relay control socket must be an absolute path: %q", c.ControlSocket)
	}
	if c.CredentialsDirectory != "" && !filepath.IsAbs(c.CredentialsDirectory) {
		return fmt.Errorf("credentials directory must be an absolute path: %q", c.CredentialsDirectory)
	}
	return nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
