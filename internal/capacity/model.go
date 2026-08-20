// Package capacity defines Ampule's internal autoscaling and observability
// contract. It contains aggregate product state only; individual session,
// request, attempt, and node identities never enter this boundary.
package capacity

import "time"

const UnassignedProfile = "unassigned"

type Snapshot struct {
	GeneratedAt time.Time `json:"generated_at"`
	Items       []Demand  `json:"items"`
}

type Demand struct {
	ExecutionPool            string        `json:"execution_pool"`
	ExecutionProfile         string        `json:"execution_profile"`
	QueuedRequests           int64         `json:"queued_requests"`
	OldestQueuedAt           *time.Time    `json:"oldest_queued_at,omitempty"`
	Attempts                 AttemptCounts `json:"attempts"`
	Nodes                    NodeCounts    `json:"nodes"`
	RegisteredSlots          int64         `json:"registered_slots"`
	ImmediatelyEligibleSlots int64         `json:"immediately_eligible_slots"`
}

type AttemptCounts struct {
	Provisioning  int64 `json:"provisioning"`
	Booting       int64 `json:"booting"`
	Running       int64 `json:"running"`
	Checkpointing int64 `json:"checkpointing"`
}

type NodeCounts struct {
	Ready    int64 `json:"ready"`
	Busy     int64 `json:"busy"`
	Draining int64 `json:"draining"`
	Offline  int64 `json:"offline"`
}

type PhaseDuration struct {
	ExecutionPool    string
	ExecutionProfile string
	Phase            string
	Count            uint64
	SumSeconds       float64
	Buckets          map[float64]uint64
}

var DurationBuckets = []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600}
