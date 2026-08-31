package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/ampule-project/ampule/db/migrations"
	"github.com/ampule-project/ampule/internal/capacity"
	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
)

func TestCapacitySnapshotPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	session, err := store.CreateSession(ctx, "ses_capacity", "capacity-session", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_capacity", session.ID, "capacity-request", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.CapacitySnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 || snapshot.Items[0].ExecutionProfile != capacity.UnassignedProfile ||
		snapshot.Items[0].QueuedRequests != 1 || snapshot.Items[0].OldestQueuedAt == nil {
		t.Fatalf("unassigned zero-node demand = %+v", snapshot.Items)
	}

	registration := integrationRegistration(t, "node_capacity")
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, err = store.CapacitySnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 {
		t.Fatalf("scheduled capacity groups = %+v", snapshot.Items)
	}
	item := snapshot.Items[0]
	if item.ExecutionPool != "local" || item.ExecutionProfile != registration.ExecutionProfile.Revision ||
		item.QueuedRequests != 0 || item.Attempts.Provisioning != 1 || item.Nodes.Busy != 1 ||
		item.RegisteredSlots != 1 || item.ImmediatelyEligibleSlots != 0 {
		t.Fatalf("scheduled capacity = %+v", item)
	}

	attemptID := attemptForRequest(t, ctx, store, "req_capacity")
	if _, err := store.db.ExecContext(ctx, `
		UPDATE execution_attempts
		SET started_at = created_at + interval '2 seconds',
		    terminal_received_at = created_at + interval '5 seconds'
		WHERE id = $1`, attemptID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
		UPDATE requests SET completed_at = created_at + interval '8 seconds' WHERE id = 'req_capacity'`); err != nil {
		t.Fatal(err)
	}
	durations, err := store.LifecycleDurations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantPhases := map[string]bool{"queue": false, "provisioning": false, "execution": false, "request_total": false}
	for _, duration := range durations {
		if _, exists := wantPhases[duration.Phase]; exists && duration.Count == 1 && duration.SumSeconds >= 0 {
			wantPhases[duration.Phase] = true
		}
	}
	for phase, present := range wantPhases {
		if !present {
			t.Fatalf("lifecycle duration %q missing from %+v", phase, durations)
		}
	}
}

func TestNativeOutputLimitStopsAttemptWithoutUnboundedPersistencePostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := store.SetNativeOutputLimits(1<<20, 1); err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession(ctx, "ses_output_limit", "output-limit-session", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_output_limit", session.ID, "output-limit-request", []byte(`{"argv":["yes"]}`)); err != nil {
		t.Fatal(err)
	}
	registration := integrationRegistration(t, "node_output_limit")
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	attemptID := attemptForRequest(t, ctx, store, "req_output_limit")
	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptID, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	first := []byte(`{"sequence":2,"event":"process.output","stream":"stdout","data_utf8":"first"}`)
	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptID, first); err != nil {
		t.Fatal(err)
	}
	limited := []byte(`{"sequence":3,"event":"process.output","stream":"stdout","data_utf8":"second"}`)
	limitedSequence, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptID, limited)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptID, limited); err != nil || duplicate != limitedSequence {
		t.Fatalf("limited event replay = %d, %v; want %d", duplicate, err, limitedSequence)
	}
	if dropped, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptID, []byte(`{"sequence":4,"event":"process.output","stream":"stdout","data_utf8":"third"}`)); err != nil || dropped != 0 {
		t.Fatalf("post-limit event = %d, %v; want dropped", dropped, err)
	}
	var bytesStored, eventsStored, failCommands, nativeRows int64
	var reached bool
	if err := store.db.QueryRowContext(ctx, `
		SELECT native_output_bytes, native_output_events, output_limit_reached
		FROM requests WHERE id = 'req_output_limit'`).Scan(&bytesStored, &eventsStored, &reached); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM node_commands WHERE attempt_id = $1 AND kind = 'attempt.fail'`, attemptID).Scan(&failCommands); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM native_events WHERE attempt_id = $1`, attemptID).Scan(&nativeRows); err != nil {
		t.Fatal(err)
	}
	if bytesStored != int64(len(first)) || eventsStored != 1 || !reached || failCommands != 1 || nativeRows != 3 {
		t.Fatalf("output accounting bytes=%d events=%d reached=%v fail_commands=%d rows=%d", bytesStored, eventsStored, reached, failCommands, nativeRows)
	}
	var limitedEvent string
	if err := store.db.QueryRowContext(ctx, `SELECT payload->>'event' FROM native_events WHERE attempt_id = $1 AND native_sequence = 3`, attemptID).Scan(&limitedEvent); err != nil {
		t.Fatal(err)
	}
	if limitedEvent != "service.output_limit_exceeded" {
		t.Fatalf("limit lifecycle event = %q", limitedEvent)
	}
}

func TestExpiredRequestQueuesFailureCommandPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := store.CreateSession(ctx, "ses_runtime_limit", "runtime-limit-session", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_runtime_limit", session.ID, "runtime-limit-request", []byte(`{"argv":["sleep","3600"]}`)); err != nil {
		t.Fatal(err)
	}
	registration := integrationRegistration(t, "node_runtime_limit")
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	attemptID := attemptForRequest(t, ctx, store, "req_runtime_limit")
	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptID, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE execution_attempts SET started_at = now() - interval '2 hours' WHERE id = $1`, attemptID); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileOneExpiredRequest(ctx, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileOneExpiredRequest(ctx, time.Now().Add(-time.Hour)); !errors.Is(err, ErrNoWork) {
		t.Fatalf("duplicate runtime reconciliation = %v, want no work", err)
	}
	var commands, lifecycle int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM node_commands WHERE attempt_id = $1 AND kind = 'attempt.fail'`, attemptID).Scan(&commands); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM lifecycle_events WHERE attempt_id = $1 AND kind = 'request.limit_exceeded'`, attemptID).Scan(&lifecycle); err != nil {
		t.Fatal(err)
	}
	if commands != 1 || lifecycle != 1 {
		t.Fatalf("runtime enforcement commands=%d lifecycle=%d", commands, lifecycle)
	}
}

func integrationProfile(t *testing.T, architecture string) domain.ExecutionProfile {
	t.Helper()
	profile, err := executionprofile.Seal(domain.ExecutionProfile{
		ID: "integration-" + architecture, Architecture: architecture,
		GuestKernelDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		GuestImageVersion: "test", GuestImageDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		SupervisorVersion: "test", GuestProtocolVersion: "vsock-jsonl-demo-v1", WorkspaceFormat: "ext4-v1",
		HarnessVersions: map[string]string{"raw-process": "builtin-v1", "pi": "test", "claude-code": "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func integrationRegistration(t *testing.T, id string) NodeRegistration {
	return NodeRegistration{ID: id, IncarnationID: "ninc_" + id, Pool: "local", Architecture: "arm64", Capacity: nodev1.Capacity{VCPUs: 1, MemoryBytes: 256 << 20, MaxMicroVMs: 1}, ExecutionProfile: integrationProfile(t, "arm64")}
}

const integrationDatabaseEnv = "AMPULE_TEST_DATABASE_URL"

func TestNodePoolAuthorizationPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	registration := integrationRegistration(t, "node_pool_auth")
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	if err := store.AuthorizeNodePoolIfRegistered(ctx, registration.ID, registration.IncarnationID, registration.Pool); err != nil {
		t.Fatalf("matching pool was rejected: %v", err)
	}
	if err := store.AuthorizeNodePoolIfRegistered(ctx, registration.ID, registration.IncarnationID, "other"); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong pool error = %v", err)
	}
	if err := store.AuthorizeNodePoolIfRegistered(ctx, registration.ID, "ninc_stale", "other"); err != nil {
		t.Fatalf("stale incarnation should retain lifecycle fencing semantics: %v", err)
	}
}

func TestOperatorNodeRetirementFencePostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	registration := integrationRegistration(t, "node_operator_retirement")
	registration.Pool = "pool-retirement"
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}

	const concurrentRetires = 8
	errorsFound := make(chan error, concurrentRetires)
	var workers sync.WaitGroup
	for range concurrentRetires {
		workers.Add(1)
		go func() {
			defer workers.Done()
			errorsFound <- store.RetireExecutionNode(ctx, registration.ID, registration.IncarnationID)
		}()
	}
	workers.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatalf("concurrent retirement: %v", err)
		}
	}

	inventory, err := store.ListExecutionNodes(ctx, registration.Pool, MaxNodeInventoryRows, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Items) != 1 || inventory.Items[0].State != "draining" || inventory.Items[0].Active ||
		inventory.Items[0].TerminationRequestedAt == nil || inventory.Items[0].DrainRequestedAt == nil {
		t.Fatalf("retired inventory = %+v", inventory.Items)
	}

	// The current agent may repeat registration, but the durable drain fence is
	// retained and it cannot return to placement.
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatalf("same-incarnation registration was not idempotent: %v", err)
	}
	inventory, err = store.ListExecutionNodes(ctx, registration.Pool, MaxNodeInventoryRows, nil)
	if err != nil || inventory.Items[0].State != "draining" || inventory.Items[0].TerminationRequestedAt == nil {
		t.Fatalf("same-incarnation registration cleared retirement: %+v, %v", inventory.Items, err)
	}

	newIncarnation := registration
	newIncarnation.IncarnationID = "ninc_replacement"
	if err := store.RegisterNode(ctx, newIncarnation); !errors.Is(err, ErrConflict) {
		t.Fatalf("retired node ID accepted a new incarnation: %v", err)
	}
	if err := store.OfflineRetiredExecutionNode(ctx, registration.ID, registration.IncarnationID); err != nil {
		t.Fatal(err)
	}
	if err := store.OfflineRetiredExecutionNode(ctx, registration.ID, registration.IncarnationID); err != nil {
		t.Fatalf("repeated offline action was not idempotent: %v", err)
	}
	liveRegistration := integrationRegistration(t, "node_operator_live")
	liveRegistration.Pool = registration.Pool
	if err := store.RegisterNode(ctx, liveRegistration); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE execution_nodes SET registered_at = now() - interval '1 hour' WHERE id = $1`, liveRegistration.ID); err != nil {
		t.Fatal(err)
	}
	newestLiveRegistration := integrationRegistration(t, "node_operator_live_newest")
	newestLiveRegistration.Pool = registration.Pool
	if err := store.RegisterNode(ctx, newestLiveRegistration); err != nil {
		t.Fatal(err)
	}
	// Offline history is excluded from the operational inventory unless the
	// caller pins the exact recovery target. Live nodes are newest-first.
	inventory, err = store.ListExecutionNodes(ctx, registration.Pool, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Items) != 2 || inventory.Items[0].NodeID != newestLiveRegistration.ID ||
		inventory.Items[1].NodeID != liveRegistration.ID || inventory.Items[0].State == "offline" ||
		inventory.Items[0].RegisteredAt.IsZero() {
		t.Fatalf("bounded inventory did not prioritize live node: %+v", inventory.Items)
	}
	if inventory.Truncated {
		t.Fatal("irrelevant offline history made operational inventory incomplete")
	}
	if _, err := store.db.ExecContext(ctx, `
		UPDATE execution_nodes SET termination_requested_at = now() - interval '3 hours'
		WHERE id = $1`, registration.ID); err != nil {
		t.Fatal(err)
	}
	inventory, err = store.ListExecutionNodes(ctx, registration.Pool, MaxNodeInventoryRows, []capacity.NodeInventoryTarget{{
		NodeID: registration.ID, IncarnationID: registration.IncarnationID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Items) != 3 || inventory.Items[0].NodeID != newestLiveRegistration.ID ||
		inventory.Items[1].NodeID != liveRegistration.ID || inventory.Items[2].NodeID != registration.ID {
		t.Fatalf("durable retirement tombstone was lost from recovery inventory: %+v", inventory.Items)
	}
	if err := store.RegisterNode(ctx, newIncarnation); !errors.Is(err, ErrConflict) {
		t.Fatalf("offline retirement tombstone accepted a new incarnation: %v", err)
	}
	if err := store.RetireExecutionNode(ctx, registration.ID, "ninc_stale"); !errors.Is(err, ErrStaleIncarnation) {
		t.Fatalf("stale retirement error = %v", err)
	}

	activeNode := integrationRegistration(t, "node_operator_active")
	if err := store.RegisterNode(ctx, activeNode); err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession(ctx, "ses_operator_active", "operator-active-session", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_operator_active", session.ID, "operator-active-request", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RetireExecutionNode(ctx, activeNode.ID, activeNode.IncarnationID); err != nil {
		t.Fatal(err)
	}
	if err := store.OfflineRetiredExecutionNode(ctx, activeNode.ID, activeNode.IncarnationID); !errors.Is(err, ErrConflict) {
		t.Fatalf("active retired node was offlined: %v", err)
	}
}

func TestProviderTerminationFenceSerializesWithRegistrationPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	before := integrationRegistration(t, "node_provider_fence_before")
	before.Pool = "pool-provider-fence"
	if err := store.FenceExecutionNodeTermination(ctx, before.ID, "", before.Pool, "i-11111111111111111"); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, before); !errors.Is(err, ErrConflict) {
		t.Fatalf("registration after fence error = %v", err)
	}
	if err := store.AuthorizeNodeEnrollment(ctx, before.ID, before.IncarnationID, before.Pool, "Terminating:Wait"); !errors.Is(err, ErrConflict) {
		t.Fatalf("unregistered terminating instance received renewal authorization: %v", err)
	}

	live := integrationRegistration(t, "node_provider_fence_live")
	live.Pool = before.Pool
	if err := store.RegisterNode(ctx, live); err != nil {
		t.Fatal(err)
	}
	if err := store.FenceExecutionNodeTermination(ctx, live.ID, "", live.Pool, "i-22222222222222222"); err != nil {
		t.Fatal(err)
	}
	var state, fencedIncarnation string
	if err := store.db.QueryRowContext(ctx, `
		SELECT n.state, f.incarnation_id
		FROM execution_nodes n JOIN node_retirement_fences f ON f.node_id = n.id
		WHERE n.id = $1`, live.ID).Scan(&state, &fencedIncarnation); err != nil {
		t.Fatal(err)
	}
	if state != "draining" || fencedIncarnation != live.IncarnationID {
		t.Fatalf("state/fence = %q/%q", state, fencedIncarnation)
	}
	if err := store.AuthorizeNodeEnrollment(ctx, live.ID, live.IncarnationID, live.Pool, "Terminating:Wait"); err != nil {
		t.Fatalf("exact draining incarnation renewal rejected: %v", err)
	}
	if err := store.AuthorizeNodeEnrollment(ctx, live.ID, live.IncarnationID, live.Pool, "InService"); !errors.Is(err, ErrConflict) {
		t.Fatalf("fenced InService enrollment authorization = %v", err)
	}

	for index := 0; index < 16; index++ {
		registration := integrationRegistration(t, fmt.Sprintf("node_provider_race_%d", index))
		registration.Pool = before.Pool
		instanceID := fmt.Sprintf("i-%017x", index+100)
		start := make(chan struct{})
		results := make(chan error, 2)
		go func() { <-start; results <- store.RegisterNode(ctx, registration) }()
		go func() {
			<-start
			results <- store.FenceExecutionNodeTermination(ctx, registration.ID, "", registration.Pool, instanceID)
		}()
		close(start)
		first, second := <-results, <-results
		if first != nil && !errors.Is(first, ErrConflict) {
			t.Fatalf("race result one: %v", first)
		}
		if second != nil && !errors.Is(second, ErrConflict) {
			t.Fatalf("race result two: %v", second)
		}

		var gotState sql.NullString
		var gotIncarnation sql.NullString
		err := store.db.QueryRowContext(ctx, `
			SELECT n.state, f.incarnation_id
			FROM node_retirement_fences f LEFT JOIN execution_nodes n ON n.id = f.node_id
			WHERE f.node_id = $1`, registration.ID).Scan(&gotState, &gotIncarnation)
		if errors.Is(err, sql.ErrNoRows) {
			t.Fatal("race lost durable fence")
		}
		if err != nil {
			t.Fatal(err)
		}
		if gotState.Valid && (gotState.String != "draining" || !gotIncarnation.Valid || gotIncarnation.String != registration.IncarnationID) {
			t.Fatalf("unsafe race outcome state=%v incarnation=%v", gotState, gotIncarnation)
		}
	}
}

func TestOperationalNodeInventoryPinsOnlyExactOfflineRecoveryTargetPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	live := integrationRegistration(t, "node_inventory_live")
	live.Pool = "pool-inventory-history"
	if err := store.RegisterNode(ctx, live); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
		INSERT INTO execution_nodes(
			id, incarnation_id, pool, architecture, execution_profile, state,
			capacity, active_attempt_id, last_heartbeat_at, registered_at,
			drain_requested_at, drained_at, termination_requested_at
		)
		SELECT
			'node_inventory_history_' || series,
			'ninc_inventory_history_' || series,
			pool, architecture, execution_profile, 'offline', capacity, NULL,
			now() - interval '2 days', now() - interval '2 days',
			now() - interval '2 days', now() - interval '2 days', now() - interval '2 days'
		FROM execution_nodes CROSS JOIN generate_series(1, 501) AS series
		WHERE id = $1`, live.ID); err != nil {
		t.Fatal(err)
	}

	inventory, err := store.ListExecutionNodes(ctx, live.Pool, MaxNodeInventoryRows, nil)
	if err != nil {
		t.Fatal(err)
	}
	if inventory.Truncated || len(inventory.Items) != 1 || inventory.Items[0].NodeID != live.ID {
		t.Fatalf("operational inventory was poisoned by history: %+v", inventory)
	}

	targets := []capacity.NodeInventoryTarget{
		{NodeID: "node_inventory_history_500", IncarnationID: "ninc_inventory_history_500"},
		{NodeID: "node_inventory_history_501", IncarnationID: "ninc_inventory_history_501"},
	}
	inventory, err = store.ListExecutionNodes(ctx, live.Pool, MaxNodeInventoryRows, targets)
	if err != nil {
		t.Fatal(err)
	}
	if inventory.Truncated || len(inventory.Items) != 3 || inventory.Items[0].NodeID != live.ID {
		t.Fatalf("concurrent recovery target inventory = %+v", inventory)
	}
	for index, target := range targets {
		item := inventory.Items[index+1]
		if item.NodeID != target.NodeID || item.IncarnationID != target.IncarnationID ||
			item.State != "offline" || item.TerminationRequestedAt == nil {
			t.Fatalf("recovery target %d = %+v", index, item)
		}
	}
}

func TestTruncatedOperationalInventoryStillIncludesLifecycleTargetsPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	seed := integrationRegistration(t, "node_inventory_overflow_seed")
	seed.Pool = "pool-inventory-overflow"
	if err := store.RegisterNode(ctx, seed); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
		INSERT INTO execution_nodes(
			id, incarnation_id, pool, architecture, execution_profile, state,
			capacity, active_attempt_id, last_heartbeat_at, registered_at
		)
		SELECT
			'node_inventory_overflow_' || series,
			'ninc_inventory_overflow_' || series,
			pool, architecture, execution_profile, 'draining', capacity, NULL,
			now() - (series || ' seconds')::interval,
			now() - (series || ' seconds')::interval
		FROM execution_nodes CROSS JOIN generate_series(1, 501) AS series
		WHERE id = $1`, seed.ID); err != nil {
		t.Fatal(err)
	}
	targets := []capacity.NodeInventoryTarget{
		{NodeID: "node_inventory_overflow_500", IncarnationID: "ninc_inventory_overflow_500"},
		{NodeID: "node_inventory_overflow_501"},
	}
	inventory, err := store.ListExecutionNodes(ctx, seed.Pool, MaxNodeInventoryRows, targets)
	if err != nil {
		t.Fatal(err)
	}
	if !inventory.Truncated || len(inventory.Items) != MaxNodeInventoryRows+2 {
		t.Fatalf("truncated targeted inventory size = %+v", inventory)
	}
	seen := make(map[string]capacity.NodeInventoryItem)
	for _, item := range inventory.Items {
		seen[item.NodeID] = item
	}
	for _, target := range targets {
		item, ok := seen[target.NodeID]
		if !ok || (target.IncarnationID != "" && item.IncarnationID != target.IncarnationID) {
			t.Fatalf("target %q missing from truncated inventory", target.NodeID)
		}
	}
}

func TestRetireOfflineUntombstonedNodePreservesOfflinePostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	registration := integrationRegistration(t, "node_offline_retire_recovery")
	registration.Pool = "pool-offline-retire-recovery"
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
		UPDATE execution_nodes
		SET state = 'offline', drain_requested_at = NULL, drained_at = now(), termination_requested_at = NULL
		WHERE id = $1 AND incarnation_id = $2`, registration.ID, registration.IncarnationID); err != nil {
		t.Fatal(err)
	}
	if err := store.RetireExecutionNode(ctx, registration.ID, registration.IncarnationID); err != nil {
		t.Fatal(err)
	}

	var state string
	var drainRequestedAt, terminationRequestedAt sql.NullTime
	if err := store.db.QueryRowContext(ctx, `
		SELECT state, drain_requested_at, termination_requested_at
		FROM execution_nodes WHERE id = $1 AND incarnation_id = $2`,
		registration.ID, registration.IncarnationID,
	).Scan(&state, &drainRequestedAt, &terminationRequestedAt); err != nil {
		t.Fatal(err)
	}
	if state != "offline" || !drainRequestedAt.Valid || !terminationRequestedAt.Valid {
		t.Fatalf("recovered retirement state=%q drain=%v termination=%v", state, drainRequestedAt, terminationRequestedAt)
	}
	inventory, err := store.ListExecutionNodes(ctx, registration.Pool, MaxNodeInventoryRows, []capacity.NodeInventoryTarget{{
		NodeID: registration.ID, IncarnationID: registration.IncarnationID,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.Items) != 1 || inventory.Items[0].State != "offline" || inventory.Items[0].TerminationRequestedAt == nil {
		t.Fatalf("recovered offline retirement inventory = %+v", inventory)
	}
}

func TestPortableCheckpointMigrationRetiresAmbiguousLegacyRowsPostgres(t *testing.T) {
	store := openIsolatedIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := store.db.ExecContext(ctx, `
		CREATE TABLE schema_migrations (
			version text PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"0001_initial.sql", "0002_command_idempotency.sql", "0003_native_event_channels.sql",
		"0004_preserve_native_event_json.sql", "0005_agent_session_model_binding.sql",
	} {
		contents, err := migrations.Files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, string(contents)); err != nil {
			t.Fatalf("apply legacy migration %s: %v", name, err)
		}
		if _, err := store.db.ExecContext(ctx, `INSERT INTO schema_migrations(version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.ExecContext(ctx, `
		INSERT INTO execution_nodes(id, pool, architecture, state, capacity, last_heartbeat_at)
		VALUES ('node_legacy_ready', 'local', 'arm64', 'ready', '{"max_microvms":1}', now()),
		       ('node_legacy_busy', 'local', 'arm64', 'ready', '{"max_microvms":1}', now());
		INSERT INTO agent_sessions(id, create_token, harness, state)
		VALUES ('ses_legacy_a', 'legacy-a', 'raw-process', 'active'),
		       ('ses_legacy_b', 'legacy-b', 'raw-process', 'active'),
		       ('ses_legacy_dangling', 'legacy-dangling', 'raw-process', 'active');
		INSERT INTO execution_attempts(
			id, session_id, generation, state, supervisor_version, guest_protocol_version
		) VALUES
			('att_legacy_a', 'ses_legacy_a', 1, 'stopped', 'legacy', 'legacy'),
			('att_legacy_b', 'ses_legacy_b', 1, 'running', 'legacy', 'legacy');
		INSERT INTO requests(id, session_id, client_token, state, native_input, attempt_id)
		VALUES ('req_legacy_busy', 'ses_legacy_b', 'legacy-busy-request', 'running', '{}', 'att_legacy_b');
		UPDATE agent_sessions SET active_attempt_id = 'att_legacy_b' WHERE id = 'ses_legacy_b';
		INSERT INTO checkpoints(
			id, session_id, attempt_id, generation, state,
			workspace_manifest_key, session_manifest_key, created_at
		) VALUES
			('chk_legacy_old_duplicate', 'ses_legacy_b', 'att_legacy_a', 2, 'committed', 'old-a', 'old-a', now() - interval '2 minutes'),
			('chk_legacy_retained', 'ses_legacy_a', 'att_legacy_a', 1, 'committed', 'new-a', 'new-a', now() - interval '1 minute'),
			('chk_legacy_mismatch', 'ses_legacy_a', 'att_legacy_b', 2, 'uploading', 'old-b', 'old-b', now());
		UPDATE execution_nodes SET state = 'busy', active_attempt_id = 'att_legacy_b'
		WHERE id = 'node_legacy_busy';
		UPDATE agent_sessions SET latest_checkpoint_id = CASE id
			WHEN 'ses_legacy_a' THEN 'chk_legacy_retained'
			WHEN 'ses_legacy_b' THEN 'chk_legacy_old_duplicate'
			ELSE 'chk_does_not_exist' END;
	`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate ambiguous legacy checkpoints: %v", err)
	}
	var retained, mismatched, duplicates, advertised, schedulableLegacy, activeLegacy int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM checkpoints`).Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `
		SELECT count(*) FROM checkpoints c JOIN execution_attempts a ON a.id = c.attempt_id
		WHERE c.session_id <> a.session_id OR c.generation <> a.generation OR c.state <> 'failed'
	`).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `
		SELECT count(*) FROM (SELECT attempt_id FROM checkpoints GROUP BY attempt_id HAVING count(*) > 1) d
	`).Scan(&duplicates); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `
		SELECT count(*) FROM agent_sessions WHERE latest_checkpoint_id IS NOT NULL
	`).Scan(&advertised); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM execution_nodes WHERE id = 'node_legacy_ready' AND state <> 'offline'`).Scan(&schedulableLegacy); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM execution_nodes WHERE id = 'node_legacy_busy' AND state = 'busy' AND active_attempt_id = 'att_legacy_b'`).Scan(&activeLegacy); err != nil {
		t.Fatal(err)
	}
	if retained != 2 || mismatched != 0 || duplicates != 0 || advertised != 0 || schedulableLegacy != 0 || activeLegacy != 1 {
		t.Fatalf("legacy migration retained=%d mismatched=%d duplicates=%d advertised=%d schedulable_nodes=%d active_nodes=%d", retained, mismatched, duplicates, advertised, schedulableLegacy, activeLegacy)
	}
}

func TestCreateSessionConcurrentIdempotencyPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	binding := &domain.ModelBinding{
		RouteID: "claude-local", Revision: "sha256:test", Protocol: "anthropic-messages",
		DefaultModel: "sonnet", AllowedModels: []string{"sonnet"},
	}
	const workers = 16
	start := make(chan struct{})
	results := make(chan struct {
		session domain.AgentSession
		err     error
	}, workers)
	var group sync.WaitGroup
	for index := 0; index < workers; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			<-start
			session, err := store.CreateSession(ctx, fmt.Sprintf("ses_concurrent_%02d", index), "concurrent-create-token", "claude-code", binding)
			results <- struct {
				session domain.AgentSession
				err     error
			}{session, err}
		}(index)
	}
	close(start)
	group.Wait()
	close(results)

	winningID := ""
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent CreateSession returned error: %v", result.err)
		}
		if winningID == "" {
			winningID = result.session.ID
		}
		if result.session.ID != winningID {
			t.Fatalf("idempotent creates returned %q and %q", winningID, result.session.ID)
		}
	}

	different := *binding
	different.Revision = "sha256:different"
	if _, err := store.CreateSession(ctx, "ses_conflict", "concurrent-create-token", "claude-code", &different); !errors.Is(err, ErrConflict) {
		t.Fatalf("different binding error = %v, want ErrConflict", err)
	}

	pooled, err := store.CreateSessionInPool(ctx, "ses_pool", "pool-create-token", "raw-process", "aws-default", nil)
	if err != nil {
		t.Fatal(err)
	}
	if pooled.ExecutionPool != "aws-default" {
		t.Fatalf("execution pool = %q, want aws-default", pooled.ExecutionPool)
	}
	if _, err := store.CreateSessionInPool(ctx, "ses_pool_conflict", "pool-create-token", "raw-process", "other-pool", nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("different execution pool error = %v, want ErrConflict", err)
	}
}

func TestScheduleOneSkipsAndReportsLegacyNullBindingPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	legacy, err := store.CreateSession(ctx, "ses_legacy", "legacy-token", "claude-code", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_legacy", legacy.ID, "legacy-request-token", []byte(`{"message":"legacy"}`)); err != nil {
		t.Fatal(err)
	}
	raw, err := store.CreateSession(ctx, "ses_raw", "raw-token", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_raw", raw.ID, "raw-request-token", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, integrationRegistration(t, "node_test")); err != nil {
		t.Fatal(err)
	}

	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatalf("valid raw request was blocked by legacy session: %v", err)
	}
	if err := store.ScheduleOne(ctx); !errors.Is(err, ErrLegacyModelBinding) {
		t.Fatalf("legacy scheduling error = %v, want ErrLegacyModelBinding", err)
	}
	legacyRequest, err := store.GetRequest(ctx, legacy.ID, "req_legacy")
	if err != nil {
		t.Fatal(err)
	}
	if legacyRequest.AttemptID != "" || legacyRequest.State != domain.RequestAccepted {
		t.Fatalf("legacy request was mutated: %#v", legacyRequest)
	}
}

func TestCompatibleMultiNodePlacementAndIncarnationDrainFencesPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	session, err := store.CreateSession(ctx, "ses_multi_node", "multi-node-session", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	profile := integrationProfile(t, "arm64")
	profileJSON, _ := json.Marshal(profile)
	if _, err := store.db.ExecContext(ctx, `UPDATE agent_sessions SET execution_profile = $2 WHERE id = $1`, session.ID, profileJSON); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_multi_node", session.ID, "multi-node-request", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}

	wrongPool := integrationRegistration(t, "node_wrong_pool")
	wrongPool.Pool = "other"
	if err := store.RegisterNode(ctx, wrongPool); err != nil {
		t.Fatal(err)
	}
	wrongProfile := integrationRegistration(t, "node_wrong_profile")
	wrongProfile.ExecutionProfile.HarnessVersions["raw-process"] = "builtin-v2"
	wrongProfile.ExecutionProfile, err = executionprofile.Seal(wrongProfile.ExecutionProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, wrongProfile); err != nil {
		t.Fatal(err)
	}
	draining := integrationRegistration(t, "node_draining")
	if err := store.RegisterNode(ctx, draining); err != nil {
		t.Fatal(err)
	}
	if err := store.DrainNode(ctx, draining.ID, draining.IncarnationID); err != nil {
		t.Fatal(err)
	}
	good := integrationRegistration(t, "node_good")
	if err := store.RegisterNode(ctx, good); err != nil {
		t.Fatal(err)
	}

	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	attemptID := attemptForRequest(t, ctx, store, "req_multi_node")
	var nodeID, incarnationID string
	var attemptProfile []byte
	if err := store.db.QueryRowContext(ctx, `SELECT node_id, node_incarnation_id, execution_profile FROM execution_attempts WHERE id = $1`, attemptID).Scan(&nodeID, &incarnationID, &attemptProfile); err != nil {
		t.Fatal(err)
	}
	if nodeID != good.ID || incarnationID != good.IncarnationID || !sameJSON(attemptProfile, profileJSON) {
		t.Fatalf("placement node=%s incarnation=%s profile=%s", nodeID, incarnationID, attemptProfile)
	}
	if err := store.HeartbeatNode(ctx, good.ID, "ninc_stale"); !errors.Is(err, ErrStaleIncarnation) {
		t.Fatalf("stale heartbeat error=%v", err)
	}
	replacement := good
	replacement.IncarnationID = "ninc_replacement"
	if err := store.RegisterNode(ctx, replacement); !errors.Is(err, ErrConflict) {
		t.Fatalf("live-incarnation replacement error=%v", err)
	}

	if _, err := store.AppendNativeEvent(ctx, good.ID, good.IncarnationID, attemptID, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.DrainNode(ctx, good.ID, good.IncarnationID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE execution_nodes SET last_heartbeat_at = now() - interval '2 minutes' WHERE id = $1`, good.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileOneStaleNode(ctx, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("stale draining node was not reconciled: %v", err)
	}
	var state string
	var active sql.NullString
	if err := store.db.QueryRowContext(ctx, `SELECT state, active_attempt_id FROM execution_nodes WHERE id = $1`, good.ID).Scan(&state, &active); err != nil {
		t.Fatal(err)
	}
	if state != "offline" || active.Valid {
		t.Fatalf("stale draining node state=%s active=%v", state, active)
	}
	if err := store.RegisterNode(ctx, replacement); err != nil {
		t.Fatalf("new incarnation could not replace offline node: %v", err)
	}
	if err := store.HeartbeatNode(ctx, good.ID, good.IncarnationID); !errors.Is(err, ErrStaleIncarnation) {
		t.Fatalf("old incarnation regained authority: %v", err)
	}
	idleReplacement := replacement
	idleReplacement.IncarnationID = "ninc_idle_replacement"
	if err := store.RegisterNode(ctx, idleReplacement); err != nil {
		t.Fatalf("idle incarnation could not be replaced immediately: %v", err)
	}
	if err := store.HeartbeatNode(ctx, good.ID, replacement.IncarnationID); !errors.Is(err, ErrStaleIncarnation) {
		t.Fatalf("replaced idle incarnation retained authority: %v", err)
	}
}

func TestScheduleOneSkipsUnschedulableHeadRequestPostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	profileA := integrationProfile(t, "arm64")
	profileA.ID = "profile-a"
	profileA.HarnessVersions["raw-process"] = "profile-a-only"
	var err error
	profileA, err = executionprofile.Seal(profileA)
	if err != nil {
		t.Fatal(err)
	}
	profileB := integrationProfile(t, "arm64")
	profileAJSON, _ := json.Marshal(profileA)
	profileBJSON, _ := json.Marshal(profileB)

	oldSession, err := store.CreateSession(ctx, "ses_head_blocked", "head-blocked-session", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	readySession, err := store.CreateSession(ctx, "ses_head_ready", "head-ready-session", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
		UPDATE agent_sessions SET execution_profile = CASE id WHEN $1 THEN $3::jsonb ELSE $4::jsonb END
		WHERE id IN ($1, $2)`, oldSession.ID, readySession.ID, profileAJSON, profileBJSON); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_head_blocked", oldSession.ID, "head-blocked-request", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_head_ready", readySession.ID, "head-ready-request", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE requests SET created_at = now() - interval '1 minute' WHERE id = 'req_head_blocked'`); err != nil {
		t.Fatal(err)
	}

	node := integrationRegistration(t, "node_head_ready")
	if err := store.RegisterNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	blockedRequest, err := store.GetRequest(ctx, oldSession.ID, "req_head_blocked")
	if err != nil {
		t.Fatal(err)
	}
	readyRequest, err := store.GetRequest(ctx, readySession.ID, "req_head_ready")
	if err != nil {
		t.Fatal(err)
	}
	if blockedRequest.AttemptID != "" || readyRequest.AttemptID == "" {
		t.Fatalf("blocked attempt=%q ready attempt=%q", blockedRequest.AttemptID, readyRequest.AttemptID)
	}
}

func TestPortableCheckpointLifecycleAndColdRestorePostgres(t *testing.T) {
	store := openIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	session, err := store.CreateSession(ctx, "ses_checkpoint", "checkpoint-session-token", "raw-process", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateRequest(ctx, "req_checkpoint_1", session.ID, "checkpoint-request-1", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	registration := integrationRegistration(t, "node_checkpoint")
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	attemptOne := attemptForRequest(t, ctx, store, "req_checkpoint_1")
	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptOne, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	terminal := []byte(`{"sequence":2,"event":"run.exited","exit_code":0}`)
	terminalSequence, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptOne, terminal)
	if err != nil {
		t.Fatal(err)
	}
	if terminalSequence <= 0 {
		t.Fatalf("terminal event sequence = %d", terminalSequence)
	}

	request, err := store.GetRequest(ctx, session.ID, "req_checkpoint_1")
	if err != nil {
		t.Fatal(err)
	}
	if request.State != domain.RequestRunning {
		t.Fatalf("request became %s before checkpoint commit", request.State)
	}
	var checkpointID, checkpointState, attemptState, nodeState, sessionActive, nodeActive, startCommandState string
	if err := store.db.QueryRowContext(ctx, `SELECT id, state FROM checkpoints WHERE attempt_id = $1`, attemptOne).Scan(&checkpointID, &checkpointState); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT state FROM execution_attempts WHERE id = $1`, attemptOne).Scan(&attemptState); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT state, active_attempt_id FROM execution_nodes WHERE id = $1`, registration.ID).Scan(&nodeState, &nodeActive); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT active_attempt_id FROM agent_sessions WHERE id = $1`, session.ID).Scan(&sessionActive); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT state FROM node_commands WHERE attempt_id = $1 AND kind = 'attempt.start'`, attemptOne).Scan(&startCommandState); err != nil {
		t.Fatal(err)
	}
	if checkpointState != "uploading" || attemptState != "checkpointing" || nodeState != "busy" ||
		sessionActive != attemptOne || nodeActive != attemptOne || startCommandState != "completed" {
		t.Fatalf("checkpoint fence = checkpoint:%s attempt:%s node:%s session:%s node_attempt:%s start:%s",
			checkpointState, attemptState, nodeState, sessionActive, nodeActive, startCommandState)
	}
	var checkpointCommands int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM node_commands WHERE attempt_id = $1 AND kind = 'checkpoint.create'`, attemptOne).Scan(&checkpointCommands); err != nil {
		t.Fatal(err)
	}
	if checkpointCommands != 1 {
		t.Fatalf("checkpoint commands = %d, want 1", checkpointCommands)
	}
	if duplicateSequence, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptOne, terminal); err != nil || duplicateSequence != terminalSequence {
		t.Fatalf("idempotent terminal replay = sequence %d, error %v", duplicateSequence, err)
	}
	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptOne, []byte(`{"sequence":2,"event":"run.exited","exit_code":7}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("different terminal replay error = %v, want ErrConflict", err)
	}
	if err := store.QueueControl(ctx, session.ID, "req_checkpoint_1", "late-control", "attempt.stop", []byte(`{}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("control during checkpointing error = %v, want ErrConflict", err)
	}

	commit := CheckpointCommit{
		Generation:               1,
		WorkspaceManifestDigest:  "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		WorkspaceManifestKey:     "workspace/manifests/sha256/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.json",
		WorkspaceObjectDigest:    "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		WorkspaceObjectSizeBytes: 123,
	}
	if err := store.CommitCheckpoint(ctx, registration.ID, registration.IncarnationID, attemptOne, checkpointID, CheckpointCommit{
		Generation: 2, WorkspaceManifestDigest: commit.WorkspaceManifestDigest,
		WorkspaceManifestKey:  commit.WorkspaceManifestKey,
		WorkspaceObjectDigest: commit.WorkspaceObjectDigest, WorkspaceObjectSizeBytes: commit.WorkspaceObjectSizeBytes,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong generation commit error = %v, want ErrConflict", err)
	}
	if err := store.CommitCheckpoint(ctx, registration.ID, registration.IncarnationID, attemptOne, checkpointID, commit); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitCheckpoint(ctx, registration.ID, registration.IncarnationID, attemptOne, checkpointID, commit); err != nil {
		t.Fatalf("exact commit replay: %v", err)
	}
	differentCommit := commit
	differentCommit.WorkspaceObjectDigest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	if err := store.CommitCheckpoint(ctx, registration.ID, registration.IncarnationID, attemptOne, checkpointID, differentCommit); !errors.Is(err, ErrConflict) {
		t.Fatalf("different commit replay error = %v, want ErrConflict", err)
	}
	request, err = store.GetRequest(ctx, session.ID, "req_checkpoint_1")
	if err != nil {
		t.Fatal(err)
	}
	session, err = store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if request.State != domain.RequestCompleted || session.LatestCheckpointID != checkpointID || session.ActiveAttemptID != "" {
		t.Fatalf("committed result request=%s latest=%s active=%s", request.State, session.LatestCheckpointID, session.ActiveAttemptID)
	}
	var lifecycleKinds []string
	rows, err := store.db.QueryContext(ctx, `SELECT kind FROM lifecycle_events WHERE attempt_id = $1 ORDER BY sequence`, attemptOne)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		lifecycleKinds = append(lifecycleKinds, kind)
	}
	rows.Close()
	if len(lifecycleKinds) < 2 || lifecycleKinds[len(lifecycleKinds)-2] != "checkpoint.committed" || lifecycleKinds[len(lifecycleKinds)-1] != "attempt.stopped" {
		t.Fatalf("terminal lifecycle ordering = %v", lifecycleKinds)
	}
	stream, err := store.ListSessionStreamEvents(ctx, session.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var streamKinds []string
	for _, record := range stream {
		var envelope struct {
			Event string `json:"event"`
		}
		if json.Unmarshal(record.Payload, &envelope) == nil && envelope.Event != "" {
			streamKinds = append(streamKinds, envelope.Event)
		}
	}
	positions := map[string]int{"run.exited": -1, "checkpoint.committed": -1, "attempt.stopped": -1}
	for index, kind := range streamKinds {
		if _, tracked := positions[kind]; tracked {
			positions[kind] = index
		}
	}
	if positions["run.exited"] < 0 || positions["checkpoint.committed"] <= positions["run.exited"] || positions["attempt.stopped"] <= positions["checkpoint.committed"] {
		t.Fatalf("public replay stream ordering = %v", streamKinds)
	}

	if _, err := store.CreateRequest(ctx, "req_checkpoint_2", session.ID, "checkpoint-request-2", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	attemptTwo := attemptForRequest(t, ctx, store, "req_checkpoint_2")
	var restoredCheckpoint sql.NullString
	var startPayload []byte
	if err := store.db.QueryRowContext(ctx, `SELECT restored_checkpoint_id FROM execution_attempts WHERE id = $1`, attemptTwo).Scan(&restoredCheckpoint); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT payload FROM node_commands WHERE attempt_id = $1 AND kind = 'attempt.start'`, attemptTwo).Scan(&startPayload); err != nil {
		t.Fatal(err)
	}
	var start struct {
		WorkspaceRestore *domain.WorkspaceRestore `json:"workspace_restore"`
	}
	if err := json.Unmarshal(startPayload, &start); err != nil {
		t.Fatal(err)
	}
	if !restoredCheckpoint.Valid || restoredCheckpoint.String != checkpointID || start.WorkspaceRestore == nil ||
		start.WorkspaceRestore.CheckpointID != checkpointID || start.WorkspaceRestore.ManifestDigest != commit.WorkspaceManifestDigest ||
		start.WorkspaceRestore.ManifestKey != commit.WorkspaceManifestKey {
		t.Fatalf("cold restore attempt=%s payload=%#v", restoredCheckpoint.String, start.WorkspaceRestore)
	}

	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptTwo, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptTwo, []byte(`{"sequence":2,"event":"run.exited","exit_code":0}`)); err != nil {
		t.Fatal(err)
	}
	var failedCheckpointID string
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM checkpoints WHERE attempt_id = $1`, attemptTwo).Scan(&failedCheckpointID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE execution_nodes SET last_heartbeat_at = now() - interval '1 minute' WHERE id = $1`, registration.ID); err != nil {
		t.Fatal(err)
	}
	incompatible := registration
	incompatible.IncarnationID = "ninc_node_checkpoint_incompatible"
	incompatible.ExecutionProfile.HarnessVersions = map[string]string{
		"raw-process": "builtin-v2", "pi": "test", "claude-code": "test",
	}
	incompatible.ExecutionProfile, err = executionprofile.Seal(incompatible.ExecutionProfile)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, incompatible); !errors.Is(err, ErrConflict) {
		t.Fatalf("incompatible checkpoint owner replacement = %v, want conflict", err)
	}
	restartedCheckpointOwner := registration
	restartedCheckpointOwner.IncarnationID = "ninc_node_checkpoint_compatible"
	if err := store.RegisterNode(ctx, restartedCheckpointOwner); err != nil {
		t.Fatalf("compatible checkpoint owner replacement: %v", err)
	}
	registration = restartedCheckpointOwner
	// A node-agent restart after the VM has stopped must keep the checkpoint
	// fence so its durable upload command can be redelivered.
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	var failedCommandID int64
	if err := store.db.QueryRowContext(ctx, `
		SELECT id FROM node_commands
		WHERE attempt_id = $1 AND kind = 'checkpoint.create'`, attemptTwo).Scan(&failedCommandID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
		UPDATE node_commands SET payload = '{"future_wire_shape":true}'::jsonb WHERE id = $1`, failedCommandID); err != nil {
		t.Fatal(err)
	}
	// An older node that does not understand checkpoint.create reports a
	// generic failed command ACK. That ACK must atomically release the durable
	// checkpoint fence instead of stranding the session in checkpointing.
	if err := store.AckCommand(ctx, registration.ID, registration.IncarnationID, failedCommandID, "unsupported command"); err != nil {
		t.Fatal(err)
	}
	if err := store.AckCommand(ctx, registration.ID, registration.IncarnationID, failedCommandID, "unsupported command"); err != nil {
		t.Fatalf("exact failed command replay: %v", err)
	}
	if err := store.FailCheckpoint(ctx, registration.ID, registration.IncarnationID, attemptTwo, failedCheckpointID, CheckpointFailure{Generation: 2, FailureCode: "different"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("different failure replay error = %v, want ErrConflict", err)
	}
	session, err = store.GetSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	request, err = store.GetRequest(ctx, session.ID, "req_checkpoint_2")
	if err != nil {
		t.Fatal(err)
	}
	if session.LatestCheckpointID != checkpointID || request.State != domain.RequestFailed {
		t.Fatalf("failed upload advanced restore point: latest=%s request=%s", session.LatestCheckpointID, request.State)
	}

	if _, err := store.CreateRequest(ctx, "req_checkpoint_3", session.ID, "checkpoint-request-3", []byte(`{"argv":["true"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	attemptThree := attemptForRequest(t, ctx, store, "req_checkpoint_3")
	if _, err := store.AppendNativeEvent(ctx, registration.ID, registration.IncarnationID, attemptThree, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	request, err = store.GetRequest(ctx, session.ID, "req_checkpoint_3")
	if err != nil {
		t.Fatal(err)
	}
	if request.State != domain.RequestRunning {
		t.Fatalf("same-incarnation registration changed live request to %s", request.State)
	}
	restartedRegistration := registration
	restartedRegistration.IncarnationID = "ninc_node_checkpoint_restarted"
	if err := store.RegisterNode(ctx, restartedRegistration); !errors.Is(err, ErrConflict) {
		t.Fatalf("fresh live incarnation was replaced: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE execution_nodes SET last_heartbeat_at = now() - interval '1 minute' WHERE id = $1`, registration.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, restartedRegistration); err != nil {
		t.Fatal(err)
	}
	registration = restartedRegistration
	request, err = store.GetRequest(ctx, session.ID, "req_checkpoint_3")
	if err != nil {
		t.Fatal(err)
	}
	if request.State != domain.RequestFailed {
		t.Fatalf("running request survived a fenced stale-incarnation replacement: %s", request.State)
	}
	var restartedAttemptState string
	if err := store.db.QueryRowContext(ctx, `SELECT state FROM execution_attempts WHERE id = $1`, attemptThree).Scan(&restartedAttemptState); err != nil {
		t.Fatal(err)
	}
	if restartedAttemptState != "lost" {
		t.Fatalf("attempt after node-agent restart = %s, want lost", restartedAttemptState)
	}

	if _, err := store.db.ExecContext(ctx, `
		UPDATE execution_nodes SET state = 'offline', active_attempt_id = NULL WHERE id = $1`, registration.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.HeartbeatNode(ctx, registration.ID, registration.IncarnationID); !errors.Is(err, ErrConflict) {
		t.Fatalf("offline heartbeat error = %v, want ErrConflict", err)
	}
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	var rejoinedNodeState string
	if err := store.db.QueryRowContext(ctx, `SELECT state FROM execution_nodes WHERE id = $1`, registration.ID).Scan(&rejoinedNodeState); err != nil {
		t.Fatal(err)
	}
	if rejoinedNodeState != "ready" {
		t.Fatalf("re-registered node state = %s, want ready", rejoinedNodeState)
	}
}

func attemptForRequest(t *testing.T, ctx context.Context, store *Store, requestID string) string {
	t.Helper()
	var attemptID string
	if err := store.db.QueryRowContext(ctx, `SELECT attempt_id FROM requests WHERE id = $1`, requestID).Scan(&attemptID); err != nil {
		t.Fatal(err)
	}
	return attemptID
}

func openIntegrationStore(t *testing.T) *Store {
	store := openIsolatedIntegrationStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate integration schema: %v", err)
	}
	return store
}

func openIsolatedIntegrationStore(t *testing.T) *Store {
	t.Helper()
	databaseURL := os.Getenv(integrationDatabaseEnv)
	if databaseURL == "" {
		t.Skipf("set %s to run PostgreSQL integration tests", integrationDatabaseEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	admin, err := sql.Open("pgx", databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	schema := fmt.Sprintf("ampule_test_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatalf("create integration schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = admin.ExecContext(cleanupCtx, `DROP SCHEMA `+schema+` CASCADE`)
	})

	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	store, err := Open(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
