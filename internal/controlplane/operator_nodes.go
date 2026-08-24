package controlplane

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ampule-project/ampule/internal/capacity"
	"github.com/ampule-project/ampule/internal/store/postgres"
)

func (s *Server) requireOperatorCredential(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		values := r.Header.Values("Authorization")
		if len(values) != 1 || s.operatorCredential == nil || s.operatorCredential.Authenticate(values[0]) != nil {
			writeProblem(w, http.StatusUnauthorized, "Unauthorized", "operator credential is required")
			return
		}
		next(w, r)
	}
}

func (s *Server) operatorNodeInventory(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	pool := query.Get("execution_pool")
	targetNodeIDs := query["target_node_id"]
	targetIncarnationIDs := query["target_incarnation_id"]
	targetSupplied := len(targetNodeIDs) != 0 || len(targetIncarnationIDs) != 0
	wantFields := 1
	if targetSupplied {
		wantFields = 3
	}
	if len(query) != wantFields || len(query["execution_pool"]) != 1 || !validOperatorIdentity(pool) ||
		(targetSupplied && (len(targetNodeIDs) == 0 || len(targetNodeIDs) != len(targetIncarnationIDs) ||
			len(targetNodeIDs) > postgres.MaxNodeInventoryRows)) {
		writeProblem(w, http.StatusBadRequest, "Invalid execution pool", "execution_pool must be supplied exactly once")
		return
	}
	targets := make([]capacity.NodeInventoryTarget, 0, len(targetNodeIDs))
	seen := make(map[string]struct{}, len(targetNodeIDs))
	for index, nodeID := range targetNodeIDs {
		incarnationID := targetIncarnationIDs[index]
		if !validOperatorIdentity(nodeID) || (incarnationID != "" && !validOperatorIdentity(incarnationID)) {
			writeProblem(w, http.StatusBadRequest, "Invalid execution pool", "node inventory targets are invalid")
			return
		}
		key := nodeID + "\x00" + incarnationID
		if _, exists := seen[key]; exists {
			writeProblem(w, http.StatusBadRequest, "Invalid execution pool", "node inventory targets must be unique")
			return
		}
		seen[key] = struct{}{}
		targets = append(targets, capacity.NodeInventoryTarget{NodeID: nodeID, IncarnationID: incarnationID})
	}
	if s.operatorNodeList == nil {
		writeProblem(w, http.StatusServiceUnavailable, "Node inventory is unavailable", "node inventory is not configured")
		return
	}
	inventory, err := s.operatorNodeList(r.Context(), pool, postgres.MaxNodeInventoryRows, targets)
	if err != nil {
		writeProblem(w, http.StatusServiceUnavailable, "Node inventory is unavailable", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, inventory)
}

func (s *Server) operatorNodeAction(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var request capacity.NodeActionRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if !validOperatorIdentity(request.NodeID) || !request.Action.Valid() ||
		(request.Action != capacity.NodeActionFenceTermination && !validOperatorIdentity(request.IncarnationID)) ||
		(request.Action == capacity.NodeActionFenceTermination && (!validOperatorIdentity(request.Pool) || !validOperatorIdentity(request.ProviderInstanceID) ||
			(request.IncarnationID != "" && !validOperatorIdentity(request.IncarnationID)))) {
		writeProblem(w, http.StatusBadRequest, "Invalid node action", "node_id, incarnation_id, and a supported action are required")
		return
	}
	var err error
	switch request.Action {
	case capacity.NodeActionRetire:
		if s.operatorNodeRetire == nil {
			err = errors.New("node retirement is not configured")
		} else {
			err = s.operatorNodeRetire(r.Context(), request.NodeID, request.IncarnationID)
		}
	case capacity.NodeActionOffline:
		if s.operatorNodeOffline == nil {
			err = errors.New("node offline transition is not configured")
		} else {
			err = s.operatorNodeOffline(r.Context(), request.NodeID, request.IncarnationID)
		}
	case capacity.NodeActionFenceTermination:
		if s.operatorNodeFence == nil {
			err = errors.New("node termination fencing is not configured")
		} else {
			err = s.operatorNodeFence(r.Context(), request.NodeID, request.IncarnationID, request.Pool, request.ProviderInstanceID)
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, postgres.ErrNotFound):
			writeProblem(w, http.StatusNotFound, "Execution node not found", "the execution node does not exist")
		case errors.Is(err, postgres.ErrStaleIncarnation), errors.Is(err, postgres.ErrConflict):
			writeProblem(w, http.StatusConflict, "Node action was fenced", "the node incarnation or lifecycle state does not permit this action")
		default:
			writeProblem(w, http.StatusServiceUnavailable, "Node action is unavailable", err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) operatorAWSFleetPolicyIdentity(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	pool := query.Get("execution_pool")
	if len(query) != 1 || len(query["execution_pool"]) != 1 || !validOperatorIdentity(pool) {
		writeProblem(w, http.StatusBadRequest, "Invalid execution pool", "execution_pool must be supplied exactly once")
		return
	}
	if s.operatorAWSFleetPolicy == nil {
		writeProblem(w, http.StatusNotFound, "AWS fleet policy not found", "the execution pool has no configured AWS fleet policy")
		return
	}
	identity, ok := s.operatorAWSFleetPolicy(pool)
	if !ok {
		writeProblem(w, http.StatusNotFound, "AWS fleet policy not found", "the execution pool has no configured AWS fleet policy")
		return
	}
	writeJSON(w, http.StatusOK, identity)
}

func validOperatorIdentity(value string) bool {
	return strings.TrimSpace(value) != "" && len(value) <= 128 && !strings.ContainsAny(value, "\r\n\x00")
}
