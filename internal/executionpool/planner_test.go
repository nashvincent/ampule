package executionpool

import (
	"reflect"
	"testing"
	"time"
)

var testNow = time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

func TestBuildPlanRejectsUnsafeInputsWithoutAction(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
		reason string
	}{
		{
			name: "stale demand",
			mutate: func(in *Input) {
				in.Demand.GeneratedAt = testNow.Add(-time.Minute)
			},
			reason: "StaleDemand",
		},
		{
			name: "future demand",
			mutate: func(in *Input) {
				in.Demand.GeneratedAt = testNow.Add(time.Nanosecond)
			},
			reason: "StaleDemand",
		},
		{
			name: "negative demand",
			mutate: func(in *Input) {
				in.Demand.Queued = -1
			},
			reason: "InvalidDemand",
		},
		{
			name: "overflowing active demand",
			mutate: func(in *Input) {
				in.Demand.Active.Provisioning = int64(^uint64(0) >> 1)
				in.Demand.Active.Running = 1
			},
			reason: "InvalidDemand",
		},
		{
			name: "unsupported density",
			mutate: func(in *Input) {
				in.Spec.MaxMicroVMsPerNode = 2
			},
			reason: "UnsupportedNodeDensity",
		},
		{
			name: "zero density is not an implicit default",
			mutate: func(in *Input) {
				in.Spec.MaxMicroVMsPerNode = 0
			},
			reason: "UnsupportedNodeDensity",
		},
		{
			name: "invalid fleet state",
			mutate: func(in *Input) {
				in.ASG.DesiredCapacity = -1
			},
			reason: "InvalidFleetState",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			existing := operation("node-a", "inc-a", "i-a")
			in.Status.ScaleInOperation = &existing
			test.mutate(&in)
			plan := BuildPlan(in)
			if plan.Action != nil {
				t.Fatalf("unsafe input produced action %#v", plan.Action)
			}
			if plan.Status.ScaleInOperation == nil || *plan.Status.ScaleInOperation != existing {
				t.Fatalf("unsafe input mutated durable operation: %#v", plan.Status.ScaleInOperation)
			}
			assertCondition(t, plan, ConditionDemandUnknown, test.reason)
		})
	}
}

func TestBuildPlanHoldsOnFleetConfigurationMismatch(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
	}{
		{"group", func(in *Input) { in.ASG.Group.AutoScalingGroupName = "other" }},
		{"launch template", func(in *Input) { in.ASG.LaunchTemplate.Version = "8" }},
		{"policy", func(in *Input) { in.ASG.PolicyRevision = "policy-2" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			in.Demand.Queued = 10
			test.mutate(&in)
			plan := BuildPlan(in)
			if plan.Action != nil {
				t.Fatalf("mismatched fleet produced action %#v", plan.Action)
			}
			assertCondition(t, plan, ConditionProfileMismatch, "FleetConfigurationMismatch")
		})
	}
}

func TestScaleOutAccountsForProspectiveCapacityAndDoesNotRatchet(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 2
	in.ASG.Instances = []ASGInstance{asgInstance("i-a"), asgInstance("i-b")}
	in.Nodes = []Node{
		node("node-a", "inc-a", "i-a", NodeBusy, "profile-1"),
		node("node-b", "inc-b", "i-b", NodeBusy, UnassignedProfile),
	}
	in.Demand.Queued = 2
	in.Demand.Active.Running = 2

	first := BuildPlan(in)
	assertAction(t, first, SetDesired{Capacity: 4})
	if first.DesiredCapacity != 4 {
		t.Fatalf("desired=%d want 4", first.DesiredCapacity)
	}

	// The ASG desired capacity already includes two instances which have not
	// registered. The same demand snapshot must not increase it again.
	in.ASG.DesiredCapacity = 4
	in.ASG.Instances = append(in.ASG.Instances, asgInstanceWithState("i-c", "Pending"), asgInstanceWithState("i-d", "Pending"))
	second := BuildPlan(in)
	if second.Action != nil {
		t.Fatalf("boot lag ratcheted desired capacity: %#v", second.Action)
	}
	if second.DesiredCapacity != 4 {
		t.Fatalf("desired=%d want 4", second.DesiredCapacity)
	}
}

func TestScaleOutUsesEligibleSlotsBeforeAddingNodes(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 2
	in.ASG.Instances = []ASGInstance{asgInstance("i-a"), asgInstance("i-b")}
	in.Nodes = []Node{
		node("node-a", "inc-a", "i-a", NodeReady, "profile-1"),
		node("node-b", "inc-b", "i-b", NodeReady, "profile-1"),
	}
	in.Demand.Queued = 2
	in.Demand.EligibleSlots = 2
	plan := BuildPlan(in)
	if plan.Action != nil {
		t.Fatalf("eligible slots should cover queue, got %#v", plan.Action)
	}
	assertCondition(t, plan, ConditionReady, "DemandCovered")
}

func TestScaleOutDoesNotTrustEligibleSlotsFromIncompatibleNodes(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{asgInstance("i-old")}
	in.Nodes = []Node{node("node-old", "inc-old", "i-old", NodeReady, "profile-old")}
	in.Demand.Queued = 1
	in.Demand.EligibleSlots = 1
	plan := BuildPlan(in)
	assertAction(t, plan, SetDesired{Capacity: 2})
	assertHasConditionType(t, plan, ConditionProfileMismatch)
}

func TestScaleOutExcludesMismatchedProfiles(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 2
	in.ASG.Instances = []ASGInstance{asgInstance("i-a"), asgInstance("i-b")}
	in.Nodes = []Node{
		node("node-a", "inc-a", "i-a", NodeBusy, "profile-1"),
		node("node-b", "inc-b", "i-b", NodeBusy, "profile-old"),
	}
	in.Demand.Queued = 1
	in.Demand.ProfileMismatches = 1
	plan := BuildPlan(in)
	assertAction(t, plan, SetDesired{Capacity: 3})
	assertHasConditionType(t, plan, ConditionProfileMismatch)
}

func TestProfileMismatchOnlyReportsOperationalCurrentFleetMembers(t *testing.T) {
	tests := []struct {
		name string
		node Node
	}{
		{
			name: "historical tombstone whose instance left the ASG",
			node: func() Node {
				n := node("node-old", "inc-old", "i-old", NodeOffline, "profile-old")
				n.RetirementRequested = true
				return n
			}(),
		},
		{
			name: "fresh inventory row whose instance left the ASG",
			node: node("node-old", "inc-old", "i-old", NodeReady, "profile-old"),
		},
		{
			name: "offline tombstone while its instance is still visible",
			node: func() Node {
				n := node("node-old", "inc-old", "i-current", NodeOffline, "profile-old")
				n.RetirementRequested = true
				return n
			}(),
		},
		{
			name: "stale registration is not operational capacity",
			node: func() Node {
				n := node("node-old", "inc-old", "i-current", NodeReady, "profile-old")
				n.LastHeartbeatAt = testNow.Add(-time.Hour)
				return n
			}(),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			in.ASG.DesiredCapacity = 1
			in.ASG.Instances = []ASGInstance{asgInstance("i-current")}
			in.Nodes = []Node{test.node}

			plan := BuildPlan(in)
			assertNoConditionType(t, plan, ConditionProfileMismatch)
		})
	}
}

func TestProfileMismatchReportsOperationalCurrentFleetMember(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{asgInstance("i-current")}
	in.Nodes = []Node{node("node-old", "inc-old", "i-current", NodeDraining, "profile-old")}
	in.Nodes[0].RetirementRequested = true

	plan := BuildPlan(in)
	assertHasConditionType(t, plan, ConditionProfileMismatch)
	assertConditionReason(t, plan, "IncompatibleNodesExcluded")
}

func TestQueuedDemandReplacesStaleUnregisteredInstance(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{asgInstance("i-stuck")}
	in.ASG.Instances[0].LaunchTime = testNow.Add(-in.Spec.RegistrationGrace - time.Second)
	in.Demand.Queued = 1
	plan := BuildPlan(in)
	assertAction(t, plan, TerminateInstance{InstanceID: "i-stuck", DecrementDesiredCapacity: false})
	op := plan.Status.UnregisteredReplacementOperation
	if op == nil || op.InstanceID != "i-stuck" || op.Phase != UnregisteredReplacementTerminatePending {
		t.Fatalf("replacement action was not preceded by durable operation: %#v", op)
	}
	assertCondition(t, plan, ConditionScaling, "ReplacingUnregisteredInstance")
}

func TestUnregisteredReplacementCandidateIsDeterministic(t *testing.T) {
	tests := []struct {
		name      string
		instances []ASGInstance
		want      string
	}{
		{
			name: "oldest first",
			instances: []ASGInstance{
				withLaunchTime(asgInstance("i-newer"), testNow.Add(-3*time.Minute)),
				withLaunchTime(asgInstance("i-older"), testNow.Add(-4*time.Minute)),
			},
			want: "i-older",
		},
		{
			name: "instance ID breaks launch-time tie",
			instances: []ASGInstance{
				withLaunchTime(asgInstance("i-z"), testNow.Add(-4*time.Minute)),
				withLaunchTime(asgInstance("i-a"), testNow.Add(-4*time.Minute)),
			},
			want: "i-a",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			in.ASG.DesiredCapacity = len(test.instances)
			in.ASG.Instances = test.instances
			in.Demand.Queued = 1
			plan := BuildPlan(in)
			assertAction(t, plan, TerminateInstance{InstanceID: test.want, DecrementDesiredCapacity: false})
		})
	}
}

func TestUnregisteredReplacementDoesNotRecycleFreshOrRegisteredInstance(t *testing.T) {
	t.Run("fresh boot", func(t *testing.T) {
		in := baseInput()
		in.ASG.DesiredCapacity = 1
		in.ASG.Instances = []ASGInstance{withLaunchTime(asgInstance("i-fresh"), testNow.Add(-in.Spec.RegistrationGrace))}
		in.Demand.Queued = 1
		plan := BuildPlan(in)
		if plan.Action != nil {
			t.Fatalf("fresh boot was mutated: %#v", plan.Action)
		}
	})

	t.Run("registered node", func(t *testing.T) {
		in := baseInput()
		in.ASG.DesiredCapacity = 1
		in.ASG.Instances = []ASGInstance{withLaunchTime(asgInstance("i-registered"), testNow.Add(-time.Hour))}
		in.Nodes = []Node{node("node-a", "inc-a", "i-registered", NodeBusy, "profile-1")}
		in.Demand.Queued = 1
		plan := BuildPlan(in)
		if terminate, forbidden := plan.Action.(TerminateInstance); forbidden {
			t.Fatalf("registered node was recycled: %#v", terminate)
		}
		assertAction(t, plan, SetDesired{Capacity: 2})
	})
}

func TestUnregisteredReplacementFailsClosedOnInvalidLaunchTime(t *testing.T) {
	tests := []struct {
		name       string
		launchTime time.Time
		lifecycle  string
	}{
		{name: "zero", lifecycle: "InService"},
		{name: "future", launchTime: testNow.Add(time.Second), lifecycle: "InService"},
		{name: "pending with unknown launch time", lifecycle: "Pending"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			in.ASG.DesiredCapacity = 1
			instance := withLaunchTime(asgInstance("i-unknown"), test.launchTime)
			instance.LifecycleState = test.lifecycle
			in.ASG.Instances = []ASGInstance{instance}
			in.Demand.Queued = 1
			plan := BuildPlan(in)
			if plan.Action != nil {
				t.Fatalf("invalid launch time produced mutation %#v", plan.Action)
			}
			assertCondition(t, plan, ConditionScaling, "UnregisteredInstanceLaunchTimeInvalid")
		})
	}
}

func TestUnregisteredReplacementCrashRecovery(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{withLaunchTime(asgInstance("i-stuck"), testNow.Add(-time.Hour))}
	in.Demand.Queued = 1
	first := BuildPlan(in)
	action := TerminateInstance{InstanceID: "i-stuck", DecrementDesiredCapacity: false}
	assertAction(t, first, action)

	// Crash after persisting the pending operation but before AWS accepts the
	// action: retry the same exact target.
	in.Status = first.Status
	retry := BuildPlan(in)
	assertAction(t, retry, action)

	// Once AWS acceptance is persisted, polls wait rather than hammering the
	// termination API.
	in.Status = ActionSucceeded(retry.Status, action)
	if op := in.Status.UnregisteredReplacementOperation; op == nil || op.Phase != UnregisteredReplacementTerminateIssued {
		t.Fatalf("termination success was not persisted: %#v", op)
	}
	wait := BuildPlan(in)
	if wait.Action != nil {
		t.Fatalf("issued replacement was repeated: %#v", wait.Action)
	}
	assertCondition(t, wait, ConditionScaling, "WaitingForUnregisteredInstanceTermination")

	in.Status = wait.Status
	in.ASG.Instances = nil
	complete := BuildPlan(in)
	if complete.Action != nil || complete.Status.UnregisteredReplacementOperation != nil {
		t.Fatalf("disappeared replacement target did not complete: %#v", complete)
	}
	assertCondition(t, complete, ConditionReady, "UnregisteredReplacementTargetGone")
}

func TestPendingUnregisteredReplacementCancelsIfNodeRegisters(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{withLaunchTime(asgInstance("i-stuck"), testNow.Add(-time.Hour))}
	in.Demand.Queued = 1
	first := BuildPlan(in)
	in.Status = first.Status
	in.Nodes = []Node{node("node-a", "inc-a", "i-stuck", NodeReady, "profile-1")}
	plan := BuildPlan(in)
	if plan.Action != nil || plan.Status.UnregisteredReplacementOperation != nil {
		t.Fatalf("newly registered target was not preserved: %#v", plan)
	}
	assertCondition(t, plan, ConditionReady, "UnregisteredReplacementTargetRegistered")
}

func TestUnregisteredReplacementDeadlineFailsClosed(t *testing.T) {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{withLaunchTime(asgInstance("i-stuck"), testNow.Add(-time.Hour))}
	op := UnregisteredReplacementOperation{
		InstanceID: "i-stuck", Phase: UnregisteredReplacementTerminatePending,
		StartedAt: testNow.Add(-time.Hour), Deadline: testNow,
	}
	in.Status.UnregisteredReplacementOperation = &op
	plan := BuildPlan(in)
	if plan.Action != nil {
		t.Fatalf("expired replacement produced mutation: %#v", plan.Action)
	}
	assertCondition(t, plan, ConditionScaling, "UnregisteredReplacementDeadlineExceeded")
}

func TestPendingUnregisteredReplacementRevalidatesFleetTarget(t *testing.T) {
	tests := []struct {
		name       string
		launchTime time.Time
		lifecycle  string
		wantReason string
	}{
		{name: "launch time disappears", lifecycle: "InService", wantReason: "UnregisteredInstanceLaunchTimeInvalid"},
		{name: "launch time moves to future", launchTime: testNow.Add(time.Minute), lifecycle: "InService", wantReason: "UnregisteredInstanceLaunchTimeInvalid"},
		{name: "lifecycle changes", launchTime: testNow.Add(-time.Hour), lifecycle: "Terminating", wantReason: "UnregisteredReplacementTargetNotInService"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			in.ASG.DesiredCapacity = 1
			in.ASG.Instances = []ASGInstance{{
				InstanceID: "i-stuck", LifecycleState: test.lifecycle, HealthStatus: "Healthy", LaunchTime: test.launchTime,
			}}
			op := UnregisteredReplacementOperation{
				InstanceID: "i-stuck", Phase: UnregisteredReplacementTerminatePending,
				StartedAt: testNow.Add(-time.Minute), Deadline: testNow.Add(time.Minute),
			}
			in.Status.UnregisteredReplacementOperation = &op
			plan := BuildPlan(in)
			if plan.Action != nil {
				t.Fatalf("invalid recovery target produced mutation %#v", plan.Action)
			}
			assertCondition(t, plan, ConditionScaling, test.wantReason)
		})
	}
}

func TestScaleOutClampsAtMaximumAndReportsCapacityCapped(t *testing.T) {
	in := baseInput()
	in.Spec.MaxNodes = 3
	in.ASG.MaxSize = 4
	in.ASG.DesiredCapacity = 2
	in.ASG.Instances = []ASGInstance{asgInstance("i-a"), asgInstance("i-b")}
	in.Nodes = []Node{
		node("node-a", "inc-a", "i-a", NodeBusy, "profile-1"),
		node("node-b", "inc-b", "i-b", NodeBusy, "profile-1"),
	}
	in.Demand.Queued = 5
	plan := BuildPlan(in)
	assertAction(t, plan, SetDesired{Capacity: 3})
	assertHasConditionType(t, plan, ConditionCapacityCapped)
	if plan.DesiredCapacity != 3 {
		t.Fatalf("desired=%d want 3", plan.DesiredCapacity)
	}
}

func TestScaleOutOnlyUsesAbsoluteIncreases(t *testing.T) {
	in := baseInput()
	in.Spec.MinNodes = 3
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{asgInstance("i-a")}
	in.Nodes = []Node{node("node-a", "inc-a", "i-a", NodeBusy, "profile-1")}
	in.Demand.Active.Running = 1
	plan := BuildPlan(in)
	assertAction(t, plan, SetDesired{Capacity: 3})

	in = baseInput()
	in.ASG.DesiredCapacity = 4
	in.Demand.Active.Running = 1
	plan = BuildPlan(in)
	if plan.Action != nil {
		t.Fatalf("planner must not lower desired capacity through SetDesired: %#v", plan.Action)
	}
	if plan.DesiredCapacity != 4 {
		t.Fatalf("desired=%d want current desired 4", plan.DesiredCapacity)
	}
}

func TestOversizedPreExistingFleetFailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
	}{
		{
			name: "desired exceeds policy maximum",
			mutate: func(in *Input) {
				in.Spec.MaxNodes = 3
				in.ASG.DesiredCapacity = 4
			},
		},
		{
			name: "instance inventory exceeds policy maximum",
			mutate: func(in *Input) {
				in.Spec.MaxNodes = 1
				in.ASG.DesiredCapacity = 1
				in.ASG.Instances = []ASGInstance{asgInstance("i-a"), asgInstance("i-b")}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			in.Demand.Queued = 10
			test.mutate(&in)
			plan := BuildPlan(in)
			if plan.Action != nil {
				t.Fatalf("oversized fleet produced mutation %#v", plan.Action)
			}
			if plan.DesiredCapacity != in.ASG.DesiredCapacity {
				t.Fatalf("desired=%d want observed %d", plan.DesiredCapacity, in.ASG.DesiredCapacity)
			}
			assertCondition(t, plan, ConditionDemandUnknown, "FleetExceedsPolicyMaximum")
		})
	}
}

func TestZeroDemandHealsMinimumCapacity(t *testing.T) {
	tests := []struct {
		name       string
		specMin    int
		asgMin     int
		desired    int
		want       int
		wantCapped bool
	}{
		{name: "zero-demand startup uses spec minimum", specMin: 1, asgMin: 0, desired: 0, want: 1},
		{name: "ASG desired drift uses ASG minimum", specMin: 1, asgMin: 2, desired: 1, want: 2},
		{name: "larger spec minimum wins", specMin: 3, asgMin: 1, desired: 1, want: 3},
		{name: "minimum is capped by effective maximum", specMin: 5, asgMin: 0, desired: 0, want: 3, wantCapped: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := baseInput()
			in.Spec.MinNodes = test.specMin
			in.ASG.MinSize = test.asgMin
			in.ASG.DesiredCapacity = test.desired
			if test.wantCapped {
				in.ASG.MaxSize = 3
			}
			plan := BuildPlan(in)
			assertAction(t, plan, SetDesired{Capacity: test.want})
			if plan.DesiredCapacity != test.want {
				t.Fatalf("desired=%d want %d", plan.DesiredCapacity, test.want)
			}
			if plan.Status.IdleSince != nil {
				t.Fatal("minimum healing incorrectly started idle scale-down timer")
			}
			assertHasConditionType(t, plan, ConditionScaling)
			if test.wantCapped {
				assertHasConditionType(t, plan, ConditionCapacityCapped)
			}
		})
	}
}

func TestZeroDemandMinimumHealingNeverDecreasesDesired(t *testing.T) {
	in := baseInput()
	in.Spec.MinNodes = 2
	in.ASG.MinSize = 1
	in.ASG.DesiredCapacity = 4
	plan := BuildPlan(in)
	if _, forbidden := plan.Action.(SetDesired); forbidden {
		t.Fatalf("minimum healing decreased desired capacity: %#v", plan.Action)
	}
	if plan.DesiredCapacity != 4 {
		t.Fatalf("desired=%d want observed 4", plan.DesiredCapacity)
	}
}

func TestScaleInRequiresContinuousIdleDelay(t *testing.T) {
	in := scaleInInput()
	start := BuildPlan(in)
	if start.Action != nil || start.Status.IdleSince == nil || !start.Status.IdleSince.Equal(testNow) {
		t.Fatalf("first idle observation = %#v", start)
	}

	current := start
	for elapsed := 15 * time.Second; elapsed <= 5*time.Minute; elapsed += 15 * time.Second {
		in.Status = current.Status
		in.Now = testNow.Add(elapsed)
		in.Demand.GeneratedAt = in.Now
		in.Nodes[0].LastHeartbeatAt = in.Now
		current = BuildPlan(in)
		if elapsed < 5*time.Minute && current.Action != nil {
			t.Fatalf("scaled in before delay at %s: %#v", elapsed, current.Action)
		}
	}
	ready := current
	assertAction(t, ready, RetireNode{NodeID: "node-a", Incarnation: "inc-a"})
	if ready.Status.ScaleInOperation == nil || ready.Status.ScaleInOperation.Phase != ScaleInRetirePending {
		t.Fatalf("retirement action was not preceded by durable operation: %#v", ready.Status.ScaleInOperation)
	}

	// Any demand before retirement starts resets the continuous idle window.
	in = scaleInInput()
	idle := BuildPlan(in)
	in.Status = idle.Status
	in.Now = testNow.Add(time.Minute)
	in.Demand.GeneratedAt = in.Now
	in.Demand.Queued = 1
	busy := BuildPlan(in)
	if busy.Status.IdleSince != nil {
		t.Fatal("demand did not reset idle window")
	}
}

func TestScaleInRestartsDelayAfterDemandObservationGap(t *testing.T) {
	in := scaleInInput()
	idle := testNow.Add(-10 * time.Minute)
	in.Status.IdleSince = &idle
	in.Status.LastFreshDemandAt = testNow.Add(-time.Minute)
	plan := BuildPlan(in)
	if plan.Action != nil {
		t.Fatalf("observation gap incorrectly counted as continuous idle: %#v", plan.Action)
	}
	if plan.Status.IdleSince == nil || !plan.Status.IdleSince.Equal(testNow) {
		t.Fatalf("idle delay was not restarted: %#v", plan.Status.IdleSince)
	}
}

func TestScaleInCandidateIsDeterministicExactAndMature(t *testing.T) {
	in := scaleInInput()
	idle := testNow.Add(-in.Spec.ScaleDownDelay)
	in.Status.IdleSince = &idle
	in.Status.LastFreshDemandAt = testNow.Add(-10 * time.Second)
	in.Nodes = []Node{
		node("node-z", "inc-z", "i-z", NodeReady, "profile-1"),
		node("node-u", "inc-u", "i-u", NodeReady, UnassignedProfile),
		node("node-new", "inc-new", "i-new", NodeReady, "profile-1"),
		node("node-a", "inc-a", "i-a", NodeReady, "profile-1"),
	}
	in.Nodes[2].RegisteredAt = testNow.Add(-time.Minute)
	in.ASG.Instances = []ASGInstance{
		asgInstance("i-z"), asgInstance("i-u"), asgInstance("i-new"), asgInstance("i-a"),
	}
	in.ASG.DesiredCapacity = 4
	plan := BuildPlan(in)
	assertAction(t, plan, RetireNode{NodeID: "node-a", Incarnation: "inc-a"})
}

func TestScaleInNeverUsesGenericDesiredDecrease(t *testing.T) {
	in := scaleInInput()
	idle := testNow.Add(-in.Spec.ScaleDownDelay)
	in.Status.IdleSince = &idle
	in.Status.LastFreshDemandAt = testNow.Add(-10 * time.Second)
	plan := BuildPlan(in)
	if _, forbidden := plan.Action.(SetDesired); forbidden {
		t.Fatalf("scale in used generic desired decrease: %#v", plan.Action)
	}
	if plan.DesiredCapacity != in.ASG.DesiredCapacity {
		t.Fatalf("desired=%d want unchanged %d", plan.DesiredCapacity, in.ASG.DesiredCapacity)
	}
}

func TestScaleInOperationCrashRecovery(t *testing.T) {
	tests := []struct {
		name       string
		node       Node
		phase      ScaleInPhase
		wantAction Action
		wantReason string
	}{
		{
			name:       "reissue retirement after persist before action crash",
			node:       node("node-a", "inc-a", "i-a", NodeReady, "profile-1"),
			phase:      ScaleInRetirePending,
			wantAction: RetireNode{NodeID: "node-a", Incarnation: "inc-a"},
			wantReason: "RetiringIdleNode",
		},
		{
			name:       "wait for active drain",
			node:       drainingNode(2),
			phase:      ScaleInRetirePending,
			wantReason: "WaitingForNodeToDrain",
		},
		{
			name:       "offline drained node",
			node:       drainingNode(0),
			phase:      ScaleInRetirePending,
			wantAction: OfflineNode{NodeID: "node-a", Incarnation: "inc-a"},
			wantReason: "TakingRetiredNodeOffline",
		},
		{
			name:       "reissue normal termination",
			node:       retiredOfflineNode(),
			phase:      ScaleInTerminateDecrementPending,
			wantAction: TerminateInstance{InstanceID: "i-a", DecrementDesiredCapacity: true},
			wantReason: "TerminatingIdleInstance",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := scaleInInput()
			op := operation("node-a", "inc-a", "i-a")
			op.Phase = test.phase
			in.Status.ScaleInOperation = &op
			in.Nodes = []Node{test.node}
			plan := BuildPlan(in)
			assertAction(t, plan, test.wantAction)
			assertConditionReason(t, plan, test.wantReason)
		})
	}
}

func TestRetirementIsIrreversibleWhenDemandReturns(t *testing.T) {
	tests := []struct {
		name       string
		node       Node
		wantAction Action
	}{
		{
			name:       "continue drain",
			node:       drainingNode(0),
			wantAction: OfflineNode{NodeID: "node-a", Incarnation: "inc-a"},
		},
		{
			name:       "replace offline retired instance",
			node:       retiredOfflineNode(),
			wantAction: TerminateInstance{InstanceID: "i-a", DecrementDesiredCapacity: false},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := scaleInInput()
			op := operation("node-a", "inc-a", "i-a")
			in.Status.ScaleInOperation = &op
			in.Nodes = []Node{test.node}
			in.Demand.Queued = 1
			plan := BuildPlan(in)
			assertAction(t, plan, test.wantAction)
			if plan.Status.ScaleInOperation == nil {
				t.Fatal("demand canceled an irreversible retirement")
			}
			if plan.Status.IdleSince != nil {
				t.Fatal("returned demand did not clear idle time")
			}
		})
	}
}

func TestScaleInSafetyClearsMissingOrChangedTargets(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Input)
	}{
		{"node absent", func(in *Input) { in.Nodes = nil }},
		{"incarnation changed", func(in *Input) { in.Nodes[0].Incarnation = "inc-new" }},
		{"node moved instance", func(in *Input) { in.Nodes[0].InstanceID = "i-new" }},
		{"instance absent", func(in *Input) { in.ASG.Instances = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := scaleInInput()
			op := operation("node-a", "inc-a", "i-a")
			in.Status.ScaleInOperation = &op
			in.Nodes[0].State = NodeOffline
			test.mutate(&in)
			plan := BuildPlan(in)
			if plan.Action != nil {
				t.Fatalf("changed target produced action %#v", plan.Action)
			}
			if plan.Status.ScaleInOperation != nil {
				t.Fatalf("changed target did not clear operation: %#v", plan.Status.ScaleInOperation)
			}
			assertCondition(t, plan, ConditionReady, "ScaleInTargetGone")
		})
	}
}

func TestScaleInRetiresOfflineTargetBeforeTermination(t *testing.T) {
	in := scaleInInput()
	op := operation("node-a", "inc-a", "i-a")
	in.Status.ScaleInOperation = &op
	in.Nodes[0].State = NodeOffline
	in.Nodes[0].LastHeartbeatAt = testNow.Add(-2 * in.Spec.NodeHeartbeatTimeout)
	plan := BuildPlan(in)
	assertAction(t, plan, RetireNode{NodeID: "node-a", Incarnation: "inc-a"})
	if plan.Status.ScaleInOperation == nil {
		t.Fatal("untombstoned target unexpectedly discarded recovery state")
	}
	assertCondition(t, plan, ConditionScaling, "RetiringOfflineScaleInTarget")
}

func TestScaleInCrashWindowOfflineBeforeRetireConvergesSafely(t *testing.T) {
	in := scaleInInput()
	op := operation("node-a", "inc-a", "i-a")
	op.Phase = ScaleInRetirePending
	in.Status.ScaleInOperation = &op
	in.Nodes[0].State = NodeOffline
	in.Nodes[0].LastHeartbeatAt = testNow.Add(-time.Hour)

	// The node went offline after the planner persisted the WAL but before
	// RetireNode reached the store. Recovery reissues retirement for the exact
	// incarnation; it must not jump directly to EC2 termination.
	retire := BuildPlan(in)
	assertAction(t, retire, RetireNode{NodeID: "node-a", Incarnation: "inc-a"})
	if _, unsafe := retire.Action.(TerminateInstance); unsafe {
		t.Fatal("offline node was terminated before its retirement tombstone")
	}

	// Another crash before applying RetireNode repeats only that idempotent
	// exact-incarnation action.
	in.Status = retire.Status
	retryRetire := BuildPlan(in)
	assertAction(t, retryRetire, RetireNode{NodeID: "node-a", Incarnation: "inc-a"})

	// Once the store exposes the durable tombstone, the already-offline node
	// can proceed to targeted termination without relying on heartbeat.
	in.Status = retryRetire.Status
	in.Nodes[0].RetirementRequested = true
	terminate := BuildPlan(in)
	action := TerminateInstance{InstanceID: "i-a", DecrementDesiredCapacity: true}
	assertAction(t, terminate, action)

	// Persisting AWS acceptance suppresses repeated termination calls.
	in.Status = ActionSucceeded(terminate.Status, action)
	wait := BuildPlan(in)
	if wait.Action != nil {
		t.Fatalf("accepted termination was repeated: %#v", wait.Action)
	}
	assertCondition(t, wait, ConditionScaling, "WaitingForInstanceTermination")

	// Fresh ASG inventory finally proves completion and clears the WAL.
	in.Status = wait.Status
	in.ASG.Instances = nil
	complete := BuildPlan(in)
	if complete.Action != nil || complete.Status.ScaleInOperation != nil {
		t.Fatalf("completed crash-window recovery did not converge: %#v", complete)
	}
}

func TestOfflineRetirementTombstoneAllowsRecoveryAfterHeartbeatExpiry(t *testing.T) {
	in := scaleInInput()
	op := operation("node-a", "inc-a", "i-a")
	op.Phase = ScaleInOfflinePending
	in.Status.ScaleInOperation = &op
	in.Nodes = []Node{retiredOfflineNode()}
	in.Nodes[0].LastHeartbeatAt = testNow.Add(-time.Hour)
	plan := BuildPlan(in)
	assertAction(t, plan, TerminateInstance{InstanceID: "i-a", DecrementDesiredCapacity: true})
	assertCondition(t, plan, ConditionScaling, "TerminatingIdleInstance")
}

func TestOfflineIssuedTerminationWaitsAfterHeartbeatExpiry(t *testing.T) {
	in := scaleInInput()
	op := operation("node-a", "inc-a", "i-a")
	op.Phase = ScaleInTerminateDecrementIssued
	in.Status.ScaleInOperation = &op
	in.Nodes = []Node{retiredOfflineNode()}
	in.Nodes[0].LastHeartbeatAt = testNow.Add(-time.Hour)
	plan := BuildPlan(in)
	if plan.Action != nil {
		t.Fatalf("issued termination was repeated after downtime: %#v", plan.Action)
	}
	assertCondition(t, plan, ConditionScaling, "WaitingForInstanceTermination")
}

func TestExpiredScaleInOperationFailsClosed(t *testing.T) {
	tests := []struct {
		name  string
		node  Node
		phase ScaleInPhase
	}{
		{
			name:  "draining",
			node:  drainingNode(0),
			phase: ScaleInOfflinePending,
		},
		{
			name: "stale heartbeat",
			node: func() Node {
				n := drainingNode(0)
				n.LastHeartbeatAt = testNow.Add(-time.Hour)
				return n
			}(),
			phase: ScaleInOfflinePending,
		},
		{
			name:  "offline before termination",
			node:  retiredOfflineNode(),
			phase: ScaleInTerminateDecrementPending,
		},
		{
			name:  "termination already issued",
			node:  retiredOfflineNode(),
			phase: ScaleInTerminateDecrementIssued,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := scaleInInput()
			op := operation("node-a", "inc-a", "i-a")
			op.Phase = test.phase
			op.Deadline = testNow
			in.Status.ScaleInOperation = &op
			in.Nodes = []Node{test.node}
			plan := BuildPlan(in)
			if plan.Action != nil {
				t.Fatalf("expired operation produced action %#v", plan.Action)
			}
			if plan.Status.ScaleInOperation == nil || plan.Status.ScaleInOperation.Phase != test.phase {
				t.Fatalf("expired operation was mutated or discarded: %#v", plan.Status.ScaleInOperation)
			}
			assertCondition(t, plan, ConditionScaling, "ScaleInDeadlineExceeded")
		})
	}
}

func TestExpiredScaleInOperationStillCompletesWhenInstanceIsGone(t *testing.T) {
	in := scaleInInput()
	op := operation("node-a", "inc-a", "i-a")
	op.Phase = ScaleInTerminateDecrementIssued
	op.Deadline = testNow.Add(-time.Minute)
	in.Status.ScaleInOperation = &op
	in.Nodes[0].State = NodeOffline
	in.Nodes[0].RetirementRequested = true
	in.ASG.Instances = nil
	plan := BuildPlan(in)
	if plan.Action != nil || plan.Status.ScaleInOperation != nil {
		t.Fatalf("expired completed operation was not cleared: %#v", plan)
	}
	assertCondition(t, plan, ConditionReady, "ScaleInTargetGone")
}

func TestCompletedScaleInClearsOperationWhenInstanceDisappears(t *testing.T) {
	in := scaleInInput()
	op := operation("node-a", "inc-a", "i-a")
	op.Phase = ScaleInTerminateDecrementPending
	in.Status.ScaleInOperation = &op
	in.Nodes[0].State = NodeOffline
	in.Nodes[0].RetirementRequested = true
	in.ASG.Instances = nil
	plan := BuildPlan(in)
	if plan.Action != nil || plan.Status.ScaleInOperation != nil {
		t.Fatalf("completed operation was not cleared: %#v", plan)
	}
}

func TestTerminationSuccessIsPersistedAndPreventsPollingAWS(t *testing.T) {
	tests := []struct {
		name      string
		decrement bool
		pending   ScaleInPhase
		issued    ScaleInPhase
	}{
		{"decrement", true, ScaleInTerminateDecrementPending, ScaleInTerminateDecrementIssued},
		{"replacement", false, ScaleInTerminateReplacementPending, ScaleInTerminateReplacementIssued},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := scaleInInput()
			op := operation("node-a", "inc-a", "i-a")
			op.Phase = test.pending
			in.Status.ScaleInOperation = &op
			in.Nodes[0].State = NodeOffline
			in.Nodes[0].RetirementRequested = true

			// A crash before the success status is patched safely retries the
			// same targeted request.
			beforePatch := BuildPlan(in)
			action := TerminateInstance{InstanceID: "i-a", DecrementDesiredCapacity: test.decrement}
			assertAction(t, beforePatch, action)

			// Once AWS acceptance is patched durably, reconciles wait for the
			// instance to disappear instead of hammering Terminate.
			in.Status = ActionSucceeded(beforePatch.Status, action)
			if in.Status.ScaleInOperation == nil || in.Status.ScaleInOperation.Phase != test.issued {
				t.Fatalf("phase=%#v want %s", in.Status.ScaleInOperation, test.issued)
			}
			afterPatch := BuildPlan(in)
			if afterPatch.Action != nil {
				t.Fatalf("issued termination was repeated: %#v", afterPatch.Action)
			}
			assertCondition(t, afterPatch, ConditionScaling, "WaitingForInstanceTermination")

			in.ASG.Instances = nil
			complete := BuildPlan(in)
			if complete.Action != nil || complete.Status.ScaleInOperation != nil {
				t.Fatalf("instance disappearance did not complete operation: %#v", complete)
			}
		})
	}
}

func TestActionSucceededIgnoresUnrelatedActions(t *testing.T) {
	op := operation("node-a", "inc-a", "i-a")
	op.Phase = ScaleInTerminateDecrementPending
	status := Status{ScaleInOperation: &op}
	got := ActionSucceeded(status, TerminateInstance{InstanceID: "i-other", DecrementDesiredCapacity: true})
	if got.ScaleInOperation == nil || got.ScaleInOperation.Phase != ScaleInTerminateDecrementPending {
		t.Fatalf("unrelated action changed operation: %#v", got.ScaleInOperation)
	}
}

func TestConditionsHaveBoundedTypesAndReasons(t *testing.T) {
	allowedTypes := map[ConditionType]bool{
		ConditionDemandUnknown: true, ConditionProfileMismatch: true, ConditionCapacityCapped: true,
		ConditionScaling: true, ConditionReady: true,
	}
	inputs := []Input{baseInput(), scaleInInput()}
	inputs[0].Demand.ProfileMismatches = 987654321
	for _, in := range inputs {
		plan := BuildPlan(in)
		if len(plan.Status.Conditions) == 0 || len(plan.Status.Conditions) > 3 {
			t.Fatalf("unexpected condition cardinality: %#v", plan.Status.Conditions)
		}
		for _, condition := range plan.Status.Conditions {
			if !allowedTypes[condition.Type] {
				t.Fatalf("unbounded condition type %q", condition.Type)
			}
			if condition.Reason == "987654321" {
				t.Fatalf("demand value leaked into condition reason: %#v", condition)
			}
		}
	}
}

func baseInput() Input {
	spec := PoolSpec{
		Name: "pool-a", Architecture: "x86_64", ProfileRevision: "profile-1",
		MinNodes: 0, MaxNodes: 10, MaxMicroVMsPerNode: 1,
		ScaleDownDelay: 5 * time.Minute, RegistrationGrace: 2 * time.Minute,
		DemandFreshness: 30 * time.Second, NodeHeartbeatTimeout: 45 * time.Second,
		ScaleInOperationLimit: 10 * time.Minute,
		AWSGroup:              AWSGroupIdentity{Partition: "aws", AccountID: "123456789012", Region: "us-east-1", AutoScalingGroupName: "ampule-pool-a"},
		LaunchTemplate:        LaunchTemplateIdentity{ID: "lt-123", Version: "7"}, PolicyRevision: "policy-1",
	}
	return Input{
		Now: testNow, Spec: spec, Demand: Demand{GeneratedAt: testNow},
		ASG: ASGState{
			Group: spec.AWSGroup, LaunchTemplate: spec.LaunchTemplate, PolicyRevision: spec.PolicyRevision,
			DesiredCapacity: 0, MinSize: 0, MaxSize: 10,
		},
	}
}

func scaleInInput() Input {
	in := baseInput()
	in.ASG.DesiredCapacity = 1
	in.ASG.Instances = []ASGInstance{asgInstance("i-a")}
	in.Nodes = []Node{node("node-a", "inc-a", "i-a", NodeReady, "profile-1")}
	return in
}

func node(id, incarnation, instanceID string, state NodeState, profile string) Node {
	return Node{
		ID: id, Incarnation: incarnation, InstanceID: instanceID, State: state,
		ProfileRevision: profile, RegisteredAt: testNow.Add(-10 * time.Minute), LastHeartbeatAt: testNow,
	}
}

func drainingNode(active int64) Node {
	n := node("node-a", "inc-a", "i-a", NodeDraining, "profile-1")
	n.Active = active
	n.RetirementRequested = true
	return n
}

func retiredOfflineNode() Node {
	n := node("node-a", "inc-a", "i-a", NodeOffline, "profile-1")
	n.RetirementRequested = true
	return n
}

func asgInstance(id string) ASGInstance {
	return ASGInstance{InstanceID: id, LifecycleState: "InService", HealthStatus: "Healthy", LaunchTime: testNow.Add(-20 * time.Minute)}
}

func asgInstanceWithState(id, state string) ASGInstance {
	instance := asgInstance(id)
	instance.LifecycleState = state
	return instance
}

func withLaunchTime(instance ASGInstance, launchTime time.Time) ASGInstance {
	instance.LaunchTime = launchTime
	return instance
}

func operation(nodeID, incarnation, instanceID string) ScaleInOperation {
	return ScaleInOperation{
		NodeID: nodeID, Incarnation: incarnation, InstanceID: instanceID,
		Phase: ScaleInRetirePending, StartedAt: testNow.Add(-time.Minute), Deadline: testNow.Add(9 * time.Minute),
	}
}

func assertAction(t *testing.T, plan Plan, want Action) {
	t.Helper()
	if !reflect.DeepEqual(plan.Action, want) {
		t.Fatalf("action=%#v want %#v", plan.Action, want)
	}
}

func assertCondition(t *testing.T, plan Plan, wantType ConditionType, wantReason string) {
	t.Helper()
	if len(plan.Status.Conditions) != 1 || plan.Status.Conditions[0].Type != wantType || plan.Status.Conditions[0].Reason != wantReason {
		t.Fatalf("conditions=%#v want %s/%s", plan.Status.Conditions, wantType, wantReason)
	}
}

func assertHasConditionType(t *testing.T, plan Plan, want ConditionType) {
	t.Helper()
	for _, condition := range plan.Status.Conditions {
		if condition.Type == want {
			return
		}
	}
	t.Fatalf("conditions=%#v missing %s", plan.Status.Conditions, want)
}

func assertNoConditionType(t *testing.T, plan Plan, unwanted ConditionType) {
	t.Helper()
	for _, condition := range plan.Status.Conditions {
		if condition.Type == unwanted {
			t.Fatalf("conditions=%#v unexpectedly contain %s", plan.Status.Conditions, unwanted)
		}
	}
}

func assertConditionReason(t *testing.T, plan Plan, want string) {
	t.Helper()
	for _, condition := range plan.Status.Conditions {
		if condition.Reason == want {
			return
		}
	}
	t.Fatalf("conditions=%#v missing reason %s", plan.Status.Conditions, want)
}
