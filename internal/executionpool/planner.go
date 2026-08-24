// Package executionpool contains the pure planning logic for reconciling an
// Ampule execution pool with its AWS Auto Scaling group. It deliberately does
// not call AWS, Kubernetes, or the Ampule control plane; callers persist the
// returned status before applying the optional action.
package executionpool

import (
	"sort"
	"time"
)

const (
	UnassignedProfile       = "unassigned"
	defaultDemandFreshness  = 30 * time.Second
	defaultHeartbeatTimeout = 45 * time.Second
	defaultOperationTimeout = 10 * time.Minute
)

type PoolSpec struct {
	Name                  string
	Architecture          string
	ProfileRevision       string
	MinNodes              int
	MaxNodes              int
	MaxMicroVMsPerNode    int
	ScaleDownDelay        time.Duration
	RegistrationGrace     time.Duration
	DemandFreshness       time.Duration
	NodeHeartbeatTimeout  time.Duration
	ScaleInOperationLimit time.Duration
	AWSGroup              AWSGroupIdentity
	LaunchTemplate        LaunchTemplateIdentity
	PolicyRevision        string
}

type AWSGroupIdentity struct {
	Partition            string
	AccountID            string
	Region               string
	AutoScalingGroupName string
}

type LaunchTemplateIdentity struct {
	ID      string
	Version string
}

type Demand struct {
	GeneratedAt       time.Time
	Queued            int64
	Active            ActivePhases
	EligibleSlots     int64
	ProfileMismatches int64
}

type ActivePhases struct {
	Provisioning  int64
	Booting       int64
	Running       int64
	Checkpointing int64
}

func (p ActivePhases) Total() int64 {
	return p.Provisioning + p.Booting + p.Running + p.Checkpointing
}

type NodeState string

const (
	NodeReady    NodeState = "ready"
	NodeBusy     NodeState = "busy"
	NodeDraining NodeState = "draining"
	NodeOffline  NodeState = "offline"
)

type Node struct {
	ID                  string
	Incarnation         string
	InstanceID          string
	State               NodeState
	Active              int64
	ProfileRevision     string
	RegisteredAt        time.Time
	LastHeartbeatAt     time.Time
	RetirementRequested bool
}

type ASGState struct {
	Group           AWSGroupIdentity
	LaunchTemplate  LaunchTemplateIdentity
	PolicyRevision  string
	DesiredCapacity int
	MinSize         int
	MaxSize         int
	Instances       []ASGInstance
}

type ASGInstance struct {
	InstanceID     string
	LifecycleState string
	HealthStatus   string
	LaunchTime     time.Time
}

type ScaleInPhase string

const (
	ScaleInRetirePending               ScaleInPhase = "retire_pending"
	ScaleInOfflinePending              ScaleInPhase = "offline_pending"
	ScaleInTerminateDecrementPending   ScaleInPhase = "terminate_decrement_pending"
	ScaleInTerminateReplacementPending ScaleInPhase = "terminate_replacement_pending"
	ScaleInTerminateDecrementIssued    ScaleInPhase = "terminate_decrement_issued"
	ScaleInTerminateReplacementIssued  ScaleInPhase = "terminate_replacement_issued"
)

type ScaleInOperation struct {
	NodeID      string
	Incarnation string
	InstanceID  string
	Phase       ScaleInPhase
	StartedAt   time.Time
	Deadline    time.Time
}

type UnregisteredReplacementPhase string

const (
	UnregisteredReplacementTerminatePending UnregisteredReplacementPhase = "terminate_pending"
	UnregisteredReplacementTerminateIssued  UnregisteredReplacementPhase = "terminate_issued"
)

type UnregisteredReplacementOperation struct {
	InstanceID string
	Phase      UnregisteredReplacementPhase
	StartedAt  time.Time
	Deadline   time.Time
}

type Status struct {
	IdleSince                        *time.Time
	LastFreshDemandAt                time.Time
	ScaleInOperation                 *ScaleInOperation
	UnregisteredReplacementOperation *UnregisteredReplacementOperation
	Conditions                       []Condition
}

type ConditionType string

const (
	ConditionDemandUnknown   ConditionType = "DemandUnknown"
	ConditionProfileMismatch ConditionType = "ProfileMismatch"
	ConditionCapacityCapped  ConditionType = "CapacityCapped"
	ConditionScaling         ConditionType = "Scaling"
	ConditionReady           ConditionType = "Ready"
)

type Condition struct {
	Type   ConditionType
	Reason string
}

type Action interface {
	isExecutionPoolAction()
}

type SetDesired struct {
	Capacity int
}

func (SetDesired) isExecutionPoolAction() {}

type RetireNode struct {
	NodeID      string
	Incarnation string
}

func (RetireNode) isExecutionPoolAction() {}

type OfflineNode struct {
	NodeID      string
	Incarnation string
}

func (OfflineNode) isExecutionPoolAction() {}

type TerminateInstance struct {
	InstanceID               string
	DecrementDesiredCapacity bool
}

func (TerminateInstance) isExecutionPoolAction() {}

type Plan struct {
	DesiredCapacity int
	Status          Status
	Action          Action
}

type Input struct {
	Now             time.Time
	Spec            PoolSpec
	Demand          Demand
	Nodes           []Node
	ASG             ASGState
	Status          Status
	SuppressScaleIn bool
	// InventoryTruncated holds ordinary capacity mutations while allowing the
	// separately targeted termination lifecycle state machine to make progress.
	InventoryTruncated bool
}

// BuildPlan returns the next durable status and, at most, one external action.
// The caller MUST persist Plan.Status before applying Plan.Action.
func BuildPlan(in Input) Plan {
	status := cloneStatus(in.Status)
	plan := Plan{DesiredCapacity: in.ASG.DesiredCapacity, Status: status}

	if reason := validateInput(in); reason != "" {
		plan.Status.Conditions = []Condition{{Type: ConditionDemandUnknown, Reason: reason}}
		return plan
	}
	if !sameFleet(in.Spec, in.ASG) {
		plan.Status.Conditions = []Condition{{Type: ConditionProfileMismatch, Reason: "FleetConfigurationMismatch"}}
		return plan
	}
	if in.Status.ScaleInOperation != nil && in.Status.UnregisteredReplacementOperation != nil {
		plan.Status.Conditions = []Condition{{Type: ConditionDemandUnknown, Reason: "ConflictingOperations"}}
		return plan
	}
	if in.SuppressScaleIn && in.Status.ScaleInOperation != nil {
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "TerminationLifecycleActive"}}
		return plan
	}
	freshness := demandFreshness(in.Spec)
	continuousDemand := !plan.Status.LastFreshDemandAt.IsZero() &&
		!in.Demand.GeneratedAt.Before(plan.Status.LastFreshDemandAt) &&
		in.Demand.GeneratedAt.Sub(plan.Status.LastFreshDemandAt) <= freshness
	plan.Status.LastFreshDemandAt = in.Demand.GeneratedAt

	profileMismatch := in.Demand.ProfileMismatches > 0 || hasMismatchedOperationalNodes(in)
	active := in.Demand.Active.Total()
	hasDemand := in.Demand.Queued > 0 || active > 0

	if in.Status.ScaleInOperation != nil {
		plan = resumeScaleIn(plan, in, hasDemand)
		if profileMismatch {
			plan.Status.Conditions = prependCondition(plan.Status.Conditions, Condition{Type: ConditionProfileMismatch, Reason: "IncompatibleNodesExcluded"})
		}
		return plan
	}
	if in.Status.UnregisteredReplacementOperation != nil {
		plan = resumeUnregisteredReplacement(plan, in)
		if profileMismatch {
			plan.Status.Conditions = prependCondition(plan.Status.Conditions, Condition{Type: ConditionProfileMismatch, Reason: "IncompatibleNodesExcluded"})
		}
		return plan
	}
	if in.Demand.Queued > 0 {
		if replacement, handled := planUnregisteredReplacement(plan, in); handled {
			plan = replacement
			if profileMismatch {
				plan.Status.Conditions = prependCondition(plan.Status.Conditions, Condition{Type: ConditionProfileMismatch, Reason: "IncompatibleNodesExcluded"})
			}
			return plan
		}
	}

	if hasDemand {
		plan.Status.IdleSince = nil
		plan = planScaleOut(plan, in)
	} else {
		if healed, handled := planMinimumCapacity(plan, in); handled {
			plan = healed
			if profileMismatch {
				plan.Status.Conditions = prependCondition(plan.Status.Conditions, Condition{Type: ConditionProfileMismatch, Reason: "IncompatibleNodesExcluded"})
			}
			return plan
		}
		if !continuousDemand {
			plan.Status.IdleSince = nil
		}
		if in.SuppressScaleIn {
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "TerminationLifecycleActive"}}
		} else {
			plan = planScaleIn(plan, in)
		}
	}
	if profileMismatch {
		plan.Status.Conditions = prependCondition(plan.Status.Conditions, Condition{Type: ConditionProfileMismatch, Reason: "IncompatibleNodesExcluded"})
	}
	return plan
}

func planMinimumCapacity(plan Plan, in Input) (Plan, bool) {
	minimum := in.Spec.MinNodes
	if in.ASG.MinSize > minimum {
		minimum = in.ASG.MinSize
	}
	maximum := in.Spec.MaxNodes
	if in.ASG.MaxSize < maximum {
		maximum = in.ASG.MaxSize
	}
	capped := minimum > maximum
	if capped {
		minimum = maximum
	}
	if in.ASG.DesiredCapacity < minimum {
		plan.DesiredCapacity = minimum
		plan.Status.IdleSince = nil
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "HealingMinimumCapacity"}}
		if capped {
			plan.Status.Conditions = prependCondition(plan.Status.Conditions, Condition{Type: ConditionCapacityCapped, Reason: "MaximumNodesReached"})
		}
		plan.Action = SetDesired{Capacity: minimum}
		return plan, true
	}
	if capped && in.ASG.DesiredCapacity < maxInt(in.Spec.MinNodes, in.ASG.MinSize) {
		plan.Status.IdleSince = nil
		plan.Status.Conditions = []Condition{{Type: ConditionCapacityCapped, Reason: "MaximumNodesReached"}}
		return plan, true
	}
	return plan, false
}

// ActionSucceeded advances durable status after an external action succeeds.
// In particular, it records that targeted AWS termination was accepted so a
// reconciler waits for instance disappearance instead of calling AWS on every
// poll. The controller must persist the returned status.
func ActionSucceeded(status Status, action Action) Status {
	result := cloneStatus(status)
	terminate, ok := action.(TerminateInstance)
	if !ok {
		return result
	}
	if op := result.ScaleInOperation; op != nil && terminate.InstanceID == op.InstanceID {
		if terminate.DecrementDesiredCapacity && op.Phase == ScaleInTerminateDecrementPending {
			op.Phase = ScaleInTerminateDecrementIssued
		}
		if !terminate.DecrementDesiredCapacity && op.Phase == ScaleInTerminateReplacementPending {
			op.Phase = ScaleInTerminateReplacementIssued
		}
	}
	if op := result.UnregisteredReplacementOperation; op != nil && terminate.InstanceID == op.InstanceID &&
		!terminate.DecrementDesiredCapacity && op.Phase == UnregisteredReplacementTerminatePending {
		op.Phase = UnregisteredReplacementTerminateIssued
	}
	return result
}

func planUnregisteredReplacement(plan Plan, in Input) (Plan, bool) {
	registered := make(map[string]struct{}, len(in.Nodes))
	for _, node := range in.Nodes {
		if node.InstanceID != "" {
			registered[node.InstanceID] = struct{}{}
		}
	}
	candidates := make([]ASGInstance, 0)
	for _, instance := range in.ASG.Instances {
		if instance.InstanceID == "" {
			continue
		}
		if _, ok := registered[instance.InstanceID]; ok {
			continue
		}
		if instance.LaunchTime.IsZero() || instance.LaunchTime.After(in.Now) {
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "UnregisteredInstanceLaunchTimeInvalid"}}
			return plan, true
		}
		if instance.LifecycleState != "InService" {
			continue
		}
		if in.Now.Sub(instance.LaunchTime) <= in.Spec.RegistrationGrace {
			continue
		}
		candidates = append(candidates, instance)
	}
	if len(candidates) == 0 {
		return plan, false
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].LaunchTime.Equal(candidates[j].LaunchTime) {
			return candidates[i].LaunchTime.Before(candidates[j].LaunchTime)
		}
		return candidates[i].InstanceID < candidates[j].InstanceID
	})
	limit := in.Spec.ScaleInOperationLimit
	if limit <= 0 {
		limit = defaultOperationTimeout
	}
	op := &UnregisteredReplacementOperation{
		InstanceID: candidates[0].InstanceID,
		Phase:      UnregisteredReplacementTerminatePending,
		StartedAt:  in.Now,
		Deadline:   in.Now.Add(limit),
	}
	plan.Status.UnregisteredReplacementOperation = op
	plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "ReplacingUnregisteredInstance"}}
	plan.Action = TerminateInstance{InstanceID: op.InstanceID, DecrementDesiredCapacity: false}
	return plan, true
}

func resumeUnregisteredReplacement(plan Plan, in Input) Plan {
	op := *in.Status.UnregisteredReplacementOperation
	instance, instanceOK := exactInstance(in.ASG.Instances, op.InstanceID)
	if !instanceOK {
		plan.Status.UnregisteredReplacementOperation = nil
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "UnregisteredReplacementTargetGone"}}
		return plan
	}
	registered := false
	for _, node := range in.Nodes {
		if node.InstanceID == op.InstanceID {
			registered = true
			break
		}
	}
	if registered && op.Phase == UnregisteredReplacementTerminatePending {
		plan.Status.UnregisteredReplacementOperation = nil
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "UnregisteredReplacementTargetRegistered"}}
		return plan
	}
	if instance.LaunchTime.IsZero() || instance.LaunchTime.After(in.Now) {
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "UnregisteredInstanceLaunchTimeInvalid"}}
		return plan
	}
	if op.Deadline.IsZero() || !in.Now.Before(op.Deadline) {
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "UnregisteredReplacementDeadlineExceeded"}}
		return plan
	}
	if op.Phase == UnregisteredReplacementTerminateIssued {
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "WaitingForUnregisteredInstanceTermination"}}
		return plan
	}
	if instance.LifecycleState != "InService" {
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "UnregisteredReplacementTargetNotInService"}}
		return plan
	}
	if op.Phase != UnregisteredReplacementTerminatePending {
		plan.Status.Conditions = []Condition{{Type: ConditionDemandUnknown, Reason: "InvalidUnregisteredReplacementPhase"}}
		return plan
	}
	plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "ReplacingUnregisteredInstance"}}
	plan.Action = TerminateInstance{InstanceID: op.InstanceID, DecrementDesiredCapacity: false}
	return plan
}

func validateInput(in Input) string {
	if in.InventoryTruncated {
		return "NodeInventoryTruncated"
	}
	if in.Now.IsZero() || in.Spec.Name == "" || in.Spec.Architecture == "" || in.Spec.ProfileRevision == "" || in.Spec.PolicyRevision == "" {
		return "InvalidConfiguration"
	}
	if in.Spec.AWSGroup.Partition == "" || in.Spec.AWSGroup.AccountID == "" || in.Spec.AWSGroup.Region == "" || in.Spec.AWSGroup.AutoScalingGroupName == "" ||
		in.Spec.LaunchTemplate.ID == "" || in.Spec.LaunchTemplate.Version == "" {
		return "InvalidConfiguration"
	}
	if in.Spec.MaxMicroVMsPerNode != 1 {
		return "UnsupportedNodeDensity"
	}
	if in.Spec.MinNodes < 0 || in.Spec.MaxNodes < in.Spec.MinNodes || in.Spec.ScaleDownDelay < 0 || in.Spec.RegistrationGrace < 0 {
		return "InvalidConfiguration"
	}
	if in.ASG.DesiredCapacity < 0 || in.ASG.MinSize < 0 || in.ASG.MaxSize < in.ASG.MinSize {
		return "InvalidFleetState"
	}
	// Retained and lifecycle-wait instances are already leaving the capacity
	// set. AWS can legitimately report them alongside replacement instances at
	// the configured maximum; counting them here would deadlock the lifecycle
	// cleanup that removes them.
	if in.ASG.DesiredCapacity > in.Spec.MaxNodes || capacityBearingASGInstances(in.ASG.Instances) > in.Spec.MaxNodes {
		return "FleetExceedsPolicyMaximum"
	}
	if in.Demand.Queued < 0 || in.Demand.EligibleSlots < 0 || in.Demand.ProfileMismatches < 0 ||
		in.Demand.Active.Provisioning < 0 || in.Demand.Active.Booting < 0 || in.Demand.Active.Running < 0 || in.Demand.Active.Checkpointing < 0 {
		return "InvalidDemand"
	}
	if _, ok := checkedActiveTotal(in.Demand.Active); !ok {
		return "InvalidDemand"
	}
	freshness := demandFreshness(in.Spec)
	if in.Demand.GeneratedAt.IsZero() || in.Demand.GeneratedAt.After(in.Now) || in.Now.Sub(in.Demand.GeneratedAt) > freshness {
		return "StaleDemand"
	}
	return ""
}

func capacityBearingASGInstances(instances []ASGInstance) int {
	count := 0
	for _, instance := range instances {
		if instance.LifecycleState == "Terminating:Wait" || instance.LifecycleState == "Terminating:Retained" {
			continue
		}
		count++
	}
	return count
}

func sameFleet(spec PoolSpec, asg ASGState) bool {
	return spec.AWSGroup == asg.Group && spec.LaunchTemplate == asg.LaunchTemplate && spec.PolicyRevision == asg.PolicyRevision
}

func planScaleOut(plan Plan, in Input) Plan {
	maxNodes := in.Spec.MaxNodes
	if in.ASG.MaxSize < maxNodes {
		maxNodes = in.ASG.MaxSize
	}
	prospective := prospectiveASGInstances(in)
	eligible := in.Demand.EligibleSlots
	compatibleEligible := int64(compatibleEligibleNodes(in) * in.Spec.MaxMicroVMsPerNode)
	if eligible > compatibleEligible {
		eligible = compatibleEligible
	}
	coveredQueued := eligible + int64(prospective*in.Spec.MaxMicroVMsPerNode)
	deficit := in.Demand.Queued - coveredQueued
	extra := 0
	if deficit > 0 {
		extra = int((deficit + int64(in.Spec.MaxMicroVMsPerNode) - 1) / int64(in.Spec.MaxMicroVMsPerNode))
	}
	target := in.ASG.DesiredCapacity + extra
	if target < in.Spec.MinNodes {
		target = in.Spec.MinNodes
	}
	requiredOccupied := in.Demand.Active.Total() + eligible
	if requiredOccupied > int64(target) {
		if requiredOccupied > int64(maxNodes) {
			target = maxNodes
		} else {
			target = int(requiredOccupied)
		}
	}
	uncapped := target
	if requiredOccupied > int64(maxNodes) {
		uncapped = maxNodes + 1
	}
	if target > maxNodes {
		if in.ASG.DesiredCapacity < maxNodes {
			target = maxNodes
		} else {
			// Desired capacity may temporarily exceed a newly lowered policy
			// maximum. Scale-in is always targeted, never a generic desired
			// decrease, so preserve the observed value here.
			target = in.ASG.DesiredCapacity
		}
	}
	plan.DesiredCapacity = target
	if target > in.ASG.DesiredCapacity {
		plan.Action = SetDesired{Capacity: target}
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "IncreasingDesiredCapacity"}}
	} else {
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "DemandCovered"}}
	}
	if uncapped > maxNodes || (deficit > 0 && target == in.ASG.DesiredCapacity && in.ASG.DesiredCapacity >= maxNodes) {
		plan.Status.Conditions = prependCondition(plan.Status.Conditions, Condition{Type: ConditionCapacityCapped, Reason: "MaximumNodesReached"})
	}
	return plan
}

func prospectiveASGInstances(in Input) int {
	registered := make(map[string]struct{})
	for _, node := range in.Nodes {
		if node.State != NodeOffline && heartbeatFresh(in, node) {
			registered[node.InstanceID] = struct{}{}
		}
	}
	prospective := 0
	for _, instance := range in.ASG.Instances {
		if _, ready := registered[instance.InstanceID]; ready {
			continue
		}
		if instance.LifecycleState == "InService" || instance.LifecycleState == "Pending" ||
			instance.LifecycleState == "Pending:Wait" || instance.LifecycleState == "Pending:Proceed" {
			prospective++
		}
	}
	if missing := in.ASG.DesiredCapacity - len(in.ASG.Instances); missing > 0 {
		prospective += missing
	}
	return prospective
}

func planScaleIn(plan Plan, in Input) Plan {
	if plan.Status.IdleSince == nil {
		idleSince := in.Now
		plan.Status.IdleSince = &idleSince
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "IdleDelayStarted"}}
		return plan
	}
	if in.Now.Sub(*plan.Status.IdleSince) < in.Spec.ScaleDownDelay {
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "IdleDelayActive"}}
		return plan
	}
	minimum := in.Spec.MinNodes
	if in.ASG.MinSize > minimum {
		minimum = in.ASG.MinSize
	}
	if in.ASG.DesiredCapacity <= minimum {
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "MinimumCapacity"}}
		return plan
	}
	candidate, ok := scaleInCandidate(in)
	if !ok {
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "NoEligibleScaleInCandidate"}}
		return plan
	}
	limit := in.Spec.ScaleInOperationLimit
	if limit <= 0 {
		limit = defaultOperationTimeout
	}
	operation := &ScaleInOperation{
		NodeID: candidate.ID, Incarnation: candidate.Incarnation, InstanceID: candidate.InstanceID,
		Phase: ScaleInRetirePending, StartedAt: in.Now, Deadline: in.Now.Add(limit),
	}
	plan.Status.ScaleInOperation = operation
	plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "RetiringIdleNode"}}
	plan.Action = RetireNode{NodeID: candidate.ID, Incarnation: candidate.Incarnation}
	return plan
}

func resumeScaleIn(plan Plan, in Input, demandReturned bool) Plan {
	op := *in.Status.ScaleInOperation
	node, nodeOK := exactNode(in.Nodes, op.NodeID, op.Incarnation, op.InstanceID)
	_, instanceOK := exactInstance(in.ASG.Instances, op.InstanceID)
	if !nodeOK || !instanceOK {
		plan.Status.ScaleInOperation = nil
		plan.Status.Conditions = []Condition{{Type: ConditionReady, Reason: "ScaleInTargetGone"}}
		return plan
	}
	if demandReturned {
		plan.Status.IdleSince = nil
	}
	// A scale-in operation is a bounded authorization to mutate one exact
	// node incarnation and EC2 instance. Once its deadline passes, retain the
	// operation for an operator to inspect but issue no further node or AWS
	// mutations. Instance disappearance remains safe to observe above.
	if op.Deadline.IsZero() || !in.Now.Before(op.Deadline) {
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "ScaleInDeadlineExceeded"}}
		return plan
	}
	switch node.State {
	case NodeOffline:
		// Offline nodes cannot heartbeat. The durable retirement tombstone,
		// exact node incarnation, exact instance identity, current ASG
		// membership, and unexpired operation jointly authorize recovery.
		if !node.RetirementRequested {
			op.Phase = ScaleInRetirePending
			plan.Status.ScaleInOperation = &op
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "RetiringOfflineScaleInTarget"}}
			plan.Action = RetireNode{NodeID: op.NodeID, Incarnation: op.Incarnation}
			return plan
		}
		if op.Phase == ScaleInTerminateDecrementIssued || op.Phase == ScaleInTerminateReplacementIssued {
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "WaitingForInstanceTermination"}}
			return plan
		}
		decrement := !demandReturned
		phase := ScaleInTerminateDecrementPending
		reason := "TerminatingIdleInstance"
		if op.Phase == ScaleInTerminateReplacementPending || demandReturned {
			decrement = false
			phase = ScaleInTerminateReplacementPending
			reason = "ReplacingRetiredInstance"
		}
		op.Phase = phase
		plan.Status.ScaleInOperation = &op
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: reason}}
		plan.Action = TerminateInstance{InstanceID: op.InstanceID, DecrementDesiredCapacity: decrement}
		return plan
	case NodeDraining:
		if !heartbeatFresh(in, node) {
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "ScaleInTargetHeartbeatStale"}}
			return plan
		}
		if node.Active > 0 {
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "WaitingForNodeToDrain"}}
			return plan
		}
		op.Phase = ScaleInOfflinePending
		plan.Status.ScaleInOperation = &op
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "TakingRetiredNodeOffline"}}
		plan.Action = OfflineNode{NodeID: op.NodeID, Incarnation: op.Incarnation}
		return plan
	case NodeReady, NodeBusy:
		if !heartbeatFresh(in, node) {
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "ScaleInTargetHeartbeatStale"}}
			return plan
		}
		if !node.RetirementRequested {
			op.Phase = ScaleInRetirePending
			plan.Status.ScaleInOperation = &op
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "RetiringIdleNode"}}
			plan.Action = RetireNode{NodeID: op.NodeID, Incarnation: op.Incarnation}
			return plan
		}
		if node.Active > 0 {
			plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "WaitingForNodeToDrain"}}
			return plan
		}
		op.Phase = ScaleInOfflinePending
		plan.Status.ScaleInOperation = &op
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "TakingRetiredNodeOffline"}}
		plan.Action = OfflineNode{NodeID: op.NodeID, Incarnation: op.Incarnation}
		return plan
	default:
		plan.Status.Conditions = []Condition{{Type: ConditionScaling, Reason: "WaitingForScaleInTarget"}}
		return plan
	}
}

func registeredASGInstances(in Input) int {
	instances := make(map[string]struct{}, len(in.ASG.Instances))
	for _, instance := range in.ASG.Instances {
		if instance.LifecycleState == "InService" {
			instances[instance.InstanceID] = struct{}{}
		}
	}
	registered := make(map[string]struct{})
	for _, node := range in.Nodes {
		if _, ok := instances[node.InstanceID]; !ok {
			continue
		}
		if node.State == NodeOffline || !heartbeatFresh(in, node) {
			continue
		}
		registered[node.InstanceID] = struct{}{}
	}
	return len(registered)
}

func compatibleEligibleNodes(in Input) int {
	instances := make(map[string]struct{}, len(in.ASG.Instances))
	for _, instance := range in.ASG.Instances {
		if instance.LifecycleState == "InService" {
			instances[instance.InstanceID] = struct{}{}
		}
	}
	eligible := make(map[string]struct{})
	for _, node := range in.Nodes {
		if _, ok := instances[node.InstanceID]; !ok || !profileAccepted(in.Spec.ProfileRevision, node.ProfileRevision) {
			continue
		}
		if node.State != NodeReady || node.Active != 0 || node.RetirementRequested || !heartbeatFresh(in, node) {
			continue
		}
		eligible[node.InstanceID] = struct{}{}
	}
	return len(eligible)
}

func scaleInCandidate(in Input) (Node, bool) {
	instances := make(map[string]ASGInstance, len(in.ASG.Instances))
	for _, instance := range in.ASG.Instances {
		instances[instance.InstanceID] = instance
	}
	candidates := make([]Node, 0)
	for _, node := range in.Nodes {
		instance, member := instances[node.InstanceID]
		if node.ID == "" || node.Incarnation == "" || node.InstanceID == "" || !member || node.State != NodeReady || node.Active != 0 || node.RetirementRequested || node.ProfileRevision != in.Spec.ProfileRevision || !heartbeatFresh(in, node) {
			continue
		}
		if instance.LifecycleState != "InService" || (instance.HealthStatus != "" && instance.HealthStatus != "Healthy") {
			continue
		}
		registeredAt := node.RegisteredAt
		if registeredAt.IsZero() || (!instance.LaunchTime.IsZero() && instance.LaunchTime.After(registeredAt)) {
			registeredAt = instance.LaunchTime
		}
		if registeredAt.IsZero() || in.Now.Sub(registeredAt) < in.Spec.RegistrationGrace {
			continue
		}
		candidates = append(candidates, node)
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].InstanceID != candidates[j].InstanceID {
			return candidates[i].InstanceID < candidates[j].InstanceID
		}
		if candidates[i].ID != candidates[j].ID {
			return candidates[i].ID < candidates[j].ID
		}
		return candidates[i].Incarnation < candidates[j].Incarnation
	})
	if len(candidates) == 0 {
		return Node{}, false
	}
	return candidates[0], true
}

func hasMismatchedOperationalNodes(in Input) bool {
	instances := make(map[string]struct{}, len(in.ASG.Instances))
	for _, instance := range in.ASG.Instances {
		if instance.LifecycleState == "InService" {
			instances[instance.InstanceID] = struct{}{}
		}
	}
	for _, node := range in.Nodes {
		if _, currentFleetMember := instances[node.InstanceID]; !currentFleetMember {
			continue
		}
		// Inventory intentionally retains offline retirement tombstones after
		// their instances leave the fleet. They are recovery evidence, not
		// capacity, and must not keep a rolled-out profile permanently marked
		// incompatible. Apply the same operational boundary used when counting
		// registered ASG capacity.
		if node.State == NodeOffline || !heartbeatFresh(in, node) {
			continue
		}
		if !profileAccepted(in.Spec.ProfileRevision, node.ProfileRevision) {
			return true
		}
	}
	return false
}

func profileAccepted(want, got string) bool {
	return got == "" || got == UnassignedProfile || got == want
}

func heartbeatFresh(in Input, node Node) bool {
	timeout := in.Spec.NodeHeartbeatTimeout
	if timeout <= 0 {
		timeout = defaultHeartbeatTimeout
	}
	return !node.LastHeartbeatAt.IsZero() && !node.LastHeartbeatAt.After(in.Now) && in.Now.Sub(node.LastHeartbeatAt) <= timeout
}

func demandFreshness(spec PoolSpec) time.Duration {
	if spec.DemandFreshness > 0 {
		return spec.DemandFreshness
	}
	return defaultDemandFreshness
}

func maxInt(left, right int) int {
	if left > right {
		return left
	}
	return right
}

func checkedActiveTotal(phases ActivePhases) (int64, bool) {
	const maxInt64 = int64(^uint64(0) >> 1)
	total := int64(0)
	for _, value := range []int64{phases.Provisioning, phases.Booting, phases.Running, phases.Checkpointing} {
		if value < 0 || value > maxInt64-total {
			return 0, false
		}
		total += value
	}
	return total, true
}

func exactNode(nodes []Node, id, incarnation, instanceID string) (Node, bool) {
	for _, node := range nodes {
		if node.ID == id && node.Incarnation == incarnation && node.InstanceID == instanceID {
			return node, true
		}
	}
	return Node{}, false
}

func exactInstance(instances []ASGInstance, instanceID string) (ASGInstance, bool) {
	for _, instance := range instances {
		if instance.InstanceID == instanceID {
			return instance, true
		}
	}
	return ASGInstance{}, false
}

func prependCondition(conditions []Condition, condition Condition) []Condition {
	for _, existing := range conditions {
		if existing.Type == condition.Type {
			return conditions
		}
	}
	return append([]Condition{condition}, conditions...)
}

func cloneStatus(status Status) Status {
	result := status
	if status.IdleSince != nil {
		value := *status.IdleSince
		result.IdleSince = &value
	}
	if status.ScaleInOperation != nil {
		value := *status.ScaleInOperation
		result.ScaleInOperation = &value
	}
	if status.UnregisteredReplacementOperation != nil {
		value := *status.UnregisteredReplacementOperation
		result.UnregisteredReplacementOperation = &value
	}
	result.Conditions = append([]Condition(nil), status.Conditions...)
	return result
}
