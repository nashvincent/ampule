package controlplane

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeJSONRejectsUnknownFieldsAndTrailingValues(t *testing.T) {
	tests := []string{
		`{"known":"ok","future":true}`,
		`{"known":"ok"} {"second":true}`,
	}
	for _, body := range tests {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/internal/v1/test", strings.NewReader(body))
		var target struct {
			Known string `json:"known"`
		}
		if decodeJSON(response, request, &target) {
			t.Fatalf("malformed body was accepted: %s", body)
		}
		if response.Code != http.StatusBadRequest {
			t.Fatalf("status = %d", response.Code)
		}
	}
}

func TestRequestLoggerSuppressesOnlySuccessfulNoise(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		path    string
		status  int
		wantLog bool
	}{
		{"successful health", http.MethodGet, "/healthz", http.StatusOK, false},
		{"failed health", http.MethodGet, "/healthz", http.StatusServiceUnavailable, true},
		{"successful readiness", http.MethodGet, "/readyz", http.StatusOK, false},
		{"successful metrics scrape", http.MethodGet, "/metrics", http.StatusOK, false},
		{"failed metrics scrape", http.MethodGet, "/metrics", http.StatusServiceUnavailable, true},
		{"empty command poll", http.MethodGet, "/internal/v1/nodes/local-lima/commands", http.StatusNoContent, false},
		{"delivered command", http.MethodGet, "/internal/v1/nodes/local-lima/commands", http.StatusOK, true},
		{"public request", http.MethodGet, "/v1/sessions/ses_test", http.StatusOK, true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&output, nil))
			handler := requestLogger(logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
			}))
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(test.method, test.path, nil))
			if got := output.Len() > 0; got != test.wantLog {
				t.Fatalf("logged = %v, want %v; output = %q", got, test.wantLog, output.String())
			}
		})
	}
}

func TestStatusResponseWriterPreservesStreaming(t *testing.T) {
	response := httptest.NewRecorder()
	writer := &statusResponseWriter{ResponseWriter: response}
	writer.Flush()
	if writer.status != http.StatusOK {
		t.Fatalf("status = %d, want %d", writer.status, http.StatusOK)
	}
	if !response.Flushed {
		t.Fatal("underlying response was not flushed")
	}
}
