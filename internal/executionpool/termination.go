package executionpool

import (
	"sort"
	"strings"
	"time"
)

const terminationHeartbeatInterval = 60 * time.Second

type TerminationPhase string

const (
	TerminationFencePending             TerminationPhase = "fence_pending"
	TerminationDraining                 TerminationPhase = "draining"
	TerminationOfflinePending           TerminationPhase = "offline_pending"
	TerminationContinuePending          TerminationPhase = "continue_pending"
	TerminationContinueIssued           TerminationPhase = "continue_issued"
	TerminationAbandonPending           TerminationPhase = "abandon_pending"
	TerminationAbandonIssued            TerminationPhase = "abandon_issued"
	TerminationRetainedTerminatePending TerminationPhase = "terminate_retained_pending"
	TerminationRetainedTerminateIssued  TerminationPhase = "terminate_retained_issued"
)

type TerminationLifecycleOperation struct {
	InstanceID             string
	NodeID                 string
	Incarnation            string
	Phase                  TerminationPhase
	StartedAt              time.Time
	Deadline               time.Time
	LastHeartbeatAttemptAt time.Time
}

type TerminationAction interface{ isTerminationAction() }

type FenceTermination struct {
	NodeID, Incarnation, Pool, InstanceID string
}

func (FenceTermination) isTerminationAction() {}

type OfflineTerminatingNode struct{ NodeID, Incarnation string }

func (OfflineTerminatingNode) isTerminationAction() {}

type HeartbeatTermination struct{ InstanceID string }

func (HeartbeatTermination) isTerminationAction() {}

type CompleteTermination struct {
	InstanceID string
	Abandon    bool
}

func (CompleteTermination) isTerminationAction() {}

type TerminateRetained struct{ InstanceID string }

func (TerminateRetained) isTerminationAction() {}

type TerminationPlan struct {
	Operations []TerminationLifecycleOperation
	Actions    []TerminationAction
	Active     bool
}

// BuildTerminationPlan reconciles polled ASG lifecycle state with durable CR
// operations. The caller must persist Operations before applying Action.
func BuildTerminationPlan(now time.Time, spec PoolSpec, nodes []Node, instances []ASGInstance, current []TerminationLifecycleOperation) TerminationPlan {
	byInstance := make(map[string]ASGInstance, len(instances))
	for _, instance := range instances {
		byInstance[instance.InstanceID] = instance
	}
	ops := make(map[string]TerminationLifecycleOperation, len(current))
	for _, operation := range current {
		if _, exists := byInstance[operation.InstanceID]; exists {
			ops[operation.InstanceID] = operation
		}
	}
	for _, instance := range instances {
		if instance.LifecycleState != "Terminating:Wait" && instance.LifecycleState != "Terminating:Retained" {
			continue
		}
		if _, exists := ops[instance.InstanceID]; exists {
			continue
		}
		limit := spec.ScaleInOperationLimit
		if limit <= 0 {
			limit = defaultOperationTimeout
		}
		op := TerminationLifecycleOperation{
			InstanceID: instance.InstanceID,
			NodeID:     canonicalAWSNodeID(spec.AWSGroup, instance.InstanceID),
			Phase:      TerminationFencePending, StartedAt: now, Deadline: now.Add(limit),
		}
		if node, ok := nodeForInstance(nodes, instance.InstanceID); ok {
			op.Incarnation = node.Incarnation
		}
		ops[instance.InstanceID] = op
	}

	ids := make([]string, 0, len(ops))
	for id := range ops {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	plan := TerminationPlan{
		Active: len(ids) > 0, Operations: make([]TerminationLifecycleOperation, 0, len(ids)),
		Actions: make([]TerminationAction, 0, len(ids)),
	}
	for _, id := range ids {
		op := ops[id]
		if op.Incarnation == "" {
			if node, ok := nodeForInstance(nodes, id); ok {
				op.Incarnation = node.Incarnation
			}
		}
		instance := byInstance[id]
		op, action := planOneTermination(now, spec, nodes, instance, op)
		if action != nil {
			plan.Actions = append(plan.Actions, action)
		}
		plan.Operations = append(plan.Operations, op)
	}
	return plan
}

func planOneTermination(now time.Time, spec PoolSpec, nodes []Node, instance ASGInstance, op TerminationLifecycleOperation) (TerminationLifecycleOperation, TerminationAction) {
	if instance.LifecycleState == "Terminating:Retained" {
		return planRetainedTermination(spec, nodes, op)
	}
	if instance.LifecycleState != "Terminating:Wait" {
		return op, nil
	}
	if !op.Deadline.After(now) && op.Phase != TerminationAbandonIssued {
		op.Phase = TerminationAbandonPending
		return op, CompleteTermination{InstanceID: op.InstanceID, Abandon: true}
	}
	switch op.Phase {
	case TerminationFencePending:
		return op, FenceTermination{NodeID: op.NodeID, Incarnation: op.Incarnation, Pool: spec.Name, InstanceID: op.InstanceID}
	case TerminationDraining, TerminationOfflinePending:
		node, ok := exactTerminationNode(nodes, op)
		if ok && node.State == NodeOffline && node.Active == 0 {
			op.Phase = TerminationContinuePending
			return op, CompleteTermination{InstanceID: op.InstanceID}
		}
		if ok && node.State == NodeDraining && node.Active == 0 {
			op.Phase = TerminationOfflinePending
			return op, OfflineTerminatingNode{NodeID: op.NodeID, Incarnation: op.Incarnation}
		}
		if heartbeatDue(now, op.LastHeartbeatAttemptAt) {
			op.LastHeartbeatAttemptAt = now
			return op, HeartbeatTermination{InstanceID: op.InstanceID}
		}
	case TerminationContinuePending:
		return op, CompleteTermination{InstanceID: op.InstanceID}
	case TerminationContinueIssued, TerminationAbandonIssued:
		return op, nil
	case TerminationAbandonPending:
		return op, CompleteTermination{InstanceID: op.InstanceID, Abandon: true}
	}
	return op, nil
}

func planRetainedTermination(spec PoolSpec, nodes []Node, op TerminationLifecycleOperation) (TerminationLifecycleOperation, TerminationAction) {
	if op.Phase == TerminationFencePending || op.Phase == TerminationAbandonPending || op.Phase == TerminationAbandonIssued {
		// The deadline can abandon a hook before the first successful fence, or
		// before its acknowledgement was persisted. Abandonment therefore proves
		// retention only, not that registration and placement are fenced. Repeat
		// the exact idempotent fence and persist its success before cleanup.
		op.Phase = TerminationFencePending
		return op, FenceTermination{NodeID: op.NodeID, Incarnation: op.Incarnation, Pool: spec.Name, InstanceID: op.InstanceID}
	}
	if op.Phase == TerminationRetainedTerminateIssued {
		return op, nil
	}
	// An incarnation-less fence means the provider instance had never
	// registered when the durable fence was installed. Registration is now
	// blocked by that fence, so there can be no guest work to checkpoint.
	if op.Incarnation == "" {
		op.Phase = TerminationRetainedTerminatePending
		return op, TerminateRetained{InstanceID: op.InstanceID}
	}
	node, ok := exactTerminationNode(nodes, op)
	if !ok {
		// Inventory absence is not proof of safety for an incarnation that was
		// once registered. Hold the retained instance for operator recovery.
		return op, nil
	}
	if node.State == NodeOffline && node.Active == 0 {
		op.Phase = TerminationRetainedTerminatePending
		return op, TerminateRetained{InstanceID: op.InstanceID}
	}
	if node.State == NodeDraining && node.Active == 0 {
		op.Phase = TerminationOfflinePending
		return op, OfflineTerminatingNode{NodeID: op.NodeID, Incarnation: op.Incarnation}
	}
	return op, nil
}

func TerminationActionSucceeded(operations []TerminationLifecycleOperation, action TerminationAction) []TerminationLifecycleOperation {
	result := append([]TerminationLifecycleOperation(nil), operations...)
	for index := range result {
		op := &result[index]
		switch value := action.(type) {
		case FenceTermination:
			if op.InstanceID == value.InstanceID {
				op.Phase = TerminationDraining
			}
		case OfflineTerminatingNode:
			if op.NodeID == value.NodeID && op.Incarnation == value.Incarnation {
				op.Phase = TerminationContinuePending
			}
		case CompleteTermination:
			if op.InstanceID == value.InstanceID {
				if value.Abandon {
					op.Phase = TerminationAbandonIssued
				} else {
					op.Phase = TerminationContinueIssued
				}
			}
		case TerminateRetained:
			if op.InstanceID == value.InstanceID {
				op.Phase = TerminationRetainedTerminateIssued
			}
		}
	}
	return result
}

func heartbeatDue(now, last time.Time) bool {
	return last.IsZero() || now.Sub(last) >= terminationHeartbeatInterval
}

func nodeForInstance(nodes []Node, instanceID string) (Node, bool) {
	for _, node := range nodes {
		if node.InstanceID == instanceID {
			return node, true
		}
	}
	return Node{}, false
}

func exactTerminationNode(nodes []Node, op TerminationLifecycleOperation) (Node, bool) {
	if op.Incarnation == "" {
		return Node{}, false
	}
	for _, node := range nodes {
		if node.ID == op.NodeID && node.Incarnation == op.Incarnation && node.InstanceID == op.InstanceID {
			return node, true
		}
	}
	return Node{}, false
}

func canonicalAWSNodeID(group AWSGroupIdentity, instanceID string) string {
	return strings.Join([]string{"aws", group.Partition, group.AccountID, group.Region, instanceID}, "/")
}
