package controlplane

import (
	"net/http"
	"net/http/httptest"
	"testing"

	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestNodeProtocolRejectsMissingAndMismatchedVersionsBeforeHandler(t *testing.T) {
	for _, version := range []string{"", "0", "2", "1, 2"} {
		t.Run("version_"+version, func(t *testing.T) {
			called := false
			handler := requireNodeProtocol(func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			})
			request := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/register", nil)
			if version != "" {
				request.Header.Set(nodev1.VersionHeader, version)
			}
			response := httptest.NewRecorder()
			handler(response, request)
			if called {
				t.Fatal("version-skewed request reached handler")
			}
			if response.Code != http.StatusUpgradeRequired || response.Header().Get(nodev1.VersionHeader) != nodev1.Version {
				t.Fatalf("status/header = %d/%q", response.Code, response.Header().Get(nodev1.VersionHeader))
			}
		})
	}
}

func TestNodeProtocolNegotiatesExactVersion(t *testing.T) {
	handler := requireNodeProtocol(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/node-a/heartbeat", nil)
	request.Header.Set(nodev1.VersionHeader, nodev1.Version)
	response := httptest.NewRecorder()
	handler(response, request)
	if response.Code != http.StatusNoContent || response.Header().Get(nodev1.VersionHeader) != nodev1.Version {
		t.Fatalf("status/header = %d/%q", response.Code, response.Header().Get(nodev1.VersionHeader))
	}
}

func TestNodeProtocolRejectsDuplicateVersionHeaders(t *testing.T) {
	called := false
	handler := requireNodeProtocol(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodPost, "/internal/v1/nodes/node-a/heartbeat", nil)
	request.Header.Add(nodev1.VersionHeader, nodev1.Version)
	request.Header.Add(nodev1.VersionHeader, nodev1.Version)
	response := httptest.NewRecorder()
	handler(response, request)
	if called || response.Code != http.StatusUpgradeRequired {
		t.Fatalf("duplicate version headers reached handler: called=%v status=%d", called, response.Code)
	}
}
