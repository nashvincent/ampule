package controlplane

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

const nodeIncarnationHeader = nodev1.IncarnationHeader

func nodeIncarnation(r *http.Request) (string, error) {
	values := r.Header.Values(nodeIncarnationHeader)
	if len(values) != 1 {
		return "", errors.New("exactly one node incarnation header is required")
	}
	value := values[0]
	if value == "" || len(value) > 128 {
		return "", errors.New("node incarnation header is required")
	}
	return value, nil
}

func (s *Server) registerNode(w http.ResponseWriter, r *http.Request) {
	identity, err := authenticatedNodeIdentity(r.Context())
	if err != nil {
		rejectNodeCredential(w)
		return
	}
	incarnation, err := nodeIncarnation(r)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", err.Error())
		return
	}
	var registration nodev1.RegisterRequest
	if !decodeJSON(w, r, &registration) {
		return
	}
	if err := registration.Validate(); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid node registration", err.Error())
		return
	}
	if registration.IncarnationID != incarnation {
		writeProblem(w, http.StatusConflict, "Node incarnation mismatch", "registration and header incarnation must match")
		return
	}
	if registration.ID != identity.NodeID || registration.Pool != identity.Pool || registration.IncarnationID != identity.IncarnationID {
		rejectNodeCredential(w)
		return
	}
	if err := s.store.RegisterNode(r.Context(), registration); err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			writeStoreError(w, err)
			return
		}
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid node registration", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, nodev1.RegisterResponse{Status: "registered", ProtocolVersion: nodev1.Version})
}

func (s *Server) heartbeatNode(w http.ResponseWriter, r *http.Request) {
	incarnation, err := nodeIncarnation(r)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", err.Error())
		return
	}
	if err := s.store.HeartbeatNode(r.Context(), r.PathValue("node_id"), incarnation); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) drainNode(w http.ResponseWriter, r *http.Request) {
	incarnation, err := nodeIncarnation(r)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", err.Error())
		return
	}
	if err := s.store.DrainNode(r.Context(), r.PathValue("node_id"), incarnation); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) offlineNode(w http.ResponseWriter, r *http.Request) {
	incarnation, err := nodeIncarnation(r)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", err.Error())
		return
	}
	if err := s.store.OfflineNode(r.Context(), r.PathValue("node_id"), incarnation); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) claimCommand(w http.ResponseWriter, r *http.Request) {
	incarnation, incarnationErr := nodeIncarnation(r)
	if incarnationErr != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", incarnationErr.Error())
		return
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		command, err := s.store.ClaimCommand(r.Context(), r.PathValue("node_id"), incarnation)
		if err == nil {
			writeJSON(w, http.StatusOK, command)
			return
		}
		if !errors.Is(err, postgres.ErrNoWork) {
			writeStoreError(w, err)
			return
		}
		if time.Now().After(deadline) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Server) ackCommand(w http.ResponseWriter, r *http.Request) {
	incarnation, incarnationErr := nodeIncarnation(r)
	if incarnationErr != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", incarnationErr.Error())
		return
	}
	commandID, err := strconv.ParseInt(r.PathValue("command_id"), 10, 64)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid command ID", err.Error())
		return
	}
	var body nodev1.AckRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := s.store.AckCommand(r.Context(), r.PathValue("node_id"), incarnation, commandID, body.Error); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) appendEvent(w http.ResponseWriter, r *http.Request) {
	incarnation, incarnationErr := nodeIncarnation(r)
	if incarnationErr != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", incarnationErr.Error())
		return
	}
	payload, ok := readRawJSON(w, r)
	if !ok {
		return
	}
	sequence, err := s.store.AppendNativeEvent(r.Context(), r.PathValue("node_id"), incarnation, r.PathValue("attempt_id"), payload)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, nodev1.EventAccepted{Sequence: sequence})
}

func (s *Server) checkpointResult(w http.ResponseWriter, r *http.Request) {
	incarnation, incarnationErr := nodeIncarnation(r)
	if incarnationErr != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", incarnationErr.Error())
		return
	}
	var result nodev1.CheckpointResult
	if !decodeJSON(w, r, &result) {
		return
	}
	if err := result.Validate(); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid checkpoint result", err.Error())
		return
	}
	nodeID := r.PathValue("node_id")
	attemptID := r.PathValue("attempt_id")
	checkpointID := r.PathValue("checkpoint_id")
	var err error
	switch result.State {
	case "committed":
		err = s.store.CommitCheckpoint(r.Context(), nodeID, incarnation, attemptID, checkpointID, postgres.CheckpointCommit{
			Generation: result.Generation, WorkspaceManifestDigest: result.WorkspaceManifestDigest,
			WorkspaceManifestKey: result.WorkspaceManifestKey, WorkspaceObjectDigest: result.WorkspaceObjectDigest,
			WorkspaceObjectSizeBytes: result.WorkspaceObjectSizeBytes,
		})
	case "failed":
		err = s.store.FailCheckpoint(r.Context(), nodeID, incarnation, attemptID, checkpointID, postgres.CheckpointFailure{
			Generation: result.Generation, FailureCode: result.FailureCode,
		})
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
