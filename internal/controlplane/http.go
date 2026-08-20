package controlplane

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ampule-project/ampule/internal/store/postgres"
)

func requireIdempotencyKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 255 {
		writeProblem(w, http.StatusBadRequest, "Invalid Idempotency-Key", "a non-empty Idempotency-Key header of at most 255 bytes is required")
		return "", false
	}
	return key, true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeProblem(w, http.StatusBadRequest, "Invalid JSON request", err.Error())
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("request body must contain exactly one JSON value")
		}
		writeProblem(w, http.StatusBadRequest, "Invalid JSON request", err.Error())
		return false
	}
	return true
}

func readRawJSON(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	var raw json.RawMessage
	if !decodeJSON(w, r, &raw) || !json.Valid(raw) {
		return nil, false
	}
	return raw, true
}

func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, postgres.ErrStaleIncarnation):
		writeProblem(w, http.StatusGone, "Node incarnation is stale", err.Error())
	case errors.Is(err, postgres.ErrNotFound):
		writeProblem(w, http.StatusNotFound, "Resource not found", err.Error())
	case errors.Is(err, postgres.ErrConflict):
		writeProblem(w, http.StatusConflict, "State conflict", err.Error())
	default:
		writeError(w, err)
	}
}

func writeError(w http.ResponseWriter, err error) {
	writeProblem(w, http.StatusInternalServerError, "Internal server error", err.Error())
}

func writeProblem(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	writeJSON(w, status, map[string]any{
		"type":   "urn:ampule:problem:http-" + strconv.Itoa(status),
		"title":  title,
		"status": status,
		"detail": detail,
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func requestLogger(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusResponseWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		if shouldLogRequest(r, status) {
			logger.Info("HTTP request", "method", r.Method, "path", r.URL.Path, "status", status, "duration", time.Since(started))
		}
	})
}

type statusResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusResponseWriter) Write(contents []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(contents)
}

func (w *statusResponseWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *statusResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func shouldLogRequest(r *http.Request, status int) bool {
	if status < http.StatusBadRequest && (r.URL.Path == "/healthz" || r.URL.Path == "/readyz") {
		return false
	}
	if status < http.StatusBadRequest && r.URL.Path == "/metrics" {
		return false
	}
	return !(status == http.StatusNoContent && r.Method == http.MethodGet &&
		strings.HasPrefix(r.URL.Path, "/internal/v1/nodes/") && strings.HasSuffix(r.URL.Path, "/commands"))
}
