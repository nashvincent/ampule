package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/ampule-project/ampule/internal/awsasg"
	"github.com/ampule-project/ampule/internal/capacity"
	"github.com/ampule-project/ampule/internal/executionpool"
)

const testProfile = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type fakePoolStore struct {
	pools    []executionPool
	patches  []executionPoolStatus
	events   *[]string
	patchErr error
}

func (f *fakePoolStore) listPools(context.Context) ([]executionPool, error) { return f.pools, nil }
func (f *fakePoolStore) patchStatus(_ context.Context, metadata objectMeta, status executionPoolStatus) (executionPool, error) {
	f.patches = append(f.patches, status)
	if f.events != nil {
		*f.events = append(*f.events, "status:"+operationPhase(status))
	}
	if f.patchErr != nil {
		return executionPool{}, f.patchErr
	}
	metadata.ResourceVersion += "next"
	return executionPool{Metadata: metadata, Status: status}, nil
}

func TestStatusConflictPreventsExternalMutation(t *testing.T) {
	now := time.Now().UTC()
	kube := &fakePoolStore{pools: []executionPool{awsPool("pool-a")}, patchErr: errors.New("Kubernetes returned 409 Conflict")}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now, Items: []capacity.Demand{{ExecutionPool: "pool-a", ExecutionProfile: capacity.UnassignedProfile, QueuedRequests: 1}}}}
	asg := &fakeASGAPI{group: awsGroup(0)}
	op := testOperator(kube, cap, asg)
	if err := op.reconcile(context.Background()); err == nil {
		t.Fatal("expected status conflict")
	}
	if len(asg.desired) != 0 || len(asg.terminations) != 0 || len(cap.actions) != 0 {
		t.Fatalf("external mutation occurred after status conflict: desired=%v terminate=%v nodes=%v", asg.desired, asg.terminations, cap.actions)
	}
}

func TestAWSFleetAboveManagedCapacityIsRejectedBeforeExternalEvidence(t *testing.T) {
	pool := awsPool("pool-a")
	pool.Spec.Limits.MaxNodes = awsasg.MaxManagedCapacity + 1
	kube := &fakePoolStore{pools: []executionPool{pool}}
	cap := &fakeCapacityAPI{}
	asg := &fakeASGAPI{group: awsGroup(0)}
	if err := testOperator(kube, cap, asg).reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(kube.patches) != 1 || kube.patches[0].Conditions[0].Reason != "InvalidConfiguration" {
		t.Fatalf("status = %+v", kube.patches)
	}
	if len(cap.targets) != 0 || len(asg.desired) != 0 || len(asg.terminations) != 0 {
		t.Fatal("invalid fleet envelope reached an external mutation boundary")
	}
}

type fakeCapacityAPI struct {
	mu            sync.Mutex
	snapshotValue capacity.Snapshot
	snapshotErr   error
	inventory     capacity.NodeInventory
	policy        capacity.AWSFleetPolicyIdentity
	policyErr     error
	actionErr     error
	actions       []capacity.NodeActionRequest
	targets       [][]capacity.NodeInventoryTarget
	events        *[]string
}

func (f *fakeCapacityAPI) snapshot(context.Context) (capacity.Snapshot, error) {
	return f.snapshotValue, f.snapshotErr
}
func (f *fakeCapacityAPI) nodes(_ context.Context, _ string, targets []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
	f.targets = append(f.targets, append([]capacity.NodeInventoryTarget(nil), targets...))
	return f.inventory, nil
}
func (f *fakeCapacityAPI) fleetPolicy(_ context.Context, pool string) (capacity.AWSFleetPolicyIdentity, error) {
	if f.policyErr != nil {
		return capacity.AWSFleetPolicyIdentity{}, f.policyErr
	}
	if f.policy.Pool != "" {
		return f.policy, nil
	}
	return testFleetPolicy(pool), nil
}
func (f *fakeCapacityAPI) nodeAction(_ context.Context, action capacity.NodeActionRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, action)
	if f.events != nil {
		*f.events = append(*f.events, "node:"+string(action.Action))
	}
	return f.actionErr
}

type fakeASGAPI struct {
	mu                   sync.Mutex
	group                awsasg.Group
	describeErr          error
	desired              []int32
	terminations         []string
	events               *[]string
	heartbeats           []string
	completions          []string
	retainedTerminations []string
	mutationDelay        time.Duration
	activeMutations      int
	maxActiveMutations   int
}

func (f *fakeASGAPI) Describe(context.Context, awsasg.Config) (awsasg.Group, error) {
	return f.group, f.describeErr
}
func (f *fakeASGAPI) SetDesired(_ context.Context, _ awsasg.Config, target int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.desired = append(f.desired, target)
	if f.events != nil {
		*f.events = append(*f.events, "desired")
	}
	return nil
}
func (f *fakeASGAPI) Terminate(_ context.Context, _ awsasg.Config, instance string, decrement bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.terminations = append(f.terminations, instance)
	if f.events != nil {
		*f.events = append(*f.events, "terminate")
	}
	return nil
}

func (f *fakeASGAPI) RecordTerminationHeartbeat(_ context.Context, _ awsasg.Config, instance string) error {
	f.beginMutation()
	defer f.endMutation()
	f.mu.Lock()
	f.heartbeats = append(f.heartbeats, instance)
	f.mu.Unlock()
	return nil
}
func (f *fakeASGAPI) CompleteTermination(_ context.Context, _ awsasg.Config, instance string, result awsasg.LifecycleResult) error {
	f.beginMutation()
	defer f.endMutation()
	f.mu.Lock()
	f.completions = append(f.completions, instance+":"+string(result))
	f.mu.Unlock()
	return nil
}
func (f *fakeASGAPI) TerminateRetained(_ context.Context, _ awsasg.Config, instance string) error {
	f.beginMutation()
	defer f.endMutation()
	f.mu.Lock()
	f.retainedTerminations = append(f.retainedTerminations, instance)
	f.mu.Unlock()
	return nil
}

func (f *fakeASGAPI) beginMutation() {
	f.mu.Lock()
	f.activeMutations++
	if f.activeMutations > f.maxActiveMutations {
		f.maxActiveMutations = f.activeMutations
	}
	delay := f.mutationDelay
	f.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
}

func (f *fakeASGAPI) endMutation() {
	f.mu.Lock()
	f.activeMutations--
	f.mu.Unlock()
}

func TestExternalTerminationPersistsFenceBeforeExactNodeMutation(t *testing.T) {
	now := time.Now().UTC()
	pool := awsPool("pool-a")
	events := []string{}
	kube := &fakePoolStore{pools: []executionPool{pool}, events: &events}
	nodeID := "aws/aws/123456789012/us-east-1/i-0123456789abcdef0"
	cap := &fakeCapacityAPI{
		snapshotValue: capacity.Snapshot{GeneratedAt: now},
		inventory: capacity.NodeInventory{Items: []capacity.NodeInventoryItem{{
			NodeID: nodeID, IncarnationID: "ninc-a", Pool: "pool-a", State: "busy", Active: true,
			ProfileRevision: testProfile, RegisteredAt: now.Add(-time.Hour), LastHeartbeatAt: now,
		}}},
		events: &events,
	}
	asg := &fakeASGAPI{group: awsGroup(1)}
	asg.group.Instances[0].Lifecycle = "Terminating:Wait"
	op := testOperator(kube, cap, asg)
	if err := op.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(kube.patches) != 2 || len(kube.patches[0].TerminationLifecycleOperations) != 1 ||
		kube.patches[0].TerminationLifecycleOperations[0].Phase != "fence_pending" ||
		kube.patches[1].TerminationLifecycleOperations[0].Phase != "draining" {
		t.Fatalf("status write-ahead sequence = %+v", kube.patches)
	}
	if len(cap.actions) != 1 || cap.actions[0] != (capacity.NodeActionRequest{
		NodeID: nodeID, IncarnationID: "ninc-a", Pool: "pool-a", ProviderInstanceID: "i-0123456789abcdef0", Action: capacity.NodeActionFenceTermination,
	}) {
		t.Fatalf("fence action = %+v", cap.actions)
	}
	if len(asg.completions) != 0 || len(asg.retainedTerminations) != 0 {
		t.Fatal("termination completed before drain")
	}
	if !reflect.DeepEqual(events, []string{"status:fence_pending", "node:fence-termination", "status:draining"}) {
		t.Fatalf("write-ahead order = %v", events)
	}
}

func TestDemandFailureStillPersistsAndFencesExternalTermination(t *testing.T) {
	now := time.Now().UTC()
	pool := awsPool("pool-a")
	events := []string{}
	kube := &fakePoolStore{pools: []executionPool{pool}, events: &events}
	nodeID := "aws/aws/123456789012/us-east-1/i-0123456789abcdef0"
	demandErr := errors.New("demand database unavailable")
	cap := &fakeCapacityAPI{
		snapshotErr: demandErr,
		inventory: capacity.NodeInventory{Items: []capacity.NodeInventoryItem{{
			NodeID: nodeID, IncarnationID: "ninc-a", Pool: "pool-a", State: "busy", Active: true,
			ProfileRevision: testProfile, RegisteredAt: now.Add(-time.Hour), LastHeartbeatAt: now,
		}}},
		events: &events,
	}
	asg := &fakeASGAPI{group: awsGroup(1)}
	asg.group.Instances[0].Lifecycle = "Terminating:Wait"

	err := testOperator(kube, cap, asg).reconcile(context.Background())
	if !errors.Is(err, demandErr) {
		t.Fatalf("reconcile error = %v, want demand failure", err)
	}
	if len(kube.patches) != 2 || len(kube.patches[0].TerminationLifecycleOperations) != 1 ||
		kube.patches[0].TerminationLifecycleOperations[0].Phase != "fence_pending" ||
		kube.patches[1].TerminationLifecycleOperations[0].Phase != "draining" {
		t.Fatalf("status write-ahead sequence = %+v", kube.patches)
	}
	if len(cap.actions) != 1 || cap.actions[0].Action != capacity.NodeActionFenceTermination {
		t.Fatalf("termination recovery action = %+v", cap.actions)
	}
	if len(asg.desired) != 0 || len(asg.terminations) != 0 {
		t.Fatalf("ordinary capacity mutated during demand outage: desired=%v terminate=%v", asg.desired, asg.terminations)
	}
	for _, patch := range kube.patches {
		if len(patch.Conditions) == 0 || patch.Conditions[0].Reason != "DemandUnavailable" {
			t.Fatalf("demand outage condition missing from %+v", patch.Conditions)
		}
	}
	if !reflect.DeepEqual(events, []string{"status:fence_pending", "node:fence-termination", "status:draining"}) {
		t.Fatalf("write-ahead order = %v", events)
	}
}

func TestTerminationStatusConflictPreventsFenceMutation(t *testing.T) {
	now := time.Now().UTC()
	pool := awsPool("pool-a")
	kube := &fakePoolStore{pools: []executionPool{pool}, patchErr: errors.New("conflict")}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}}
	asg := &fakeASGAPI{group: awsGroup(1)}
	asg.group.Instances[0].Lifecycle = "Terminating:Wait"
	if err := testOperator(kube, cap, asg).reconcile(context.Background()); err == nil {
		t.Fatal("expected conflict")
	}
	if len(cap.actions) != 0 || len(asg.heartbeats) != 0 || len(asg.completions) != 0 || len(asg.retainedTerminations) != 0 {
		t.Fatal("external mutation occurred before lifecycle status was durable")
	}
}

func TestFailedFenceRecoversAfterDeadlineAndRetention(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			now := time.Now().UTC()
			pool := awsPool("pool-a")
			pool.Status.ObservedGeneration = pool.Metadata.Generation
			instanceID := "i-0123456789abcdef0"
			nodeID := "aws/aws/123456789012/us-east-1/" + instanceID
			events := []string{}
			kube := &fakePoolStore{events: &events}
			cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}, actionErr: errors.New("fence unavailable"), events: &events}
			if registered {
				cap.inventory.Items = []capacity.NodeInventoryItem{{
					NodeID: nodeID, IncarnationID: "ninc-a", Pool: "pool-a", State: "busy", Active: true,
					ProfileRevision: testProfile, RegisteredAt: now.Add(-time.Hour), LastHeartbeatAt: now,
				}}
			}
			asg := &fakeASGAPI{group: awsGroup(1)}
			asg.group.Instances[0].Lifecycle = "Terminating:Wait"
			op := testOperator(kube, cap, asg)
			reconcile := func(wantFailure bool) {
				t.Helper()
				err := op.reconcilePool(context.Background(), pool, cap.snapshotValue, nil)
				if (err != nil) != wantFailure {
					t.Fatalf("reconcile error = %v, wantFailure = %t", err, wantFailure)
				}
				pool.Status = kube.patches[len(kube.patches)-1]
			}
			reconcile(true)
			if pool.Status.TerminationLifecycleOperations[0].Phase != string(executionpool.TerminationFencePending) {
				t.Fatal("failed first fence was acknowledged")
			}
			pool.Status.TerminationLifecycleOperations[0].DeadlineAt = now.Add(-time.Second)
			reconcile(false)
			if pool.Status.TerminationLifecycleOperations[0].Phase != string(executionpool.TerminationAbandonIssued) ||
				!reflect.DeepEqual(asg.completions, []string{instanceID + ":ABANDON"}) {
				t.Fatalf("deadline did not retain unfenced instance: %+v", pool.Status)
			}
			asg.group.Instances[0].Lifecycle = "Terminating:Retained"
			reconcile(true)
			if pool.Status.TerminationLifecycleOperations[0].Phase != string(executionpool.TerminationFencePending) || len(asg.retainedTerminations) != 0 {
				t.Fatal("retained cleanup proceeded without a successful fence")
			}
			cap.actionErr = nil
			events = nil
			reconcile(false)
			if !reflect.DeepEqual(events, []string{"status:fence_pending", "node:fence-termination", "status:draining"}) || len(asg.retainedTerminations) != 0 {
				t.Fatalf("recovered fence did not preserve write-ahead ordering: %v", events)
			}
			if registered {
				// A successful fence starts draining; it is not proof that active
				// work is finished. The exact node must still drain and go offline.
				cap.inventory.Items[0].State = "draining"
				reconcile(false)
				if len(asg.retainedTerminations) != 0 {
					t.Fatal("busy fenced instance was terminated")
				}
				cap.inventory.Items[0].Active = false
				reconcile(false)
				if cap.actions[len(cap.actions)-1].Action != capacity.NodeActionOffline {
					t.Fatal("drained exact incarnation did not transition offline")
				}
				cap.inventory.Items[0].State = "offline"
			}
			reconcile(false)
			if !reflect.DeepEqual(asg.retainedTerminations, []string{instanceID}) {
				t.Fatalf("safe retained cleanup = %v", asg.retainedTerminations)
			}
		})
	}
}

func TestScaleOutPersistsStatusBeforeAWSMutation(t *testing.T) {
	now := time.Now().UTC()
	events := []string{}
	kube := &fakePoolStore{pools: []executionPool{awsPool("pool-a")}, events: &events}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now, Items: []capacity.Demand{{ExecutionPool: "pool-a", ExecutionProfile: capacity.UnassignedProfile, QueuedRequests: 1}}}}
	asg := &fakeASGAPI{group: awsGroup(0), events: &events}
	op := testOperator(kube, cap, asg)

	if err := op.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(asg.desired, []int32{1}) {
		t.Fatalf("desired mutations = %v", asg.desired)
	}
	if !reflect.DeepEqual(events, []string{"status:", "desired"}) {
		t.Fatalf("event order = %v", events)
	}
	if !op.ready.Load() {
		t.Fatal("operator did not become ready after listing pools")
	}
}

func TestTerminationPersistsPendingThenIssued(t *testing.T) {
	now := time.Now().UTC()
	nodeID := "aws/aws/123456789012/us-east-1/i-0123456789abcdef0"
	incarnation := "ninc-1"
	events := []string{}
	pool := awsPool("pool-a")
	pool.Status.ObservedGeneration = pool.Metadata.Generation
	pool.Status.LastFreshDemandAt = ptrTime(now.Add(-time.Second))
	pool.Status.ScaleInOperation = &scaleInOperationStatus{
		NodeID: nodeID, IncarnationID: incarnation, InstanceID: "i-0123456789abcdef0",
		Phase: string(executionpool.ScaleInOfflinePending), StartedAt: now.Add(-time.Minute), DeadlineAt: now.Add(time.Minute),
	}
	kube := &fakePoolStore{pools: []executionPool{pool}, events: &events}
	retired := now.Add(-time.Minute)
	cap := &fakeCapacityAPI{
		snapshotValue: capacity.Snapshot{GeneratedAt: now},
		inventory: capacity.NodeInventory{Items: []capacity.NodeInventoryItem{{
			NodeID: nodeID, IncarnationID: incarnation, Pool: "pool-a", State: "offline",
			ProfileRevision: testProfile, RegisteredAt: now.Add(-time.Hour), LastHeartbeatAt: now,
			TerminationRequestedAt: &retired,
		}}},
	}
	asg := &fakeASGAPI{group: awsGroup(1), events: &events}
	op := testOperator(kube, cap, asg)

	if err := op.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"status:terminate_decrement_pending", "terminate", "status:terminate_decrement_issued"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("event order = %v, want %v", events, want)
	}
	if !reflect.DeepEqual(asg.terminations, []string{"i-0123456789abcdef0"}) {
		t.Fatalf("terminations = %v", asg.terminations)
	}
	if len(cap.targets) != 1 || len(cap.targets[0]) != 1 || cap.targets[0][0].NodeID != nodeID || cap.targets[0][0].IncarnationID != incarnation {
		t.Fatalf("inventory recovery target = %+v", cap.targets)
	}
}

func TestOperationSpecChangedRemainsHeldAcrossReconciliationPasses(t *testing.T) {
	now := time.Now().UTC()
	pool := awsPool("pool-a")
	pool.Metadata.Generation = 2
	pool.Status.ObservedGeneration = 1
	pool.Status.LastFreshDemandAt = ptrTime(now.Add(-time.Second))
	pool.Status.ScaleInOperation = &scaleInOperationStatus{
		NodeID: "aws/aws/123456789012/us-east-1/i-0123456789abcdef0", IncarnationID: "ninc-1",
		InstanceID: "i-0123456789abcdef0", Phase: string(executionpool.ScaleInOfflinePending),
		StartedAt: now.Add(-time.Minute), DeadlineAt: now.Add(time.Minute),
	}
	kube := &fakePoolStore{}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}}
	asg := &fakeASGAPI{group: awsGroup(1)}
	op := testOperator(kube, cap, asg)

	for pass := 1; pass <= 2; pass++ {
		if err := op.reconcilePool(context.Background(), pool, cap.snapshotValue, nil); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if got := kube.patches[len(kube.patches)-1]; got.ObservedGeneration != 1 {
			t.Fatalf("pass %d advanced observedGeneration to %d", pass, got.ObservedGeneration)
		} else {
			pool.Status = got
		}
	}

	if len(asg.desired) != 0 || len(asg.terminations) != 0 || len(cap.actions) != 0 {
		t.Fatalf("held operation resumed: desired=%v terminate=%v nodes=%v", asg.desired, asg.terminations, cap.actions)
	}
	if len(kube.patches) != 2 {
		t.Fatalf("status patches = %d, want one hold patch per pass", len(kube.patches))
	}
	for index, status := range kube.patches {
		if len(status.Conditions) != 1 || status.Conditions[0].Reason != "OperationSpecChanged" {
			t.Fatalf("pass %d status = %+v", index+1, status)
		}
	}
}

func TestUnregisteredInstanceReplacementPersistsPendingThenIssued(t *testing.T) {
	now := time.Now().UTC()
	events := []string{}
	kube := &fakePoolStore{pools: []executionPool{awsPool("pool-a")}, events: &events}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now, Items: []capacity.Demand{{ExecutionPool: "pool-a", ExecutionProfile: capacity.UnassignedProfile, QueuedRequests: 1}}}}
	asg := &fakeASGAPI{group: awsGroup(1), events: &events}
	op := testOperator(kube, cap, asg)
	if err := op.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"status:terminate_pending", "terminate", "status:terminate_issued"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("event order = %v, want %v", events, want)
	}
	if !reflect.DeepEqual(asg.terminations, []string{"i-0123456789abcdef0"}) {
		t.Fatalf("terminations = %v", asg.terminations)
	}
}

func TestPoolFailureDoesNotStarveLaterStaticPool(t *testing.T) {
	now := time.Now().UTC()
	kube := &fakePoolStore{pools: []executionPool{awsPool("broken"), {Metadata: objectMeta{Name: "local", Generation: 1}, Spec: executionPoolSpec{Provider: "static"}}}}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}}
	asg := &fakeASGAPI{describeErr: errors.New("AWS unavailable")}
	op := testOperator(kube, cap, asg)

	if err := op.reconcile(context.Background()); err == nil {
		t.Fatal("expected partial reconciliation error")
	}
	if len(kube.patches) != 2 {
		t.Fatalf("status patches = %d, want both pools", len(kube.patches))
	}
	if kube.patches[1].Conditions[0].Reason != "StaticProviderConfigured" {
		t.Fatalf("later pool not reconciled: %+v", kube.patches[1])
	}
}

func TestTruncatedInventoryHoldsWithoutAWSMutation(t *testing.T) {
	now := time.Now().UTC()
	kube := &fakePoolStore{pools: []executionPool{awsPool("pool-a")}}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}, inventory: capacity.NodeInventory{Truncated: true}}
	asg := &fakeASGAPI{group: awsGroup(0)}
	op := testOperator(kube, cap, asg)
	if err := op.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(asg.desired) != 0 || len(asg.terminations) != 0 || len(cap.actions) != 0 {
		t.Fatal("truncated inventory caused an external mutation")
	}
	if len(kube.patches) != 1 || kube.patches[0].Conditions[0].Reason != "NodeInventoryTruncated" {
		t.Fatalf("status = %+v", kube.patches)
	}
}

func TestTruncatedGenericInventoryStillFencesExactLifecycleTarget(t *testing.T) {
	now := time.Now().UTC()
	nodeID := "aws/aws/123456789012/us-east-1/i-0123456789abcdef0"
	kube := &fakePoolStore{pools: []executionPool{awsPool("pool-a")}}
	cap := &fakeCapacityAPI{
		snapshotValue: capacity.Snapshot{GeneratedAt: now},
		inventory: capacity.NodeInventory{Truncated: true, Items: []capacity.NodeInventoryItem{{
			NodeID: nodeID, IncarnationID: "ninc-a", Pool: "pool-a", State: "busy", Active: true,
			ProfileRevision: testProfile, RegisteredAt: now.Add(-time.Hour), LastHeartbeatAt: now,
		}}},
	}
	asg := &fakeASGAPI{group: awsGroup(1)}
	asg.group.Instances[0].Lifecycle = "Terminating:Wait"
	if err := testOperator(kube, cap, asg).reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(cap.actions) != 1 || cap.actions[0].Action != capacity.NodeActionFenceTermination ||
		cap.actions[0].NodeID != nodeID || cap.actions[0].IncarnationID != "ninc-a" {
		t.Fatalf("targeted lifecycle action = %+v", cap.actions)
	}
	if len(asg.desired) != 0 || len(asg.terminations) != 0 {
		t.Fatal("truncated generic inventory caused an ordinary AWS mutation")
	}
	if len(kube.patches) != 2 || kube.patches[0].Conditions[0].Reason != "NodeInventoryTruncated" ||
		kube.patches[1].Conditions[0].Reason != "NodeInventoryTruncated" {
		t.Fatalf("truncated lifecycle status = %+v", kube.patches)
	}
	if len(cap.targets) != 1 || !reflect.DeepEqual(cap.targets[0], []capacity.NodeInventoryTarget{{NodeID: nodeID}}) {
		t.Fatalf("target discovery request = %+v", cap.targets)
	}
}

func TestAllConcurrentOfflineLifecycleTargetsAreRequestedAndCleanedUp(t *testing.T) {
	now := time.Now().UTC()
	pool := awsPool("pool-a")
	pool.Status.ObservedGeneration = pool.Metadata.Generation
	instances := []awsasg.Instance{
		{ID: "i-00000000000000001", Lifecycle: "Terminating:Retained", Health: "Healthy", LaunchTime: now.Add(-time.Hour)},
		{ID: "i-00000000000000002", Lifecycle: "Terminating:Retained", Health: "Healthy", LaunchTime: now.Add(-time.Hour)},
	}
	items := make([]capacity.NodeInventoryItem, 0, len(instances))
	for index, instance := range instances {
		nodeID := "aws/aws/123456789012/us-east-1/" + instance.ID
		incarnation := fmt.Sprintf("ninc-%d", index+1)
		pool.Status.TerminationLifecycleOperations = append(pool.Status.TerminationLifecycleOperations, terminationLifecycleOperationStatus{
			InstanceID: instance.ID, NodeID: nodeID, IncarnationID: incarnation,
			Phase: string(executionpool.TerminationAbandonIssued), StartedAt: now.Add(-time.Minute), DeadlineAt: now.Add(time.Minute),
		})
		items = append(items, capacity.NodeInventoryItem{
			NodeID: nodeID, IncarnationID: incarnation, Pool: "pool-a", State: "offline",
			ProfileRevision: testProfile, RegisteredAt: now.Add(-time.Hour), LastHeartbeatAt: now,
		})
	}
	kube := &fakePoolStore{pools: []executionPool{pool}}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}, inventory: capacity.NodeInventory{Items: items}}
	asg := &fakeASGAPI{group: awsasg.Group{DesiredCapacity: 0, MaxSize: 3, Instances: instances}}
	if err := testOperator(kube, cap, asg).reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantTargets := []capacity.NodeInventoryTarget{
		{NodeID: pool.Status.TerminationLifecycleOperations[0].NodeID, IncarnationID: "ninc-1"},
		{NodeID: pool.Status.TerminationLifecycleOperations[1].NodeID, IncarnationID: "ninc-2"},
	}
	if len(cap.targets) != 1 || !reflect.DeepEqual(cap.targets[0], wantTargets) {
		t.Fatalf("concurrent recovery targets = %+v, want %+v", cap.targets, wantTargets)
	}
	if len(cap.actions) != len(instances) || len(asg.retainedTerminations) != 0 {
		t.Fatal("abandoned instances must be re-fenced before retained cleanup")
	}
	kube.pools[0].Status = kube.patches[len(kube.patches)-1]
	if err := testOperator(kube, cap, asg).reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	sort.Strings(asg.retainedTerminations)
	if !reflect.DeepEqual(asg.retainedTerminations, []string{"i-00000000000000001", "i-00000000000000002"}) {
		t.Fatalf("retained cleanup = %v", asg.retainedTerminations)
	}
}

func TestReconcileHeartbeatsMaximumLifecycleEnvelopeConcurrently(t *testing.T) {
	now := time.Now().UTC()
	pool := awsPool("pool-a")
	pool.Status.ObservedGeneration = pool.Metadata.Generation
	const targetCount = awsasg.MaxManagedInstances
	instances := make([]awsasg.Instance, 0, targetCount)
	items := make([]capacity.NodeInventoryItem, 0, targetCount)
	for index := 0; index < targetCount; index++ {
		instanceID := fmt.Sprintf("i-%017x", index+1)
		nodeID := "aws/aws/123456789012/us-east-1/" + instanceID
		incarnation := fmt.Sprintf("ninc-%d", index+1)
		instances = append(instances, awsasg.Instance{ID: instanceID, Lifecycle: "Terminating:Wait", Health: "Healthy", LaunchTime: now.Add(-time.Hour)})
		pool.Status.TerminationLifecycleOperations = append(pool.Status.TerminationLifecycleOperations, terminationLifecycleOperationStatus{
			InstanceID: instanceID, NodeID: nodeID, IncarnationID: incarnation,
			Phase: string(executionpool.TerminationDraining), StartedAt: now.Add(-time.Minute), DeadlineAt: now.Add(time.Minute),
		})
		items = append(items, capacity.NodeInventoryItem{
			NodeID: nodeID, IncarnationID: incarnation, Pool: "pool-a", State: "draining", Active: true,
			ProfileRevision: testProfile, RegisteredAt: now.Add(-time.Hour), LastHeartbeatAt: now,
		})
	}
	kube := &fakePoolStore{pools: []executionPool{pool}}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}, inventory: capacity.NodeInventory{Items: items, Truncated: true}}
	asg := &fakeASGAPI{group: awsasg.Group{DesiredCapacity: 0, MaxSize: awsasg.MaxManagedCapacity, Instances: instances}, mutationDelay: 5 * time.Millisecond}
	if err := testOperator(kube, cap, asg).reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(cap.targets) != 1 || len(cap.targets[0]) != targetCount {
		t.Fatalf("inventory targets = %d", len(cap.targets[0]))
	}
	if len(asg.heartbeats) != targetCount {
		t.Fatalf("heartbeats = %d, want %d", len(asg.heartbeats), targetCount)
	}
	if asg.maxActiveMutations != maxConcurrentTerminationActions {
		t.Fatalf("maximum concurrent heartbeats = %d, want %d", asg.maxActiveMutations, maxConcurrentTerminationActions)
	}
	if len(kube.patches) != 2 || len(kube.patches[1].TerminationLifecycleOperations) != targetCount {
		t.Fatalf("durable lifecycle operations were truncated: patches=%d operations=%d", len(kube.patches), len(kube.patches[len(kube.patches)-1].TerminationLifecycleOperations))
	}
}

func TestUnregisteredReplacementSuccessPreservesLifecycleOperations(t *testing.T) {
	now := time.Now().UTC()
	pool := awsPool("pool-a")
	pool.Status.ObservedGeneration = pool.Metadata.Generation
	pool.Status.LastFreshDemandAt = ptrTime(now.Add(-time.Second))
	pool.Status.UnregisteredReplacementOperation = &unregisteredReplacementOperationStatus{
		InstanceID: "i-00000000000000001", Phase: string(executionpool.UnregisteredReplacementTerminatePending),
		StartedAt: now.Add(-time.Minute), DeadlineAt: now.Add(time.Minute),
	}
	pool.Status.TerminationLifecycleOperations = []terminationLifecycleOperationStatus{{
		InstanceID: "i-00000000000000002", NodeID: "aws/aws/123456789012/us-east-1/i-00000000000000002",
		Phase: string(executionpool.TerminationContinueIssued), StartedAt: now.Add(-time.Minute), DeadlineAt: now.Add(time.Minute),
	}}
	kube := &fakePoolStore{pools: []executionPool{pool}}
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now, Items: []capacity.Demand{{
		ExecutionPool: "pool-a", ExecutionProfile: capacity.UnassignedProfile, QueuedRequests: 1,
	}}}}
	asg := &fakeASGAPI{group: awsasg.Group{DesiredCapacity: 1, MaxSize: 3, Instances: []awsasg.Instance{
		{ID: "i-00000000000000001", Lifecycle: "InService", Health: "Healthy", ProtectedFromScaleIn: true, LaunchTime: now.Add(-time.Hour)},
		{ID: "i-00000000000000002", Lifecycle: "Terminating:Wait", Health: "Healthy", LaunchTime: now.Add(-time.Hour)},
	}}}
	if err := testOperator(kube, cap, asg).reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(kube.patches) != 2 || len(kube.patches[1].TerminationLifecycleOperations) != 1 ||
		kube.patches[1].TerminationLifecycleOperations[0].InstanceID != "i-00000000000000002" {
		t.Fatalf("issued status lost lifecycle operations: %+v", kube.patches)
	}
	if !reflect.DeepEqual(asg.terminations, []string{"i-00000000000000001"}) {
		t.Fatalf("replacement termination = %v", asg.terminations)
	}
}

func TestPlannerDemandSeparatesCompatibleAndMismatchedProfiles(t *testing.T) {
	now := time.Now().UTC()
	result := plannerDemand(capacity.Snapshot{GeneratedAt: now, Items: []capacity.Demand{
		{ExecutionPool: "pool", ExecutionProfile: capacity.UnassignedProfile, QueuedRequests: 2},
		{ExecutionPool: "pool", ExecutionProfile: testProfile, QueuedRequests: 3, ImmediatelyEligibleSlots: 1, Attempts: capacity.AttemptCounts{Running: 1}},
		{ExecutionPool: "pool", ExecutionProfile: "old", QueuedRequests: 4, Attempts: capacity.AttemptCounts{Checkpointing: 1}},
		{ExecutionPool: "other", ExecutionProfile: testProfile, QueuedRequests: 99},
	}}, "pool", testProfile)
	if result.Queued != 5 || result.EligibleSlots != 1 || result.Active.Total() != 2 || result.ProfileMismatches != 5 {
		t.Fatalf("unexpected aggregate: %+v", result)
	}
}

func TestFleetPolicyMismatchHoldsBeforeAWS(t *testing.T) {
	now := time.Now().UTC()
	kube := &fakePoolStore{pools: []executionPool{awsPool("pool-a")}}
	policy := testFleetPolicy("pool-a")
	policy.CatalogRevision = "different-policy"
	cap := &fakeCapacityAPI{snapshotValue: capacity.Snapshot{GeneratedAt: now}, policy: policy}
	asg := &fakeASGAPI{group: awsGroup(0)}
	op := testOperator(kube, cap, asg)
	if err := op.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(asg.desired) != 0 || len(asg.terminations) != 0 {
		t.Fatal("fleet policy mismatch reached AWS")
	}
	if len(kube.patches) != 1 || kube.patches[0].Conditions[0].Reason != "FleetPolicyMismatch" {
		t.Fatalf("status = %+v", kube.patches)
	}
}

func TestAWSInstanceIDRequiresExactCanonicalIdentity(t *testing.T) {
	group := executionpool.AWSGroupIdentity{Partition: "aws", AccountID: "123456789012", Region: "us-east-1"}
	tests := map[string]string{
		"aws/aws/123456789012/us-east-1/i-0123456789abcdef0": "i-0123456789abcdef0",
		"aws/aws/999999999999/us-east-1/i-0123456789abcdef0": "",
		"aws/aws/123456789012/us-west-2/i-0123456789abcdef0": "",
		"aws/aws/123456789012/us-east-1/i-NOTHEX":            "",
		"aws/aws/123456789012/us-east-1/i-01234567/extra":    "",
	}
	for input, want := range tests {
		if got := awsInstanceID(input, group); got != want {
			t.Errorf("awsInstanceID(%q) = %q, want %q", input, got, want)
		}
	}
}

func awsPool(name string) executionPool {
	return executionPool{
		Metadata: objectMeta{Name: name, Generation: 1},
		Spec: executionPoolSpec{
			Provider: "aws-asg", Architecture: "amd64", ExecutionProfileRevision: testProfile,
			Limits: executionPoolLimits{MaxNodes: 3, MaxMicroVMsPerNode: 1},
			AWS:    &executionPoolAWS{AccountID: "123456789012", Region: "us-east-1", AutoScalingGroupName: "ampule-pool-a", LaunchTemplateID: "lt-0123456789abcdef0", LaunchTemplateVersion: "1", AdmissionPolicyRevision: "policy-v1", ScaleDownDelaySeconds: 300, RegistrationGraceSeconds: 600, DrainDeadlineSeconds: 300, TerminationHookName: "ampule-terminate"},
		},
	}
}

func awsGroup(desired int32) awsasg.Group {
	group := awsasg.Group{DesiredCapacity: desired, MaxSize: 3}
	if desired > 0 {
		group.Instances = []awsasg.Instance{{ID: "i-0123456789abcdef0", Lifecycle: "InService", Health: "Healthy", ProtectedFromScaleIn: true, LaunchTime: time.Now().UTC().Add(-time.Hour)}}
	}
	return group
}

func testFleetPolicy(pool string) capacity.AWSFleetPolicyIdentity {
	return capacity.AWSFleetPolicyIdentity{
		CatalogRevision: "policy-v1", Pool: pool, Partition: "aws", AccountID: "123456789012",
		Region: "us-east-1", AutoScalingGroup: "ampule-pool-a",
		LaunchTemplateID: "lt-0123456789abcdef0", LaunchTemplateVersion: "1",
		TerminationHookName: "ampule-terminate",
	}
}

func testOperator(kube poolStore, capacity capacityAPI, asg asgAPI) *operator {
	return &operator{kube: kube, capacity: capacity, asg: asg, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func operationPhase(status executionPoolStatus) string {
	if len(status.TerminationLifecycleOperations) != 0 {
		return status.TerminationLifecycleOperations[0].Phase
	}
	if status.ScaleInOperation != nil {
		return status.ScaleInOperation.Phase
	}
	if status.UnregisteredReplacementOperation != nil {
		return status.UnregisteredReplacementOperation.Phase
	}
	return ""
}

func ptrTime(value time.Time) *time.Time { return &value }
