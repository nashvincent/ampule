package telemetry

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/capacity"
)

type fakeCapacityStore struct {
	snapshot  capacity.Snapshot
	durations []capacity.PhaseDuration
}

func (f fakeCapacityStore) CapacitySnapshot(context.Context) (capacity.Snapshot, error) {
	return f.snapshot, nil
}

func (f fakeCapacityStore) LifecycleDurations(context.Context) ([]capacity.PhaseDuration, error) {
	return f.durations, nil
}

func TestControlMetricsExposeOnlyBoundedAggregateLabels(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	oldest := now.Add(-12 * time.Second)
	metrics := NewControl(fakeCapacityStore{
		snapshot: capacity.Snapshot{GeneratedAt: now, Items: []capacity.Demand{{
			ExecutionPool: "pool-a", ExecutionProfile: "profile-a", QueuedRequests: 2,
			OldestQueuedAt: &oldest, Attempts: capacity.AttemptCounts{Running: 1, Checkpointing: 1},
			Nodes:           capacity.NodeCounts{Ready: 1, Busy: 2, Draining: 1},
			RegisteredSlots: 4, ImmediatelyEligibleSlots: 1,
		}}},
		durations: []capacity.PhaseDuration{{
			ExecutionPool: "pool-a", ExecutionProfile: "profile-a", Phase: "checkpoint",
			Count: 2, SumSeconds: 3.5, Buckets: map[float64]uint64{1: 1, 5: 2},
		}},
	})
	metrics.ObserveScheduler("scheduled")
	response := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	contents, err := io.ReadAll(response.Result().Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(contents)
	for _, expected := range []string{
		`ampule_queued_requests{execution_pool="pool-a",execution_profile="profile-a"} 2`,
		`ampule_oldest_queued_request_age_seconds{execution_pool="pool-a",execution_profile="profile-a"} 12`,
		`ampule_execution_attempts{execution_pool="pool-a",execution_profile="profile-a",state="running"} 1`,
		`ampule_execution_nodes{execution_pool="pool-a",execution_profile="profile-a",state="draining"} 1`,
		`ampule_immediately_eligible_slots{execution_pool="pool-a",execution_profile="profile-a"} 1`,
		`ampule_lifecycle_phase_duration_seconds_count{execution_pool="pool-a",execution_profile="profile-a",phase="checkpoint"} 2`,
		`ampule_scheduler_iterations_total{outcome="scheduled"} 1`,
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("metrics missing %q:\n%s", expected, text)
		}
	}
	for _, forbidden := range []string{"session_id", "request_id", "attempt_id", "node_id"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("high-cardinality identity label %q entered metrics", forbidden)
		}
	}
}
