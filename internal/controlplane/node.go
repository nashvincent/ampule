package controlplane

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
)

const nodeIncarnationHeader = "X-Ampule-Node-Incarnation"

func nodeIncarnation(r *http.Request) (string, error) {
	value := r.Header.Get(nodeIncarnationHeader)
	if value == "" || len(value) > 128 {
		return "", errors.New("node incarnation header is required")
	}
	return value, nil
}

func (s *Server) registerNode(w http.ResponseWriter, r *http.Request) {
	incarnation, err := nodeIncarnation(r)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", err.Error())
		return
	}
	var registration postgres.NodeRegistration
	if !decodeJSON(w, r, &registration) {
		return
	}
	if registration.IncarnationID != incarnation {
		writeProblem(w, http.StatusConflict, "Node incarnation mismatch", "registration and header incarnation must match")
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
	writeJSON(w, http.StatusOK, map[string]string{"status": "registered"})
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
	var body struct {
		Error string `json:"error"`
	}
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
	writeJSON(w, http.StatusAccepted, map[string]int64{"sequence": sequence})
}

func (s *Server) checkpointResult(w http.ResponseWriter, r *http.Request) {
	incarnation, incarnationErr := nodeIncarnation(r)
	if incarnationErr != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid node incarnation", incarnationErr.Error())
		return
	}
	var envelope struct {
		State string `json:"state"`
	}
	payload, ok := readRawJSON(w, r)
	if !ok {
		return
	}
	if err := json.Unmarshal(payload, &envelope); err != nil || envelope.State == "" {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid checkpoint result", "state is required")
		return
	}
	nodeID := r.PathValue("node_id")
	attemptID := r.PathValue("attempt_id")
	checkpointID := r.PathValue("checkpoint_id")
	var err error
	switch envelope.State {
	case "committed":
		var commit postgres.CheckpointCommit
		if err = json.Unmarshal(payload, &commit); err == nil {
			err = s.store.CommitCheckpoint(r.Context(), nodeID, incarnation, attemptID, checkpointID, commit)
		}
	case "failed":
		var failure postgres.CheckpointFailure
		if err = json.Unmarshal(payload, &failure); err == nil {
			err = s.store.FailCheckpoint(r.Context(), nodeID, incarnation, attemptID, checkpointID, failure)
		}
	default:
		err = errors.New("state must be committed or failed")
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
