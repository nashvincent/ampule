package telemetry

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/checkpointartifact"
)

func TestNodeMetricsExposeOnlyBoundedCheckpointLabels(t *testing.T) {
	t.Parallel()
	metrics := NewNode()
	metrics.ObserveCheckpointOperation("upload", "success", 2*time.Second)
	metrics.ObserveCheckpointOperation("restore", "error", time.Second)
	metrics.ObserveCheckpointCacheAccess("blob", "repair")
	metrics.ObserveCheckpointCacheAccess("manifest", "hit")
	metrics.ObserveCacheGC("startup", checkpointartifact.GCResult{
		Pressure: true, BeforeBytes: 50, AfterBytes: 20, DeletedBytes: 30, DeletedFiles: 2,
	}, nil)
	response := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	text := response.Body.String()
	for _, expected := range []string{
		`ampule_node_checkpoint_operation_duration_seconds_count{operation="upload",outcome="success"} 1`,
		`ampule_node_checkpoint_cache_access_total{artifact="blob",outcome="repair"} 1`,
		`ampule_node_checkpoint_cache_gc_runs_total{outcome="success",trigger="startup"} 1`,
		`ampule_node_checkpoint_cache_gc_deleted_bytes_total 30`,
		`ampule_node_checkpoint_cache_bytes 20`,
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("node metrics missing %q:\n%s", expected, text)
		}
	}
	for _, forbidden := range []string{"session_id", "request_id", "attempt_id", "checkpoint_id", "node_id"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("identity %q entered node metrics", forbidden)
		}
	}
}
