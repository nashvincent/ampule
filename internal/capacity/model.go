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

type NodeInventory struct {
	Items     []NodeInventoryItem `json:"items"`
	Truncated bool                `json:"truncated"`
}

// NodeInventoryTarget pins a node referenced by a durable capacity operation.
// IncarnationID is required once an operation has captured an incarnation. It
// may be empty only while an AWS lifecycle operation is discovering whether
// the provider instance ever registered. Unrelated offline history is not
// operational fleet state and must not consume the bounded reconciliation
// inventory.
type NodeInventoryTarget struct {
	NodeID        string `json:"node_id"`
	IncarnationID string `json:"incarnation_id"`
}

// NodeInventoryRequest is the authenticated operator-only request for a
// bounded operational inventory page plus explicitly pinned recovery targets.
// The client batches large lifecycle sets; individual requests stay small.
type NodeInventoryRequest struct {
	ExecutionPool string                `json:"execution_pool"`
	Targets       []NodeInventoryTarget `json:"targets,omitempty"`
}

// NodeInventoryItem intentionally exposes only infrastructure state. Active
// work is a boolean so the operator never learns product session identities.
type NodeInventoryItem struct {
	NodeID                 string     `json:"node_id"`
	IncarnationID          string     `json:"incarnation_id"`
	Pool                   string     `json:"pool"`
	State                  string     `json:"state"`
	Active                 bool       `json:"active"`
	ProfileRevision        string     `json:"profile_revision"`
	RegisteredAt           time.Time  `json:"registered_at"`
	LastHeartbeatAt        time.Time  `json:"last_heartbeat_at"`
	DrainRequestedAt       *time.Time `json:"drain_requested_at,omitempty"`
	TerminationRequestedAt *time.Time `json:"termination_requested_at,omitempty"`
}

type NodeAction string

const (
	NodeActionRetire           NodeAction = "retire"
	NodeActionOffline          NodeAction = "offline"
	NodeActionFenceTermination NodeAction = "fence-termination"
)

func (a NodeAction) Valid() bool {
	return a == NodeActionRetire || a == NodeActionOffline || a == NodeActionFenceTermination
}

type NodeActionRequest struct {
	NodeID             string     `json:"node_id"`
	IncarnationID      string     `json:"incarnation_id,omitempty"`
	Pool               string     `json:"pool,omitempty"`
	ProviderInstanceID string     `json:"provider_instance_id,omitempty"`
	Action             NodeAction `json:"action"`
}

// AWSFleetPolicyIdentity is the non-secret, immutable fleet identity the
// execution-pool operator must match before it can mutate AWS capacity.
type AWSFleetPolicyIdentity struct {
	CatalogRevision       string `json:"catalog_revision"`
	Pool                  string `json:"pool"`
	Partition             string `json:"partition"`
	AccountID             string `json:"account_id"`
	Region                string `json:"region"`
	AutoScalingGroup      string `json:"auto_scaling_group"`
	LaunchTemplateID      string `json:"launch_template_id"`
	LaunchTemplateVersion string `json:"launch_template_version"`
	TerminationHookName   string `json:"termination_hook_name"`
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
