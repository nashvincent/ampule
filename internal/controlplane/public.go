package controlplane

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/identity"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	token, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Harness    string          `json:"harness"`
		ModelRoute json.RawMessage `json:"model_route"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Harness != "raw-process" && body.Harness != "pi" && body.Harness != "claude-code" {
		writeProblem(w, http.StatusUnprocessableEntity, "Unsupported harness", "supported harnesses are raw-process, pi, and claude-code")
		return
	}
	requestedRoute := ""
	if body.ModelRoute != nil {
		var routeValue string
		if string(body.ModelRoute) == "null" || json.Unmarshal(body.ModelRoute, &routeValue) != nil {
			writeProblem(w, http.StatusUnprocessableEntity, "Invalid model route", "model_route must be a string when provided")
			return
		}
		requestedRoute = strings.TrimSpace(routeValue)
		if requestedRoute == "" {
			writeProblem(w, http.StatusUnprocessableEntity, "Invalid model route", "model_route must be non-empty when provided")
			return
		}
	}
	binding, err := s.modelRoutes.Resolve(body.Harness, requestedRoute)
	if err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid model route", err.Error())
		return
	}
	id, err := identity.New("ses")
	if err != nil {
		writeError(w, err)
		return
	}
	session, err := s.store.CreateSessionInPool(r.Context(), id, token, body.Harness, s.defaultExecutionPool, binding)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, session)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.store.GetSession(r.Context(), r.PathValue("session_id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) createRequest(w http.ResponseWriter, r *http.Request) {
	token, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Input json.RawMessage `json:"input"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	session, err := s.store.GetSession(r.Context(), r.PathValue("session_id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	if err := validateHarnessInput(session.Harness, body.Input); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Invalid harness input", err.Error())
		return
	}
	if err := validateRequestedModel(session, body.Input); err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, "Model is not allowed", err.Error())
		return
	}
	id, err := identity.New("req")
	if err != nil {
		writeError(w, err)
		return
	}
	request, err := s.store.CreateRequest(r.Context(), id, r.PathValue("session_id"), token, body.Input)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, request)
}

func validateRequestedModel(session domain.AgentSession, input json.RawMessage) error {
	if session.ModelBinding == nil || session.Harness == "raw-process" {
		return nil
	}
	var requested struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(input, &requested); err != nil || requested.Model == "" {
		return nil
	}
	for _, allowed := range session.ModelBinding.AllowedModels {
		if requested.Model == allowed {
			return nil
		}
	}
	return fmt.Errorf("model %q is not allowed by model route %q", requested.Model, session.ModelBinding.RouteID)
}

func validateHarnessInput(harness string, raw json.RawMessage) error {
	switch harness {
	case "raw-process":
		return validateRawProcessInput(raw)
	case "pi":
		return validatePiInput(raw)
	case "claude-code":
		return validateClaudeCodeInput(raw)
	default:
		return fmt.Errorf("unsupported harness %q", harness)
	}
}

func validateClaudeCodeInput(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return errors.New("Claude Code input must be an object")
	}
	for name := range fields {
		switch name {
		case "message", "model":
		default:
			return fmt.Errorf("Claude Code input contains unknown field %q", name)
		}
	}

	var input struct {
		Message string `json:"message"`
		Model   string `json:"model"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return errors.New("Claude Code input must be an object")
	}
	if strings.TrimSpace(input.Message) == "" {
		return errors.New("Claude Code input requires a non-empty message")
	}
	if strings.IndexByte(input.Message, 0) >= 0 {
		return errors.New("message must not contain NUL bytes")
	}
	if encodedModel, provided := fields["model"]; provided {
		var modelValue any
		if err := json.Unmarshal(encodedModel, &modelValue); err != nil {
			return errors.New("model must be a string")
		}
		if _, ok := modelValue.(string); !ok {
			return errors.New("model must be a string")
		}
		if strings.TrimSpace(input.Model) == "" {
			return errors.New("model must be non-empty when provided")
		}
		if strings.IndexByte(input.Model, 0) >= 0 {
			return errors.New("model must not contain NUL bytes")
		}
	}
	return nil
}

func validatePiInput(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return errors.New("Pi input must be an object")
	}
	for name := range fields {
		switch name {
		case "message", "model", "thinking":
		default:
			return fmt.Errorf("Pi input contains unknown field %q", name)
		}
	}

	var input struct {
		Message  string `json:"message"`
		Model    string `json:"model"`
		Thinking string `json:"thinking"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return errors.New("Pi input must be an object")
	}
	if strings.TrimSpace(input.Message) == "" {
		return errors.New("Pi input requires a non-empty message")
	}
	for label, value := range map[string]string{"message": input.Message, "model": input.Model} {
		if strings.IndexByte(value, 0) >= 0 {
			return fmt.Errorf("%s must not contain NUL bytes", label)
		}
	}
	if input.Thinking != "" {
		valid := map[string]bool{"off": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
		if !valid[input.Thinking] {
			return errors.New("thinking must be one of off, minimal, low, medium, high, xhigh, or max")
		}
	}
	return nil
}

func (s *Server) getRequest(w http.ResponseWriter, r *http.Request) {
	request, err := s.store.GetRequest(r.Context(), r.PathValue("session_id"), r.PathValue("request_id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, request)
}

func (s *Server) listRequests(w http.ResponseWriter, r *http.Request) {
	requests, err := s.store.ListRequests(r.Context(), r.PathValue("session_id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": requests})
}

func (s *Server) sendInput(w http.ResponseWriter, r *http.Request) {
	token, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Data string `json:"data_utf8"`
		EOF  bool   `json:"eof"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	kind := string(nodev1.CommandRequestInput)
	payload, _ := json.Marshal(nodev1.RequestInput{DataUTF8: body.Data})
	if body.EOF {
		kind = string(nodev1.CommandRequestInputEOF)
		payload = []byte(`{}`)
	}
	if err := s.store.QueueControl(r.Context(), r.PathValue("session_id"), r.PathValue("request_id"), token, kind, payload); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) cancelRequest(w http.ResponseWriter, r *http.Request) {
	token, ok := requireIdempotencyKey(w, r)
	if !ok {
		return
	}
	if err := s.store.QueueControl(r.Context(), r.PathValue("session_id"), r.PathValue("request_id"), token, string(nodev1.CommandAttemptStop), json.RawMessage(`{}`)); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) pauseSession(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireIdempotencyKey(w, r); !ok {
		return
	}
	session, err := s.store.SetSessionPaused(r.Context(), r.PathValue("session_id"), true)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) resumeSession(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireIdempotencyKey(w, r); !ok {
		return
	}
	session, err := s.store.SetSessionPaused(r.Context(), r.PathValue("session_id"), false)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) streamSession(w http.ResponseWriter, r *http.Request) {
	if _, err := s.store.GetSession(r.Context(), r.PathValue("session_id")); err != nil {
		writeStoreError(w, err)
		return
	}
	afterText := r.URL.Query().Get("cursor")
	if afterText == "" {
		afterText = r.Header.Get("Last-Event-ID")
	}
	after, _ := strconv.ParseInt(afterText, 10, 64)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeProblem(w, http.StatusInternalServerError, "Streaming unsupported", "response writer cannot flush")
		return
	}
	keepalive := time.NewTicker(10 * time.Second)
	poll := time.NewTicker(200 * time.Millisecond)
	defer keepalive.Stop()
	defer poll.Stop()
	for {
		events, err := s.store.ListSessionStreamEvents(r.Context(), r.PathValue("session_id"), after, 100)
		if err != nil {
			s.logger.Error("stream query failed", "error", err)
			return
		}
		for _, event := range events {
			if err := writeSSEEvent(w, event.Sequence, event.Channel, event.Payload); err != nil {
				return
			}
			after = event.Sequence
		}
		if len(events) > 0 {
			flusher.Flush()
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
		case <-keepalive.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func writeSSEEvent(w io.Writer, sequence int64, channel string, payload json.RawMessage) error {
	_, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", sequence, channel, payload)
	return err
}

func validateRawProcessInput(raw json.RawMessage) error {
	var input struct {
		Argv []string `json:"argv"`
		CWD  string   `json:"cwd"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return errors.New("input must be an object with argv and cwd")
	}
	if len(input.Argv) == 0 {
		return errors.New("argv must be a non-empty string array")
	}
	for _, arg := range input.Argv {
		if strings.IndexByte(arg, 0) >= 0 {
			return errors.New("argv must not contain NUL bytes")
		}
	}
	if input.CWD == "" {
		input.CWD = "/workspace"
	}
	if input.CWD != "/workspace" && !strings.HasPrefix(input.CWD, "/workspace/") {
		return errors.New("cwd must be inside /workspace")
	}
	return nil
}
