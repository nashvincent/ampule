package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ampule-project/ampule/internal/awsasg"
	"github.com/ampule-project/ampule/internal/capacity"
	"github.com/ampule-project/ampule/internal/executionpool"
)

type poolStore interface {
	listPools(context.Context) ([]executionPool, error)
	patchStatus(context.Context, objectMeta, executionPoolStatus) (executionPool, error)
}

type capacityAPI interface {
	snapshot(context.Context) (capacity.Snapshot, error)
	nodes(context.Context, string, []capacity.NodeInventoryTarget) (capacity.NodeInventory, error)
	fleetPolicy(context.Context, string) (capacity.AWSFleetPolicyIdentity, error)
	nodeAction(context.Context, capacity.NodeActionRequest) error
}

type asgAPI interface {
	Describe(context.Context, awsasg.Config) (awsasg.Group, error)
	SetDesired(context.Context, awsasg.Config, int32) error
	Terminate(context.Context, awsasg.Config, string, bool) error
	RecordTerminationHeartbeat(context.Context, awsasg.Config, string) error
	CompleteTermination(context.Context, awsasg.Config, string, awsasg.LifecycleResult) error
	TerminateRetained(context.Context, awsasg.Config, string) error
}

func (o *operator) run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := o.reconcile(ctx); err != nil {
			o.logger.Error("reconciliation pass incomplete", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (o *operator) reconcile(ctx context.Context) error {
	pools, err := o.kube.listPools(ctx)
	if err != nil {
		return fmt.Errorf("list execution pools: %w", err)
	}
	// Readiness means that the controller has completed initialization and can
	// reach Kubernetes. Individual pool failures remain visible in CR status.
	o.ready.Store(true)

	snapshot, snapshotErr := o.capacity.snapshot(ctx)
	var failures []error
	for _, pool := range pools {
		if err := o.reconcilePool(ctx, pool, snapshot, snapshotErr); err != nil {
			failures = append(failures, fmt.Errorf("pool %q: %w", pool.Metadata.Name, err))
		}
	}
	return errors.Join(failures...)
}

func (o *operator) reconcilePool(ctx context.Context, pool executionPool, snapshot capacity.Snapshot, snapshotErr error) error {
	switch pool.Spec.Provider {
	case "static":
		return o.reconcileStatic(ctx, pool)
	case "aws-asg":
		return o.reconcileAWS(ctx, pool, snapshot, snapshotErr)
	default:
		return o.patchFailure(ctx, pool, "UnsupportedProvider", "the configured execution-pool provider is unsupported")
	}
}

func (o *operator) reconcileStatic(ctx context.Context, pool executionPool) error {
	const message = "Static pool is ready for execution-node registration"
	if statusCurrent(pool, "True", "StaticProviderConfigured", message) {
		return nil
	}
	now := time.Now().UTC()
	status := pool.Status
	status.ObservedGeneration = pool.Metadata.Generation
	status.LastReconciledAt = &now
	status.Conditions = mergeConditions(pool.Status.Conditions, []condition{{
		Type: "Ready", Status: "True", Reason: "StaticProviderConfigured", Message: message,
	}}, now)
	_, err := o.kube.patchStatus(ctx, pool.Metadata, status)
	return err
}

func (o *operator) reconcileAWS(ctx context.Context, pool executionPool, snapshot capacity.Snapshot, snapshotErr error) error {
	if pool.Spec.AWS == nil {
		return o.patchFailure(ctx, pool, "InvalidConfiguration", "AWS configuration is required")
	}
	if pool.Spec.Limits.MinNodes < 0 || pool.Spec.Limits.MaxNodes < pool.Spec.Limits.MinNodes ||
		pool.Spec.Limits.MaxNodes > awsasg.MaxManagedCapacity {
		return o.patchFailure(ctx, pool, "InvalidConfiguration", "AWS v1 execution pools support at most 32 capacity-bearing nodes")
	}
	if (pool.Status.ScaleInOperation != nil || pool.Status.UnregisteredReplacementOperation != nil || len(pool.Status.TerminationLifecycleOperations) != 0) && pool.Status.ObservedGeneration != pool.Metadata.Generation {
		return o.patchOperationSpecChanged(ctx, pool)
	}
	demandUnavailable := snapshotErr != nil
	if demandUnavailable {
		// Capacity demand controls ordinary scale-out and scale-in, but it must
		// not gate exact-target recovery for instances already held by an AWS
		// termination lifecycle hook. An empty snapshot makes the ordinary
		// planner fail closed with StaleDemand while the independent termination
		// planner can still fence, heartbeat, drain, and release known instances.
		snapshot = capacity.Snapshot{}
	}
	policy, err := o.capacity.fleetPolicy(ctx, pool.Metadata.Name)
	if err != nil {
		if patchErr := o.patchFailure(ctx, pool, "FleetPolicyUnavailable", "the server-owned AWS fleet policy is unavailable; capacity is held"); patchErr != nil {
			return errors.Join(err, patchErr)
		}
		return err
	}
	if !fleetPolicyMatches(pool, policy) {
		return o.patchFailure(ctx, pool, "FleetPolicyMismatch", "the ExecutionPool does not match the server-owned AWS enrollment policy")
	}

	config := awsConfig(policy)
	group, err := o.asg.Describe(ctx, config)
	if err != nil {
		if patchErr := o.patchFailure(ctx, pool, "FleetEvidenceRejected", "the configured Auto Scaling group could not be verified; capacity is held"); patchErr != nil {
			return errors.Join(err, patchErr)
		}
		return err
	}

	inventoryTargets := make([]capacity.NodeInventoryTarget, 0, 1+len(group.Instances))
	if operation := pool.Status.ScaleInOperation; operation != nil {
		inventoryTargets = append(inventoryTargets, capacity.NodeInventoryTarget{NodeID: operation.NodeID, IncarnationID: operation.IncarnationID})
	}
	knownLifecycle := make(map[string]terminationLifecycleOperationStatus, len(pool.Status.TerminationLifecycleOperations))
	for _, operation := range pool.Status.TerminationLifecycleOperations {
		knownLifecycle[operation.InstanceID] = operation
	}
	for _, instance := range group.Instances {
		if instance.Lifecycle != "Terminating:Wait" && instance.Lifecycle != "Terminating:Retained" {
			continue
		}
		operation := knownLifecycle[instance.ID]
		nodeID := operation.NodeID
		if nodeID == "" {
			nodeID = strings.Join([]string{"aws", policy.Partition, policy.AccountID, policy.Region, instance.ID}, "/")
		}
		inventoryTargets = append(inventoryTargets, capacity.NodeInventoryTarget{NodeID: nodeID, IncarnationID: operation.IncarnationID})
	}
	inventoryTargets = uniqueInventoryTargets(inventoryTargets)
	inventory, err := o.capacity.nodes(ctx, pool.Metadata.Name, inventoryTargets)
	if err != nil {
		if patchErr := o.patchFailure(ctx, pool, "NodeInventoryUnavailable", "node inventory is unavailable; capacity is held"); patchErr != nil {
			return errors.Join(err, patchErr)
		}
		return err
	}
	now := time.Now().UTC()
	input := plannerInput(now, pool, policy, snapshot, inventory, group)
	input.InventoryTruncated = inventory.Truncated
	terminationPlan := executionpool.BuildTerminationPlan(now, input.Spec, input.Nodes, input.ASG.Instances, plannerTerminationOperations(pool.Status))
	input.SuppressScaleIn = terminationPlan.Active || demandUnavailable
	plan := executionpool.BuildPlan(input)
	if demandUnavailable {
		// This is deliberately defensive. Stale demand already prevents a
		// planner action, but never allow a future planner change to turn a
		// demand outage into an ordinary fleet mutation.
		plan.Action = nil
	}
	status := statusFromPlan(now, pool, snapshot, inventory, group, plan)
	if demandUnavailable {
		status.Conditions = demandUnavailableConditions(pool.Status.Conditions, status.Conditions, now)
	}
	status.TerminationLifecycleOperations = statusTerminationOperations(terminationPlan.Operations)
	// This write is the scale-in write-ahead log. No external mutation is
	// allowed until the exact node/incarnation/instance operation is durable.
	persistedPool, err := o.kube.patchStatus(ctx, pool.Metadata, status)
	if err != nil {
		return fmt.Errorf("persist plan before action: %w", err)
	}
	if len(terminationPlan.Actions) != 0 {
		operations := terminationPlan.Operations
		var actionFailures []error
		for _, result := range o.executeTerminationActions(ctx, config, terminationPlan.Actions) {
			if result.err != nil {
				actionFailures = append(actionFailures, fmt.Errorf("apply %T: %w", result.action, result.err))
				continue
			}
			operations = executionpool.TerminationActionSucceeded(operations, result.action)
			o.logger.Info("applied termination lifecycle action", "pool", pool.Metadata.Name, "action", fmt.Sprintf("%T", result.action))
		}
		status.TerminationLifecycleOperations = statusTerminationOperations(operations)
		status.LastReconciledAt = ptrTimeUTC(time.Now())
		if _, err := o.kube.patchStatus(ctx, persistedPool.Metadata, status); err != nil {
			actionFailures = append(actionFailures, fmt.Errorf("persist successful termination lifecycle actions: %w", err))
		}
		return errors.Join(snapshotErr, errors.Join(actionFailures...))
	}
	if plan.Action == nil {
		return snapshotErr
	}
	if err := o.executeAction(ctx, config, plan.Action); err != nil {
		return fmt.Errorf("apply %T: %w", plan.Action, err)
	}
	if _, terminating := plan.Action.(executionpool.TerminateInstance); terminating {
		plan.Status = executionpool.ActionSucceeded(plan.Status, plan.Action)
		issuedStatus := statusFromPlan(time.Now().UTC(), persistedPool, snapshot, inventory, group, plan)
		issuedStatus.TerminationLifecycleOperations = status.TerminationLifecycleOperations
		if _, err := o.kube.patchStatus(ctx, persistedPool.Metadata, issuedStatus); err != nil {
			// The pending pre-action record remains durable, so the next pass
			// safely retries when this acknowledgement write is lost.
			return fmt.Errorf("persist successful termination action: %w", err)
		}
	}
	o.logger.Info("applied execution-pool action", "pool", pool.Metadata.Name, "action", fmt.Sprintf("%T", plan.Action))
	return nil
}

func demandUnavailableConditions(previous, planned []condition, now time.Time) []condition {
	const message = "aggregate demand is unavailable; ordinary capacity is held while termination recovery continues"
	result := append([]condition(nil), planned...)
	for index := range result {
		if result[index].Type != "Ready" && result[index].Type != string(executionpool.ConditionDemandUnknown) {
			continue
		}
		result[index].Status = "Unknown"
		if result[index].Type == string(executionpool.ConditionDemandUnknown) {
			result[index].Status = "True"
		}
		result[index].Reason = "DemandUnavailable"
		result[index].Message = message
	}
	return mergeConditions(previous, result, now)
}

const maxConcurrentTerminationActions = 8

type terminationActionResult struct {
	action executionpool.TerminationAction
	err    error
}

func (o *operator) executeTerminationActions(ctx context.Context, config awsasg.Config, actions []executionpool.TerminationAction) []terminationActionResult {
	results := make([]terminationActionResult, len(actions))
	semaphore := make(chan struct{}, maxConcurrentTerminationActions)
	var wait sync.WaitGroup
	for index, action := range actions {
		results[index].action = action
		wait.Add(1)
		go func(index int, action executionpool.TerminationAction) {
			defer wait.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				results[index].err = ctx.Err()
				return
			}
			results[index].err = o.executeTerminationAction(ctx, config, action)
		}(index, action)
	}
	wait.Wait()
	return results
}

func uniqueInventoryTargets(targets []capacity.NodeInventoryTarget) []capacity.NodeInventoryTarget {
	result := make([]capacity.NodeInventoryTarget, 0, len(targets))
	seen := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		key := target.NodeID + "\x00" + target.IncarnationID
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, target)
	}
	return result
}

func (o *operator) executeTerminationAction(ctx context.Context, config awsasg.Config, action executionpool.TerminationAction) error {
	switch value := action.(type) {
	case executionpool.FenceTermination:
		return o.capacity.nodeAction(ctx, capacity.NodeActionRequest{NodeID: value.NodeID, IncarnationID: value.Incarnation, Pool: value.Pool, ProviderInstanceID: value.InstanceID, Action: capacity.NodeActionFenceTermination})
	case executionpool.OfflineTerminatingNode:
		return o.capacity.nodeAction(ctx, capacity.NodeActionRequest{NodeID: value.NodeID, IncarnationID: value.Incarnation, Action: capacity.NodeActionOffline})
	case executionpool.HeartbeatTermination:
		return o.asg.RecordTerminationHeartbeat(ctx, config, value.InstanceID)
	case executionpool.CompleteTermination:
		result := awsasg.LifecycleContinue
		if value.Abandon {
			result = awsasg.LifecycleAbandon
		}
		return o.asg.CompleteTermination(ctx, config, value.InstanceID, result)
	case executionpool.TerminateRetained:
		return o.asg.TerminateRetained(ctx, config, value.InstanceID)
	default:
		return fmt.Errorf("unsupported termination lifecycle action %T", action)
	}
}

func plannerTerminationOperations(status executionPoolStatus) []executionpool.TerminationLifecycleOperation {
	result := make([]executionpool.TerminationLifecycleOperation, 0, len(status.TerminationLifecycleOperations))
	for _, op := range status.TerminationLifecycleOperations {
		value := executionpool.TerminationLifecycleOperation{InstanceID: op.InstanceID, NodeID: op.NodeID, Incarnation: op.IncarnationID, Phase: executionpool.TerminationPhase(op.Phase), StartedAt: op.StartedAt, Deadline: op.DeadlineAt}
		if op.LastHeartbeatAttemptAt != nil {
			value.LastHeartbeatAttemptAt = *op.LastHeartbeatAttemptAt
		}
		result = append(result, value)
	}
	return result
}

func statusTerminationOperations(operations []executionpool.TerminationLifecycleOperation) []terminationLifecycleOperationStatus {
	result := make([]terminationLifecycleOperationStatus, 0, len(operations))
	for _, op := range operations {
		value := terminationLifecycleOperationStatus{InstanceID: op.InstanceID, NodeID: op.NodeID, IncarnationID: op.Incarnation, Phase: string(op.Phase), StartedAt: op.StartedAt, DeadlineAt: op.Deadline}
		if !op.LastHeartbeatAttemptAt.IsZero() {
			attempt := op.LastHeartbeatAttemptAt
			value.LastHeartbeatAttemptAt = &attempt
		}
		result = append(result, value)
	}
	return result
}

func ptrTimeUTC(value time.Time) *time.Time { value = value.UTC(); return &value }

func (o *operator) executeAction(ctx context.Context, config awsasg.Config, action executionpool.Action) error {
	switch value := action.(type) {
	case executionpool.SetDesired:
		return o.asg.SetDesired(ctx, config, int32(value.Capacity))
	case executionpool.RetireNode:
		return o.capacity.nodeAction(ctx, capacity.NodeActionRequest{NodeID: value.NodeID, IncarnationID: value.Incarnation, Action: capacity.NodeActionRetire})
	case executionpool.OfflineNode:
		return o.capacity.nodeAction(ctx, capacity.NodeActionRequest{NodeID: value.NodeID, IncarnationID: value.Incarnation, Action: capacity.NodeActionOffline})
	case executionpool.TerminateInstance:
		return o.asg.Terminate(ctx, config, value.InstanceID, value.DecrementDesiredCapacity)
	default:
		return fmt.Errorf("unsupported planner action %T", action)
	}
}

func awsConfig(policy capacity.AWSFleetPolicyIdentity) awsasg.Config {
	return awsasg.Config{
		AccountID: policy.AccountID, Region: policy.Region, GroupName: policy.AutoScalingGroup,
		OwnershipPool: policy.Pool, LaunchTemplateID: policy.LaunchTemplateID,
		LaunchTemplateVersion: policy.LaunchTemplateVersion, TerminationHookName: policy.TerminationHookName,
	}
}

func fleetPolicyMatches(pool executionPool, policy capacity.AWSFleetPolicyIdentity) bool {
	aws := pool.Spec.AWS
	return aws != nil && policy.Pool == pool.Metadata.Name && policy.Partition == "aws" &&
		policy.CatalogRevision == aws.AdmissionPolicyRevision && policy.AccountID == aws.AccountID &&
		policy.Region == aws.Region && policy.AutoScalingGroup == aws.AutoScalingGroupName &&
		policy.LaunchTemplateID == aws.LaunchTemplateID && policy.LaunchTemplateVersion == aws.LaunchTemplateVersion &&
		policy.TerminationHookName == aws.TerminationHookName
}

func plannerInput(now time.Time, pool executionPool, policy capacity.AWSFleetPolicyIdentity, snapshot capacity.Snapshot, inventory capacity.NodeInventory, group awsasg.Group) executionpool.Input {
	aws := pool.Spec.AWS
	spec := executionpool.PoolSpec{
		Name: pool.Metadata.Name, Architecture: pool.Spec.Architecture,
		ProfileRevision: pool.Spec.ExecutionProfileRevision,
		MinNodes:        pool.Spec.Limits.MinNodes, MaxNodes: pool.Spec.Limits.MaxNodes,
		MaxMicroVMsPerNode:    pool.Spec.Limits.MaxMicroVMsPerNode,
		ScaleDownDelay:        time.Duration(aws.ScaleDownDelaySeconds) * time.Second,
		RegistrationGrace:     time.Duration(aws.RegistrationGraceSeconds) * time.Second,
		ScaleInOperationLimit: time.Duration(aws.DrainDeadlineSeconds) * time.Second,
		AWSGroup:              executionpool.AWSGroupIdentity{Partition: "aws", AccountID: aws.AccountID, Region: aws.Region, AutoScalingGroupName: aws.AutoScalingGroupName},
		LaunchTemplate:        executionpool.LaunchTemplateIdentity{ID: aws.LaunchTemplateID, Version: aws.LaunchTemplateVersion},
		PolicyRevision:        aws.AdmissionPolicyRevision,
	}
	return executionpool.Input{
		Now: now, Spec: spec,
		Demand: plannerDemand(snapshot, pool.Metadata.Name, pool.Spec.ExecutionProfileRevision),
		Nodes:  plannerNodes(inventory, spec),
		ASG: executionpool.ASGState{
			Group:          executionpool.AWSGroupIdentity{Partition: policy.Partition, AccountID: policy.AccountID, Region: policy.Region, AutoScalingGroupName: policy.AutoScalingGroup},
			LaunchTemplate: executionpool.LaunchTemplateIdentity{ID: policy.LaunchTemplateID, Version: policy.LaunchTemplateVersion}, PolicyRevision: policy.CatalogRevision,
			DesiredCapacity: int(group.DesiredCapacity), MinSize: int(group.MinSize), MaxSize: int(group.MaxSize),
			Instances: plannerInstances(group),
		},
		Status: plannerStatus(pool.Status),
	}
}

func plannerDemand(snapshot capacity.Snapshot, pool, profile string) executionpool.Demand {
	result := executionpool.Demand{GeneratedAt: snapshot.GeneratedAt}
	for _, item := range snapshot.Items {
		if item.ExecutionPool != pool {
			continue
		}
		result.Active.Provisioning += item.Attempts.Provisioning
		result.Active.Booting += item.Attempts.Booting
		result.Active.Running += item.Attempts.Running
		result.Active.Checkpointing += item.Attempts.Checkpointing
		if item.ExecutionProfile == profile || item.ExecutionProfile == capacity.UnassignedProfile {
			result.Queued += item.QueuedRequests
			if item.ExecutionProfile == profile {
				result.EligibleSlots += item.ImmediatelyEligibleSlots
			}
		} else {
			result.ProfileMismatches += item.QueuedRequests + item.Attempts.Provisioning + item.Attempts.Booting + item.Attempts.Running + item.Attempts.Checkpointing
		}
	}
	return result
}

func plannerNodes(inventory capacity.NodeInventory, spec executionpool.PoolSpec) []executionpool.Node {
	result := make([]executionpool.Node, 0, len(inventory.Items))
	for _, item := range inventory.Items {
		active := int64(0)
		if item.Active {
			active = 1
		}
		result = append(result, executionpool.Node{
			ID: item.NodeID, Incarnation: item.IncarnationID,
			InstanceID: awsInstanceID(item.NodeID, spec.AWSGroup),
			State:      executionpool.NodeState(item.State), Active: active,
			ProfileRevision: item.ProfileRevision, RegisteredAt: item.RegisteredAt,
			LastHeartbeatAt:     item.LastHeartbeatAt,
			RetirementRequested: item.TerminationRequestedAt != nil,
		})
	}
	return result
}

func awsInstanceID(nodeID string, group executionpool.AWSGroupIdentity) string {
	parts := strings.Split(nodeID, "/")
	if len(parts) != 5 || parts[0] != "aws" || parts[1] != group.Partition || parts[2] != group.AccountID || parts[3] != group.Region {
		return ""
	}
	if !strings.HasPrefix(parts[4], "i-") || len(parts[4]) < 10 || len(parts[4]) > 19 {
		return ""
	}
	for _, character := range parts[4][2:] {
		if character < '0' || (character > '9' && character < 'a') || character > 'f' {
			return ""
		}
	}
	return parts[4]
}

func plannerInstances(group awsasg.Group) []executionpool.ASGInstance {
	result := make([]executionpool.ASGInstance, 0, len(group.Instances))
	for _, item := range group.Instances {
		result = append(result, executionpool.ASGInstance{InstanceID: item.ID, LifecycleState: item.Lifecycle, HealthStatus: item.Health, LaunchTime: item.LaunchTime})
	}
	return result
}

func plannerStatus(status executionPoolStatus) executionpool.Status {
	result := executionpool.Status{IdleSince: status.IdleSince}
	if status.LastFreshDemandAt != nil {
		result.LastFreshDemandAt = *status.LastFreshDemandAt
	}
	if status.ScaleInOperation != nil {
		result.ScaleInOperation = &executionpool.ScaleInOperation{
			NodeID: status.ScaleInOperation.NodeID, Incarnation: status.ScaleInOperation.IncarnationID,
			InstanceID: status.ScaleInOperation.InstanceID,
			Phase:      executionpool.ScaleInPhase(status.ScaleInOperation.Phase),
			StartedAt:  status.ScaleInOperation.StartedAt, Deadline: status.ScaleInOperation.DeadlineAt,
		}
	}
	if status.UnregisteredReplacementOperation != nil {
		op := status.UnregisteredReplacementOperation
		result.UnregisteredReplacementOperation = &executionpool.UnregisteredReplacementOperation{
			InstanceID: op.InstanceID, Phase: executionpool.UnregisteredReplacementPhase(op.Phase),
			StartedAt: op.StartedAt, Deadline: op.DeadlineAt,
		}
	}
	return result
}

func statusFromPlan(now time.Time, pool executionPool, snapshot capacity.Snapshot, inventory capacity.NodeInventory, group awsasg.Group, plan executionpool.Plan) executionPoolStatus {
	status := executionPoolStatus{
		ObservedGeneration: pool.Metadata.Generation, DesiredNodes: plan.DesiredCapacity,
		ASGDesiredNodes: int(group.DesiredCapacity), ASGCurrentNodes: len(group.Instances),
		IdleSince: plan.Status.IdleSince, LastReconciledAt: &now,
		Conditions: plannerConditions(pool.Status.Conditions, plan.Status.Conditions, now),
	}
	if !plan.Status.LastFreshDemandAt.IsZero() {
		fresh := plan.Status.LastFreshDemandAt
		status.LastFreshDemandAt = &fresh
	}
	for _, item := range inventory.Items {
		switch item.State {
		case "ready":
			status.RegisteredNodes++
			status.ReadyNodes++
		case "busy":
			status.RegisteredNodes++
			status.BusyNodes++
		case "draining":
			status.RegisteredNodes++
			status.DrainingNodes++
		}
	}
	for _, item := range snapshot.Items {
		if item.ExecutionPool == pool.Metadata.Name && (item.ExecutionProfile == pool.Spec.ExecutionProfileRevision || item.ExecutionProfile == capacity.UnassignedProfile) {
			status.QueuedRequests += item.QueuedRequests
		}
	}
	if plan.Status.ScaleInOperation != nil {
		op := plan.Status.ScaleInOperation
		status.ScaleInOperation = &scaleInOperationStatus{NodeID: op.NodeID, IncarnationID: op.Incarnation, InstanceID: op.InstanceID, Phase: string(op.Phase), StartedAt: op.StartedAt, DeadlineAt: op.Deadline}
	}
	if plan.Status.UnregisteredReplacementOperation != nil {
		op := plan.Status.UnregisteredReplacementOperation
		status.UnregisteredReplacementOperation = &unregisteredReplacementOperationStatus{
			InstanceID: op.InstanceID, Phase: string(op.Phase), StartedAt: op.StartedAt, DeadlineAt: op.Deadline,
		}
	}
	return status
}

func plannerConditions(previous []condition, planned []executionpool.Condition, now time.Time) []condition {
	readyStatus, readyReason := "True", "CapacityReady"
	for _, item := range planned {
		switch item.Type {
		case executionpool.ConditionDemandUnknown:
			readyStatus, readyReason = "Unknown", item.Reason
		case executionpool.ConditionProfileMismatch, executionpool.ConditionCapacityCapped:
			if readyStatus == "True" {
				readyStatus, readyReason = "False", item.Reason
			}
		case executionpool.ConditionScaling:
			if readyStatus == "True" {
				readyStatus, readyReason = "False", item.Reason
			}
		case executionpool.ConditionReady:
			readyReason = item.Reason
		}
	}
	conditions := []condition{{Type: "Ready", Status: readyStatus, Reason: readyReason, Message: conditionMessage(readyReason)}}
	for _, item := range planned {
		if item.Type == executionpool.ConditionReady {
			continue
		}
		conditions = append(conditions, condition{Type: string(item.Type), Status: "True", Reason: item.Reason, Message: conditionMessage(item.Reason)})
	}
	return mergeConditions(previous, conditions, now)
}

func conditionMessage(reason string) string {
	messages := map[string]string{
		"StaleDemand":                "aggregate demand is stale; capacity is held",
		"IncreasingDesiredCapacity":  "the Auto Scaling group is scaling out",
		"RetiringIdleNode":           "an exact idle node is being retired",
		"WaitingForNodeToDrain":      "the retired node still has active work",
		"TakingRetiredNodeOffline":   "the drained node is being fenced offline",
		"TerminatingIdleInstance":    "the exact idle instance is being terminated",
		"ReplacingRetiredInstance":   "demand returned; the retired instance is being replaced",
		"ScaleInDeadlineExceeded":    "the scale-in deadline expired; no further mutation is allowed",
		"TerminationLifecycleActive": "an AWS termination lifecycle action is being drained or retained",
		"DemandCovered":              "fresh demand is covered by current or prospective capacity",
		"MinimumCapacity":            "the pool is idle at its configured minimum",
	}
	if message := messages[reason]; message != "" {
		return message
	}
	return reason
}

func (o *operator) patchFailure(ctx context.Context, pool executionPool, reason, message string) error {
	now := time.Now().UTC()
	status := pool.Status
	status.ObservedGeneration = pool.Metadata.Generation
	status.LastReconciledAt = &now
	status.Conditions = mergeConditions(pool.Status.Conditions, []condition{{Type: "Ready", Status: "Unknown", Reason: reason, Message: message}}, now)
	_, err := o.kube.patchStatus(ctx, pool.Metadata, status)
	return err
}

func (o *operator) patchOperationSpecChanged(ctx context.Context, pool executionPool) error {
	now := time.Now().UTC()
	status := pool.Status
	// Keep the generation that owns the durable operation. Advancing it here
	// would make the next reconciliation pass treat the operation as compatible
	// with the new specification and resume an old external mutation.
	status.LastReconciledAt = &now
	status.Conditions = mergeConditions(pool.Status.Conditions, []condition{{
		Type:    "Ready",
		Status:  "Unknown",
		Reason:  "OperationSpecChanged",
		Message: "the pool specification changed during a capacity operation; the operation is held for explicit recovery",
	}}, now)
	_, err := o.kube.patchStatus(ctx, pool.Metadata, status)
	return err
}

func mergeConditions(previous, next []condition, now time.Time) []condition {
	result := make([]condition, len(next))
	for index, item := range next {
		item.LastTransitionTime = now
		for _, old := range previous {
			if old.Type == item.Type && old.Status == item.Status && old.Reason == item.Reason && old.Message == item.Message {
				item.LastTransitionTime = old.LastTransitionTime
				break
			}
		}
		result[index] = item
	}
	return result
}

func statusCurrent(pool executionPool, status, reason, message string) bool {
	if pool.Status.ObservedGeneration != pool.Metadata.Generation {
		return false
	}
	for _, existing := range pool.Status.Conditions {
		if existing.Type == "Ready" {
			return existing.Status == status && existing.Reason == reason && existing.Message == message
		}
	}
	return false
}
