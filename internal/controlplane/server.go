package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/ampule-project/ampule/internal/capacity"
	"github.com/ampule-project/ampule/internal/modelaccess"
	"github.com/ampule-project/ampule/internal/nodeauth"
	"github.com/ampule-project/ampule/internal/operatorauth"
	"github.com/ampule-project/ampule/internal/store/postgres"
	"github.com/ampule-project/ampule/internal/telemetry"
)

const maxBodyBytes = 1 << 20

var executionPoolNamePattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$`)

type Server struct {
	store                    *postgres.Store
	logger                   *slog.Logger
	modelRoutes              *modelaccess.Catalog
	metrics                  *telemetry.ControlMetrics
	nodeAuth                 *nodeauth.Service
	operatorCredential       *operatorauth.Credential
	nodePoolAuthorizer       func(context.Context, string, string, string) error
	operatorNodeList         func(context.Context, string, int, []capacity.NodeInventoryTarget) (capacity.NodeInventory, error)
	operatorNodeRetire       func(context.Context, string, string) error
	operatorNodeOffline      func(context.Context, string, string) error
	operatorNodeFence        func(context.Context, string, string, string, string) error
	nodeEnrollmentAuthorizer func(context.Context, string, string, string, string) error
	operatorAWSFleetPolicy   func(string) (capacity.AWSFleetPolicyIdentity, bool)
	defaultExecutionPool     string
	maxRequestRuntime        time.Duration
}

func New(store *postgres.Store, logger *slog.Logger, modelRoutes *modelaccess.Catalog) *Server {
	server := &Server{
		store: store, logger: logger, modelRoutes: modelRoutes, metrics: telemetry.NewControl(store),
		defaultExecutionPool: "local", maxRequestRuntime: time.Hour,
	}
	if store != nil {
		server.operatorNodeList = store.ListExecutionNodes
		server.operatorNodeRetire = store.RetireExecutionNode
		server.operatorNodeOffline = store.OfflineRetiredExecutionNode
		server.operatorNodeFence = store.FenceExecutionNodeTermination
		server.nodeEnrollmentAuthorizer = store.AuthorizeNodeEnrollment
	}
	return server
}

func (s *Server) SetExecutionLimits(maxOutputBytes, maxOutputEvents int64, maxRuntime time.Duration) error {
	if s == nil || s.store == nil || maxRuntime <= 0 {
		return fmt.Errorf("execution limits require a store and a positive runtime")
	}
	if err := s.store.SetNativeOutputLimits(maxOutputBytes, maxOutputEvents); err != nil {
		return err
	}
	s.maxRequestRuntime = maxRuntime
	return nil
}

// SetDefaultExecutionPool configures the server-owned placement target used
// for newly created sessions. It is startup configuration, not a caller-owned
// field in the public session API.
func (s *Server) SetDefaultExecutionPool(pool string) error {
	if s == nil || !executionPoolNamePattern.MatchString(pool) {
		return fmt.Errorf("default execution pool must be a valid Kubernetes name")
	}
	s.defaultExecutionPool = pool
	return nil
}

func NewAuthenticated(store *postgres.Store, logger *slog.Logger, modelRoutes *modelaccess.Catalog, auth *nodeauth.Service, operatorCredentials ...*operatorauth.Credential) *Server {
	server := New(store, logger, modelRoutes)
	server.nodeAuth = auth
	server.nodePoolAuthorizer = store.AuthorizeNodePoolIfRegistered
	if auth != nil {
		server.operatorAWSFleetPolicy = auth.AWSFleetPolicyIdentity
	}
	if len(operatorCredentials) != 0 {
		server.operatorCredential = operatorCredentials[0]
	}
	return server
}

func (s *Server) Handler() http.Handler {
	return s.PublicHandler()
}

func (s *Server) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /v1/harnesses", s.listHarnesses)
	mux.HandleFunc("POST /v1/sessions", s.createSession)
	mux.HandleFunc("GET /v1/sessions/{session_id}", s.getSession)
	mux.HandleFunc("POST /v1/sessions/{session_id}/requests", s.createRequest)
	mux.HandleFunc("GET /v1/sessions/{session_id}/requests", s.listRequests)
	mux.HandleFunc("GET /v1/sessions/{session_id}/requests/{request_id}", s.getRequest)
	mux.HandleFunc("POST /v1/sessions/{session_id}/requests/{request_id}/input", s.sendInput)
	mux.HandleFunc("POST /v1/sessions/{session_id}/requests/{request_id}/cancel", s.cancelRequest)
	mux.HandleFunc("GET /v1/sessions/{session_id}/stream", s.streamSession)
	mux.HandleFunc("POST /v1/sessions/{session_id}/pause", s.pauseSession)
	mux.HandleFunc("POST /v1/sessions/{session_id}/resume", s.resumeSession)
	return requestLogger(s.logger, mux)
}

func (s *Server) NodeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("POST /internal/v1/nodes/enrollment-challenges", requireNodeProtocol(s.issueNodeEnrollmentChallenge))
	mux.HandleFunc("POST /internal/v1/nodes/enroll", requireNodeProtocol(s.enrollNode))
	mux.HandleFunc("POST /internal/v1/nodes/register", requireNodeProtocol(s.requireNodeCredential(s.registerNode)))
	mux.HandleFunc("POST /internal/v1/nodes/{node_id}/heartbeat", requireNodeProtocol(s.requireNodeCredential(s.heartbeatNode)))
	mux.HandleFunc("POST /internal/v1/nodes/{node_id}/drain", requireNodeProtocol(s.requireNodeCredential(s.drainNode)))
	mux.HandleFunc("POST /internal/v1/nodes/{node_id}/offline", requireNodeProtocol(s.requireNodeCredential(s.offlineNode)))
	mux.HandleFunc("GET /internal/v1/nodes/{node_id}/commands", requireNodeProtocol(s.requireNodeCredential(s.claimCommand)))
	mux.HandleFunc("POST /internal/v1/nodes/{node_id}/commands/{command_id}/ack", requireNodeProtocol(s.requireNodeCredential(s.ackCommand)))
	mux.HandleFunc("POST /internal/v1/nodes/{node_id}/attempts/{attempt_id}/events", requireNodeProtocol(s.requireNodeCredential(s.appendEvent)))
	mux.HandleFunc("PUT /internal/v1/nodes/{node_id}/attempts/{attempt_id}/checkpoints/{checkpoint_id}", requireNodeProtocol(s.requireNodeCredential(s.checkpointResult)))
	return requestLogger(s.logger, mux)
}

func (s *Server) OpsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	if s.metrics != nil {
		mux.Handle("GET /metrics", s.metrics.Handler())
	}
	mux.HandleFunc("GET /internal/v1/capacity/demand", s.capacityDemand)
	mux.HandleFunc("POST /internal/v1/capacity/node-inventory", s.requireOperatorCredential(s.operatorNodeInventory))
	mux.HandleFunc("POST /internal/v1/capacity/node-actions", s.requireOperatorCredential(s.operatorNodeAction))
	mux.HandleFunc("GET /internal/v1/capacity/aws-fleet-policy", s.requireOperatorCredential(s.operatorAWSFleetPolicyIdentity))
	return requestLogger(s.logger, mux)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "product": "ampule"})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ready(r.Context()); err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "PostgreSQL is unavailable", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) listHarnesses(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": []map[string]any{
		{"id": "raw-process", "display_name": "Raw Linux process", "available": true},
		{"id": "claude-code", "display_name": "Claude Code", "available": true, "native_stream": "jsonl", "durable_session": true},
		{"id": "codex", "display_name": "Codex", "available": false, "planned_milestone": "M2"},
		{"id": "pi", "display_name": "Pi coding agent", "available": true, "native_stream": "jsonl", "durable_session": true},
	}})
}
