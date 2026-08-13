package controlplane

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
)

func (s *Server) registerNode(w http.ResponseWriter, r *http.Request) {
	var registration postgres.NodeRegistration
	if !decodeJSON(w, r, &registration) {
		return
	}
	if err := s.store.RegisterNode(r.Context(), registration); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid node registration", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "registered"})
}

func (s *Server) claimCommand(w http.ResponseWriter, r *http.Request) {
	deadline := time.Now().Add(20 * time.Second)
	for {
		command, err := s.store.ClaimCommand(r.Context(), r.PathValue("node_id"))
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
	if err := s.store.AckCommand(r.Context(), r.PathValue("node_id"), commandID, body.Error); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) appendEvent(w http.ResponseWriter, r *http.Request) {
	payload, ok := readRawJSON(w, r)
	if !ok {
		return
	}
	sequence, err := s.store.AppendNativeEvent(r.Context(), r.PathValue("node_id"), r.PathValue("attempt_id"), payload)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int64{"sequence": sequence})
}
