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
	"github.com/ampule-project/ampule/internal/domain"
)

const integrationDatabaseEnv = "AMPULE_TEST_DATABASE_URL"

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
		INSERT INTO agent_sessions(id, create_token, harness, state)
		VALUES ('ses_legacy_a', 'legacy-a', 'raw-process', 'active'),
		       ('ses_legacy_b', 'legacy-b', 'raw-process', 'active'),
		       ('ses_legacy_dangling', 'legacy-dangling', 'raw-process', 'active');
		INSERT INTO execution_attempts(
			id, session_id, generation, state, supervisor_version, guest_protocol_version
		) VALUES
			('att_legacy_a', 'ses_legacy_a', 1, 'stopped', 'legacy', 'legacy'),
			('att_legacy_b', 'ses_legacy_b', 1, 'stopped', 'legacy', 'legacy');
		INSERT INTO checkpoints(
			id, session_id, attempt_id, generation, state,
			workspace_manifest_key, session_manifest_key, created_at
		) VALUES
			('chk_legacy_old_duplicate', 'ses_legacy_b', 'att_legacy_a', 2, 'committed', 'old-a', 'old-a', now() - interval '2 minutes'),
			('chk_legacy_retained', 'ses_legacy_a', 'att_legacy_a', 1, 'committed', 'new-a', 'new-a', now() - interval '1 minute'),
			('chk_legacy_mismatch', 'ses_legacy_a', 'att_legacy_b', 2, 'uploading', 'old-b', 'old-b', now());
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
	var retained, mismatched, duplicates, advertised int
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
	if retained != 2 || mismatched != 0 || duplicates != 0 || advertised != 0 {
		t.Fatalf("legacy migration retained=%d mismatched=%d duplicates=%d advertised=%d", retained, mismatched, duplicates, advertised)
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
	if err := store.RegisterNode(ctx, NodeRegistration{
		ID: "node_test", Pool: "local", Architecture: "arm64", Capacity: []byte(`{"max_microvms":1}`),
	}); err != nil {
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
	registration := NodeRegistration{
		ID: "node_checkpoint", Pool: "local", Architecture: "arm64", Capacity: []byte(`{"max_microvms":1}`),
	}
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	if err := store.ScheduleOne(ctx); err != nil {
		t.Fatal(err)
	}
	attemptOne := attemptForRequest(t, ctx, store, "req_checkpoint_1")
	if _, err := store.AppendNativeEvent(ctx, registration.ID, attemptOne, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	terminal := []byte(`{"sequence":2,"event":"run.exited","exit_code":0}`)
	terminalSequence, err := store.AppendNativeEvent(ctx, registration.ID, attemptOne, terminal)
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
	if duplicateSequence, err := store.AppendNativeEvent(ctx, registration.ID, attemptOne, terminal); err != nil || duplicateSequence != terminalSequence {
		t.Fatalf("idempotent terminal replay = sequence %d, error %v", duplicateSequence, err)
	}
	if _, err := store.AppendNativeEvent(ctx, registration.ID, attemptOne, []byte(`{"sequence":2,"event":"run.exited","exit_code":7}`)); !errors.Is(err, ErrConflict) {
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
	if err := store.CommitCheckpoint(ctx, registration.ID, attemptOne, checkpointID, CheckpointCommit{
		Generation: 2, WorkspaceManifestDigest: commit.WorkspaceManifestDigest,
		WorkspaceManifestKey:  commit.WorkspaceManifestKey,
		WorkspaceObjectDigest: commit.WorkspaceObjectDigest, WorkspaceObjectSizeBytes: commit.WorkspaceObjectSizeBytes,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong generation commit error = %v, want ErrConflict", err)
	}
	if err := store.CommitCheckpoint(ctx, registration.ID, attemptOne, checkpointID, commit); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitCheckpoint(ctx, registration.ID, attemptOne, checkpointID, commit); err != nil {
		t.Fatalf("exact commit replay: %v", err)
	}
	differentCommit := commit
	differentCommit.WorkspaceObjectDigest = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	if err := store.CommitCheckpoint(ctx, registration.ID, attemptOne, checkpointID, differentCommit); !errors.Is(err, ErrConflict) {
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

	if _, err := store.AppendNativeEvent(ctx, registration.ID, attemptTwo, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendNativeEvent(ctx, registration.ID, attemptTwo, []byte(`{"sequence":2,"event":"run.exited","exit_code":0}`)); err != nil {
		t.Fatal(err)
	}
	var failedCheckpointID string
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM checkpoints WHERE attempt_id = $1`, attemptTwo).Scan(&failedCheckpointID); err != nil {
		t.Fatal(err)
	}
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
	if err := store.AckCommand(ctx, registration.ID, failedCommandID, "unsupported command"); err != nil {
		t.Fatal(err)
	}
	if err := store.AckCommand(ctx, registration.ID, failedCommandID, "unsupported command"); err != nil {
		t.Fatalf("exact failed command replay: %v", err)
	}
	if err := store.FailCheckpoint(ctx, registration.ID, attemptTwo, failedCheckpointID, CheckpointFailure{Generation: 2, FailureCode: "different"}); !errors.Is(err, ErrConflict) {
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
	if _, err := store.AppendNativeEvent(ctx, registration.ID, attemptThree, []byte(`{"sequence":1,"event":"run.started"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisterNode(ctx, registration); err != nil {
		t.Fatal(err)
	}
	request, err = store.GetRequest(ctx, session.ID, "req_checkpoint_3")
	if err != nil {
		t.Fatal(err)
	}
	if request.State != domain.RequestFailed {
		t.Fatalf("running request survived node-agent restart: %s", request.State)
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
	if err := store.HeartbeatNode(ctx, registration.ID); !errors.Is(err, ErrConflict) {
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
