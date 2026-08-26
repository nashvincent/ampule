package executionpool

import (
	"fmt"
	"testing"
	"time"
)

func TestTerminationLifecycleStateMachine(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	spec := baseInput().Spec
	spec.ScaleInOperationLimit = 5 * time.Minute
	instance := ASGInstance{InstanceID: "i-0123456789abcdef0", LifecycleState: "Terminating:Wait"}
	node := Node{ID: "aws/aws/123456789012/us-east-1/i-0123456789abcdef0", Incarnation: "ninc-a", InstanceID: instance.InstanceID, State: NodeBusy, Active: 1}

	plan := BuildTerminationPlan(now, spec, []Node{node}, []ASGInstance{instance}, nil)
	assertTerminationAction[FenceTermination](t, onlyTerminationAction(t, plan))
	if len(plan.Operations) != 1 || plan.Operations[0].Phase != TerminationFencePending || plan.Operations[0].Incarnation != "ninc-a" {
		t.Fatalf("initial plan = %+v", plan)
	}
	operations := TerminationActionSucceeded(plan.Operations, onlyTerminationAction(t, plan))
	if operations[0].Phase != TerminationDraining {
		t.Fatalf("phase = %s", operations[0].Phase)
	}

	node.State = NodeDraining
	plan = BuildTerminationPlan(now.Add(time.Second), spec, []Node{node}, []ASGInstance{instance}, operations)
	assertTerminationAction[HeartbeatTermination](t, onlyTerminationAction(t, plan))
	heartbeatAt := plan.Operations[0].LastHeartbeatAttemptAt
	if heartbeatAt.IsZero() {
		t.Fatal("heartbeat attempt was not made durable")
	}
	plan = BuildTerminationPlan(now.Add(30*time.Second), spec, []Node{node}, []ASGInstance{instance}, plan.Operations)
	if len(plan.Actions) != 0 {
		t.Fatalf("heartbeat repeated too early: %T", plan.Actions[0])
	}

	node.Active = 0
	plan = BuildTerminationPlan(now.Add(31*time.Second), spec, []Node{node}, []ASGInstance{instance}, plan.Operations)
	offline := assertTerminationAction[OfflineTerminatingNode](t, onlyTerminationAction(t, plan))
	if offline.NodeID != node.ID || offline.Incarnation != node.Incarnation {
		t.Fatalf("offline = %+v", offline)
	}
	operations = TerminationActionSucceeded(plan.Operations, onlyTerminationAction(t, plan))
	node.State = NodeOffline
	plan = BuildTerminationPlan(now.Add(32*time.Second), spec, []Node{node}, []ASGInstance{instance}, operations)
	complete := assertTerminationAction[CompleteTermination](t, onlyTerminationAction(t, plan))
	if complete.Abandon {
		t.Fatal("offline exact incarnation was abandoned")
	}
	operations = TerminationActionSucceeded(plan.Operations, onlyTerminationAction(t, plan))
	if operations[0].Phase != TerminationContinueIssued {
		t.Fatalf("phase = %s", operations[0].Phase)
	}

	instance.LifecycleState = "Terminating:Proceed"
	plan = BuildTerminationPlan(now.Add(33*time.Second), spec, []Node{node}, []ASGInstance{instance}, operations)
	if len(plan.Actions) != 0 || !plan.Active {
		t.Fatalf("proceed plan = %+v", plan)
	}
	plan = BuildTerminationPlan(now.Add(34*time.Second), spec, nil, nil, plan.Operations)
	if plan.Active || len(plan.Operations) != 0 {
		t.Fatalf("disappeared instance retained operation: %+v", plan)
	}
}

func TestTerminationDeadlineAbandonsThenCleansExactRetainedInstance(t *testing.T) {
	now := time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	spec := baseInput().Spec
	op := TerminationLifecycleOperation{
		InstanceID: "i-0123456789abcdef0", NodeID: "aws/aws/123456789012/us-east-1/i-0123456789abcdef0",
		Incarnation: "ninc-a", Phase: TerminationDraining, StartedAt: now.Add(-10 * time.Minute), Deadline: now,
	}
	node := Node{ID: op.NodeID, Incarnation: op.Incarnation, InstanceID: op.InstanceID, State: NodeDraining, Active: 1}
	wait := ASGInstance{InstanceID: op.InstanceID, LifecycleState: "Terminating:Wait"}
	plan := BuildTerminationPlan(now, spec, []Node{node}, []ASGInstance{wait}, []TerminationLifecycleOperation{op})
	complete := assertTerminationAction[CompleteTermination](t, onlyTerminationAction(t, plan))
	if !complete.Abandon || plan.Operations[0].Phase != TerminationAbandonPending {
		t.Fatalf("abandon plan = %+v", plan)
	}
	operations := TerminationActionSucceeded(plan.Operations, onlyTerminationAction(t, plan))
	retained := wait
	retained.LifecycleState = "Terminating:Retained"
	plan = BuildTerminationPlan(now.Add(time.Second), spec, []Node{node}, []ASGInstance{retained}, operations)
	assertTerminationAction[FenceTermination](t, onlyTerminationAction(t, plan))
	operations = TerminationActionSucceeded(plan.Operations, onlyTerminationAction(t, plan))
	plan = BuildTerminationPlan(now.Add(2*time.Second), spec, []Node{node}, []ASGInstance{retained}, operations)
	if len(plan.Actions) != 0 {
		t.Fatalf("busy retained node was cleaned up: %T", plan.Actions[0])
	}
	plan = BuildTerminationPlan(now.Add(2*time.Second), spec, nil, []ASGInstance{retained}, operations)
	if len(plan.Actions) != 0 {
		t.Fatalf("missing exact retained node was treated as safe: %T", plan.Actions[0])
	}
	node.Active = 0
	plan = BuildTerminationPlan(now.Add(3*time.Second), spec, []Node{node}, []ASGInstance{retained}, operations)
	assertTerminationAction[OfflineTerminatingNode](t, onlyTerminationAction(t, plan))
	operations = TerminationActionSucceeded(plan.Operations, onlyTerminationAction(t, plan))
	node.State = NodeOffline
	plan = BuildTerminationPlan(now.Add(4*time.Second), spec, []Node{node}, []ASGInstance{retained}, operations)
	cleanup := assertTerminationAction[TerminateRetained](t, onlyTerminationAction(t, plan))
	if cleanup.InstanceID != retained.InstanceID {
		t.Fatalf("cleanup = %+v", cleanup)
	}
}

func TestDeadlineBeforeSuccessfulFenceRequiresRetainedRefence(t *testing.T) {
	for _, registered := range []bool{false, true} {
		for _, acknowledged := range []bool{false, true} {
			t.Run(fmt.Sprintf("registered=%t/abandon_acknowledged=%t", registered, acknowledged), func(t *testing.T) {
				now := time.Now().UTC()
				spec := baseInput().Spec
				instance := ASGInstance{InstanceID: "i-0123456789abcdef0", LifecycleState: "Terminating:Wait"}
				node := Node{ID: canonicalAWSNodeID(spec.AWSGroup, instance.InstanceID), Incarnation: "ninc-a", InstanceID: instance.InstanceID, State: NodeBusy, Active: 1}
				var nodes []Node
				if registered {
					nodes = []Node{node}
				}
				plan := BuildTerminationPlan(now, spec, nodes, []ASGInstance{instance}, nil)
				assertTerminationAction[FenceTermination](t, onlyTerminationAction(t, plan))
				// The first fence fails. Its pending WAL, not an acknowledged fence,
				// is what survives until the deadline.
				deadline := plan.Operations[0].Deadline
				plan = BuildTerminationPlan(deadline, spec, nodes, []ASGInstance{instance}, plan.Operations)
				abandon := assertTerminationAction[CompleteTermination](t, onlyTerminationAction(t, plan))
				if !abandon.Abandon {
					t.Fatal("unfenced instance was continued instead of retained")
				}
				operations := plan.Operations
				if acknowledged {
					operations = TerminationActionSucceeded(operations, abandon)
				}
				instance.LifecycleState = "Terminating:Retained"
				plan = BuildTerminationPlan(deadline.Add(time.Second), spec, nodes, []ASGInstance{instance}, operations)
				fence := assertTerminationAction[FenceTermination](t, onlyTerminationAction(t, plan))
				if fence.NodeID != node.ID || fence.InstanceID != instance.InstanceID || fence.Pool != spec.Name || plan.Operations[0].Phase != TerminationFencePending {
					t.Fatalf("retained fence lost exact target or pending WAL: %+v", plan)
				}
				// Another failed fence cannot authorize retained cleanup.
				plan = BuildTerminationPlan(deadline.Add(2*time.Second), spec, nodes, []ASGInstance{instance}, plan.Operations)
				assertTerminationAction[FenceTermination](t, onlyTerminationAction(t, plan))
				operations = TerminationActionSucceeded(plan.Operations, onlyTerminationAction(t, plan))
				plan = BuildTerminationPlan(deadline.Add(3*time.Second), spec, nodes, []ASGInstance{instance}, operations)
				if registered {
					if len(plan.Actions) != 0 {
						t.Fatalf("busy registered instance was terminated: %+v", plan.Actions)
					}
				} else {
					assertTerminationAction[TerminateRetained](t, onlyTerminationAction(t, plan))
				}
			})
		}
	}
}

func TestTerminationFenceCanPrecedeRegistration(t *testing.T) {
	now := time.Now().UTC()
	spec := baseInput().Spec
	instance := ASGInstance{InstanceID: "i-0123456789abcdef0", LifecycleState: "Terminating:Wait"}
	plan := BuildTerminationPlan(now, spec, nil, []ASGInstance{instance}, nil)
	fence := assertTerminationAction[FenceTermination](t, onlyTerminationAction(t, plan))
	if fence.Incarnation != "" || fence.NodeID != "aws/aws/123456789012/us-east-1/i-0123456789abcdef0" {
		t.Fatalf("fence = %+v", fence)
	}
}

func TestNonInServiceNodesAreExcludedFromUsableCapacity(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{{InstanceID: "i-a", LifecycleState: "Terminating:Wait", HealthStatus: "Healthy", LaunchTime: in.Now.Add(-time.Hour)}}
	in.Nodes = []Node{node("node-a", "inc-a", in.ASG.Instances[0].InstanceID, NodeReady, in.Spec.ProfileRevision)}
	in.Demand.Queued = 1
	if got := registeredASGInstances(in); got != 0 {
		t.Fatalf("registered usable instances = %d", got)
	}
	if got := compatibleEligibleNodes(in); got != 0 {
		t.Fatalf("compatible eligible nodes = %d", got)
	}
	plan := BuildPlan(in)
	set, ok := plan.Action.(SetDesired)
	if !ok || set.Capacity != 2 {
		t.Fatalf("replacement scale-out target = %d", set.Capacity)
	}
}

func TestRetainedInstanceAlongsideMaximumReplacementDoesNotExceedPolicy(t *testing.T) {
	in := baseInput()
	in.Spec.MaxNodes = 1
	in.ASG.MaxSize = 1
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{
		{InstanceID: "i-replacement", LifecycleState: "InService", HealthStatus: "Healthy", LaunchTime: in.Now.Add(-time.Minute)},
		{InstanceID: "i-retained", LifecycleState: "Terminating:Retained", HealthStatus: "Healthy", LaunchTime: in.Now.Add(-time.Hour)},
	}
	in.Nodes = nil
	in.Demand.Queued = 0
	plan := BuildPlan(in)
	if len(plan.Status.Conditions) == 1 && plan.Status.Conditions[0].Reason == "FleetExceedsPolicyMaximum" {
		t.Fatalf("retained instance counted as capacity-bearing: %+v", plan)
	}

	in.ASG.Instances[1].LifecycleState = "InService"
	plan = BuildPlan(in)
	if len(plan.Status.Conditions) != 1 || plan.Status.Conditions[0].Reason != "FleetExceedsPolicyMaximum" {
		t.Fatalf("two capacity-bearing instances were accepted: %+v", plan)
	}
}

func TestActiveTerminationSuppressesOrdinaryScaleIn(t *testing.T) {
	in := scaleInInput()
	idle := in.Now.Add(-time.Hour)
	in.Status.IdleSince = &idle
	in.SuppressScaleIn = true
	plan := BuildPlan(in)
	if plan.Action != nil || len(plan.Status.Conditions) != 1 || plan.Status.Conditions[0].Reason != "TerminationLifecycleActive" {
		t.Fatalf("suppressed scale-in plan = %+v", plan)
	}

	in.Status.ScaleInOperation = &ScaleInOperation{
		NodeID: in.Nodes[0].ID, Incarnation: in.Nodes[0].Incarnation, InstanceID: in.Nodes[0].InstanceID,
		Phase: ScaleInRetirePending, StartedAt: in.Now.Add(-time.Minute), Deadline: in.Now.Add(time.Minute),
	}
	plan = BuildPlan(in)
	if plan.Action != nil || plan.Status.Conditions[0].Reason != "TerminationLifecycleActive" {
		t.Fatalf("existing scale-in operation was not held: %+v", plan)
	}
}

func assertTerminationAction[T any](t *testing.T, action TerminationAction) T {
	t.Helper()
	value, ok := action.(T)
	if !ok {
		t.Fatalf("action = %T, want %T", action, *new(T))
	}
	return value
}

func onlyTerminationAction(t *testing.T, plan TerminationPlan) TerminationAction {
	t.Helper()
	if len(plan.Actions) != 1 {
		t.Fatalf("actions = %d, want 1", len(plan.Actions))
	}
	return plan.Actions[0]
}

func TestAllDueTerminationHeartbeatsArePlannedTogether(t *testing.T) {
	now := time.Now().UTC()
	spec := baseInput().Spec
	instances := []ASGInstance{
		{InstanceID: "i-a", LifecycleState: "Terminating:Wait"},
		{InstanceID: "i-b", LifecycleState: "Terminating:Wait"},
	}
	operations := []TerminationLifecycleOperation{
		{InstanceID: "i-a", NodeID: "node-a", Incarnation: "inc-a", Phase: TerminationDraining, Deadline: now.Add(time.Minute)},
		{InstanceID: "i-b", NodeID: "node-b", Incarnation: "inc-b", Phase: TerminationDraining, Deadline: now.Add(time.Minute)},
	}
	nodes := []Node{
		{ID: "node-a", Incarnation: "inc-a", InstanceID: "i-a", State: NodeDraining, Active: 1},
		{ID: "node-b", Incarnation: "inc-b", InstanceID: "i-b", State: NodeDraining, Active: 1},
	}
	plan := BuildTerminationPlan(now, spec, nodes, instances, operations)
	if len(plan.Actions) != 2 {
		t.Fatalf("due heartbeat actions = %d", len(plan.Actions))
	}
	for index, action := range plan.Actions {
		if _, ok := action.(HeartbeatTermination); !ok || plan.Operations[index].LastHeartbeatAttemptAt != now {
			t.Fatalf("action/operation %d = %T/%+v", index, action, plan.Operations[index])
		}
	}
}
