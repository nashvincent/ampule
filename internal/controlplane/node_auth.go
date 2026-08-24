package controlplane

import (
	"context"
	"errors"
	"net/http"

	"github.com/ampule-project/ampule/internal/nodeauth"
	"github.com/ampule-project/ampule/internal/store/postgres"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

type nodeIdentityContextKey struct{}

func (s *Server) issueNodeEnrollmentChallenge(w http.ResponseWriter, r *http.Request) {
	if s.nodeAuth == nil {
		writeProblem(w, http.StatusServiceUnavailable, "Node enrollment unavailable", "node authentication is not configured")
		return
	}
	incarnation, err := nodeIncarnation(r)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", err.Error())
		return
	}
	var request nodev1.ChallengeRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if err := request.Validate(); err != nil || request.IncarnationID != incarnation {
		writeProblem(w, http.StatusUnauthorized, "Node enrollment rejected", "node identity proof was rejected")
		return
	}
	response, err := s.nodeAuth.IssueChallenge(r.Context(), request)
	if err != nil {
		if errors.Is(err, nodeauth.ErrEnrollmentUnavailable) {
			writeProblem(w, http.StatusServiceUnavailable, "Node enrollment unavailable", "node identity could not be verified")
			return
		}
		writeProblem(w, http.StatusUnauthorized, "Node enrollment rejected", "node identity proof was rejected")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, response)
}

func (s *Server) enrollNode(w http.ResponseWriter, r *http.Request) {
	if s.nodeAuth == nil {
		writeProblem(w, http.StatusServiceUnavailable, "Node enrollment unavailable", "node authentication is not configured")
		return
	}
	incarnation, err := nodeIncarnation(r)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", err.Error())
		return
	}
	var request nodev1.EnrollRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if err := request.Validate(); err != nil || request.IncarnationID != incarnation {
		writeProblem(w, http.StatusUnauthorized, "Node enrollment rejected", "node identity proof was rejected")
		return
	}
	bootstrap := ""
	switch request.Attestation.Type {
	case nodev1.AttestationLocalPSK:
		values := r.Header.Values("Authorization")
		if len(values) != 1 {
			writeProblem(w, http.StatusUnauthorized, "Node enrollment rejected", "node identity proof was rejected")
			return
		}
		bootstrap, err = nodeauth.ParseBootstrapAuthorization(values[0])
		if err != nil {
			writeProblem(w, http.StatusUnauthorized, "Node enrollment rejected", "node identity proof was rejected")
			return
		}
	}
	response, err := s.nodeAuth.EnrollAuthorized(r.Context(), request, bootstrap, s.nodeEnrollmentAuthorizer)
	if err != nil {
		if errors.Is(err, nodeauth.ErrEnrollmentUnavailable) {
			writeProblem(w, http.StatusServiceUnavailable, "Node enrollment unavailable", "node identity could not be verified")
			return
		}
		writeProblem(w, http.StatusUnauthorized, "Node enrollment rejected", "node identity proof was rejected")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) requireNodeCredential(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.nodeAuth == nil {
			writeProblem(w, http.StatusServiceUnavailable, "Node authentication unavailable", "node authentication is not configured")
			return
		}
		authorization := r.Header.Values("Authorization")
		if len(authorization) != 1 {
			rejectNodeCredential(w)
			return
		}
		identity, err := s.nodeAuth.Authenticate(authorization[0])
		if err != nil {
			rejectNodeCredential(w)
			return
		}
		incarnation, err := nodeIncarnation(r)
		if err != nil || identity.IncarnationID != incarnation {
			rejectNodeCredential(w)
			return
		}
		if nodeID := r.PathValue("node_id"); nodeID != "" {
			if nodeID != identity.NodeID {
				rejectNodeCredential(w)
				return
			}
			if s.nodePoolAuthorizer == nil {
				writeProblem(w, http.StatusServiceUnavailable, "Node authorization unavailable", "node pool authorization is not configured")
				return
			}
			if err := s.nodePoolAuthorizer(r.Context(), nodeID, identity.IncarnationID, identity.Pool); err != nil {
				if errors.Is(err, postgres.ErrConflict) {
					rejectNodeCredential(w)
					return
				}
				writeProblem(w, http.StatusServiceUnavailable, "Node authorization unavailable", "node identity could not be authorized")
				return
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), nodeIdentityContextKey{}, identity))
		next(w, r)
	}
}

func authenticatedNodeIdentity(ctx context.Context) (nodeauth.Identity, error) {
	identity, ok := ctx.Value(nodeIdentityContextKey{}).(nodeauth.Identity)
	if !ok {
		return nodeauth.Identity{}, errors.New("authenticated node identity is absent")
	}
	return identity, nil
}

func rejectNodeCredential(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="ampule-node-api"`)
	writeProblem(w, http.StatusUnauthorized, "Invalid node credential", "a valid node credential is required")
}
