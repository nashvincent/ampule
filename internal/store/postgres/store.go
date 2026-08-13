package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"sort"
	"time"

	"github.com/ampule-project/ampule/db/migrations"
	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/identity"
	_ "github.com/jackc/pgx/v5/stdlib"
)

var (
	ErrNotFound           = errors.New("not found")
	ErrConflict           = errors.New("conflict")
	ErrNoWork             = errors.New("no schedulable work")
	ErrLegacyModelBinding = errors.New("legacy session is missing model binding")
)

type Store struct {
	db *sql.DB
}

type NodeRegistration struct {
	ID           string          `json:"node_id"`
	Pool         string          `json:"pool"`
	Architecture string          `json:"architecture"`
	Capacity     json.RawMessage `json:"capacity"`
}

type Command struct {
	ID        int64           `json:"id"`
	NodeID    string          `json:"node_id"`
	AttemptID string          `json:"attempt_id,omitempty"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
}

type NativeEvent struct {
	Sequence int64           `json:"sequence"`
	Channel  string          `json:"channel"`
	Payload  json.RawMessage `json:"payload"`
}

type guestEvent struct {
	Sequence int64           `json:"sequence"`
	Event    string          `json:"event"`
	ExitCode int             `json:"exit_code"`
	Payload  json.RawMessage `json:"payload"`
}

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL: %w", err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping PostgreSQL: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(788341625998541)`); err != nil {
		return fmt.Errorf("lock migrations: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}
	entries, err := fs.ReadDir(migrations.Files, ".")
	if err != nil {
		return fmt.Errorf("list embedded migrations: %w", err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() || len(entry.Name()) < 5 || entry.Name()[len(entry.Name())-4:] != ".sql" {
			continue
		}
		var applied bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, entry.Name()).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		contents, err := migrations.Files.ReadFile(entry.Name())
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(contents)); err != nil {
			return fmt.Errorf("apply migration %s: %w", entry.Name(), err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version) VALUES ($1)`, entry.Name()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) CreateSession(ctx context.Context, id, token, harness string, binding *domain.ModelBinding) (domain.AgentSession, error) {
	now := time.Now().UTC()
	bindingValue, err := encodeModelBinding(binding)
	if err != nil {
		return domain.AgentSession{}, err
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_sessions(id, create_token, harness, model_binding, state, labels, created_at, updated_at)
		VALUES ($1, $2, $3, $4, 'active', '{}'::jsonb, $5, $5)
		ON CONFLICT (create_token) DO NOTHING`, id, token, harness, bindingValue, now)
	if err != nil {
		return domain.AgentSession{}, fmt.Errorf("insert session: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return domain.AgentSession{}, fmt.Errorf("inspect session insert: %w", err)
	}
	if rows == 1 {
		return s.GetSession(ctx, id)
	}
	existing, err := s.getSessionByCreateToken(ctx, token)
	if err != nil {
		return domain.AgentSession{}, err
	}
	if !sessionCreateMatches(existing, harness, binding) {
		return domain.AgentSession{}, fmt.Errorf("%w: idempotency key was used with another harness or model route", ErrConflict)
	}
	return existing, nil
}

func (s *Store) getSessionByCreateToken(ctx context.Context, token string) (domain.AgentSession, error) {
	var session domain.AgentSession
	var labels, binding []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT id, harness, model_binding, state, COALESCE(active_attempt_id, ''), COALESCE(latest_checkpoint_id, ''), labels, created_at, updated_at
		FROM agent_sessions WHERE create_token = $1`, token).Scan(
		&session.ID, &session.Harness, &binding, &session.State, &session.ActiveAttemptID,
		&session.LatestCheckpointID, &labels, &session.CreatedAt, &session.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AgentSession{}, ErrNotFound
	}
	if err != nil {
		return domain.AgentSession{}, err
	}
	if err := decodeModelBinding(binding, &session.ModelBinding); err != nil {
		return domain.AgentSession{}, err
	}
	if err := json.Unmarshal(labels, &session.Labels); err != nil {
		return domain.AgentSession{}, fmt.Errorf("decode session labels: %w", err)
	}
	return session, nil
}

func sessionCreateMatches(existing domain.AgentSession, harness string, binding *domain.ModelBinding) bool {
	return existing.Harness == harness && reflect.DeepEqual(existing.ModelBinding, binding)
}

func (s *Store) GetSession(ctx context.Context, id string) (domain.AgentSession, error) {
	var session domain.AgentSession
	var labels, binding []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT id, harness, model_binding, state, COALESCE(active_attempt_id, ''), COALESCE(latest_checkpoint_id, ''), labels, created_at, updated_at
		FROM agent_sessions WHERE id = $1`, id).Scan(
		&session.ID, &session.Harness, &binding, &session.State, &session.ActiveAttemptID,
		&session.LatestCheckpointID, &labels, &session.CreatedAt, &session.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AgentSession{}, ErrNotFound
	}
	if err != nil {
		return domain.AgentSession{}, err
	}
	if err := decodeModelBinding(binding, &session.ModelBinding); err != nil {
		return domain.AgentSession{}, err
	}
	if err := json.Unmarshal(labels, &session.Labels); err != nil {
		return domain.AgentSession{}, fmt.Errorf("decode session labels: %w", err)
	}
	return session, nil
}

// BackfillLegacyModelBinding makes pre-model-route sessions schedulable after
// upgrade. It only fills NULL bindings and therefore never changes a decision
// already made for a session.
func (s *Store) BackfillLegacyModelBinding(ctx context.Context, harness string, binding *domain.ModelBinding) error {
	if harness == "raw-process" || binding == nil {
		return fmt.Errorf("legacy model binding requires a model-backed harness and binding")
	}
	encoded, err := encodeModelBinding(binding)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE agent_sessions
		SET model_binding = $2, version = version + 1, updated_at = now()
		WHERE harness = $1 AND model_binding IS NULL`, harness, encoded)
	if err != nil {
		return fmt.Errorf("backfill legacy %s model bindings: %w", harness, err)
	}
	return nil
}

func (s *Store) SetSessionPaused(ctx context.Context, id string, paused bool) (domain.AgentSession, error) {
	target := domain.SessionPaused
	allowed := domain.SessionActive
	if !paused {
		target = domain.SessionActive
		allowed = domain.SessionPaused
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE agent_sessions SET state = $2, version = version + 1, updated_at = now()
		WHERE id = $1 AND state = $3 AND active_attempt_id IS NULL`, id, target, allowed)
	if err != nil {
		return domain.AgentSession{}, err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		session, err := s.GetSession(ctx, id)
		if err != nil {
			return domain.AgentSession{}, err
		}
		if session.State == target && session.ActiveAttemptID == "" {
			return session, nil
		}
		return domain.AgentSession{}, fmt.Errorf("%w: session cannot change state while an attempt is active", ErrConflict)
	}
	return s.GetSession(ctx, id)
}

func (s *Store) CreateRequest(ctx context.Context, id, sessionID, token string, input json.RawMessage) (domain.Request, error) {
	var existing domain.Request
	err := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, client_token, state, native_input, COALESCE(attempt_id, ''), COALESCE(native_stream_key, ''), created_at, updated_at
		FROM requests WHERE session_id = $1 AND client_token = $2`, sessionID, token).Scan(
		&existing.ID, &existing.SessionID, &existing.ClientToken, &existing.State, &existing.NativeInput,
		&existing.AttemptID, &existing.NativeStreamKey, &existing.CreatedAt, &existing.UpdatedAt,
	)
	if err == nil {
		if !sameJSON(existing.NativeInput, input) {
			return domain.Request{}, fmt.Errorf("%w: idempotency key was used with different input", ErrConflict)
		}
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return domain.Request{}, err
	}

	result, err := s.db.ExecContext(ctx, `
		INSERT INTO requests(id, session_id, client_token, state, native_input)
		SELECT $1, id, $3, 'accepted', $4 FROM agent_sessions WHERE id = $2 AND state = 'active'`,
		id, sessionID, token, []byte(input))
	if err != nil {
		return domain.Request{}, fmt.Errorf("insert request: %w", err)
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		if _, err := s.GetSession(ctx, sessionID); err != nil {
			return domain.Request{}, err
		}
		return domain.Request{}, fmt.Errorf("%w: session is not active", ErrConflict)
	}
	return s.GetRequest(ctx, sessionID, id)
}

func (s *Store) GetRequest(ctx context.Context, sessionID, id string) (domain.Request, error) {
	var request domain.Request
	err := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, client_token, state, native_input, COALESCE(attempt_id, ''), COALESCE(native_stream_key, ''), created_at, updated_at
		FROM requests WHERE session_id = $1 AND id = $2`, sessionID, id).Scan(
		&request.ID, &request.SessionID, &request.ClientToken, &request.State, &request.NativeInput,
		&request.AttemptID, &request.NativeStreamKey, &request.CreatedAt, &request.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Request{}, ErrNotFound
	}
	return request, err
}

func (s *Store) ListRequests(ctx context.Context, sessionID string) ([]domain.Request, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, client_token, state, native_input, COALESCE(attempt_id, ''), COALESCE(native_stream_key, ''), created_at, updated_at
		FROM requests WHERE session_id = $1 ORDER BY created_at, id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var requests []domain.Request
	for rows.Next() {
		var request domain.Request
		if err := rows.Scan(
			&request.ID, &request.SessionID, &request.ClientToken, &request.State, &request.NativeInput,
			&request.AttemptID, &request.NativeStreamKey, &request.CreatedAt, &request.UpdatedAt,
		); err != nil {
			return nil, err
		}
		requests = append(requests, request)
	}
	return requests, rows.Err()
}

func (s *Store) RegisterNode(ctx context.Context, registration NodeRegistration) error {
	if registration.ID == "" || registration.Pool == "" || registration.Architecture == "" || !json.Valid(registration.Capacity) {
		return fmt.Errorf("invalid node registration")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO execution_nodes(id, pool, architecture, state, capacity, last_heartbeat_at)
		VALUES ($1, $2, $3, 'ready', $4, now())
		ON CONFLICT (id) DO UPDATE SET
			pool = EXCLUDED.pool,
			architecture = EXCLUDED.architecture,
			capacity = EXCLUDED.capacity,
			state = CASE WHEN execution_nodes.active_attempt_id IS NULL THEN 'ready' ELSE 'busy' END,
			last_heartbeat_at = now(),
			updated_at = now()`, registration.ID, registration.Pool, registration.Architecture, []byte(registration.Capacity))
	return err
}

func (s *Store) HeartbeatNode(ctx context.Context, nodeID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE execution_nodes SET last_heartbeat_at = now(), updated_at = now() WHERE id = $1`, nodeID)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ScheduleOne(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var requestID, sessionID, harness string
	var input, bindingJSON []byte
	err = tx.QueryRowContext(ctx, `
		SELECT r.id, r.session_id, r.native_input, s.harness, s.model_binding
		FROM requests r
		JOIN agent_sessions s ON s.id = r.session_id
		WHERE r.state = 'accepted' AND r.attempt_id IS NULL AND s.state = 'active' AND s.active_attempt_id IS NULL
		  AND (s.harness = 'raw-process' OR s.model_binding IS NOT NULL)
		ORDER BY r.created_at, r.id
		FOR UPDATE OF r, s SKIP LOCKED
		LIMIT 1`).Scan(&requestID, &sessionID, &input, &harness, &bindingJSON)
	if errors.Is(err, sql.ErrNoRows) {
		var legacySessionID, legacyHarness string
		legacyErr := tx.QueryRowContext(ctx, `
			SELECT s.id, s.harness
			FROM requests r
			JOIN agent_sessions s ON s.id = r.session_id
			WHERE r.state = 'accepted' AND r.attempt_id IS NULL AND s.state = 'active'
			  AND s.active_attempt_id IS NULL AND s.harness <> 'raw-process' AND s.model_binding IS NULL
			ORDER BY r.created_at, r.id
			LIMIT 1`).Scan(&legacySessionID, &legacyHarness)
		if legacyErr == nil {
			return fmt.Errorf("%w: session %s uses harness %s", ErrLegacyModelBinding, legacySessionID, legacyHarness)
		}
		if !errors.Is(legacyErr, sql.ErrNoRows) {
			return legacyErr
		}
		return ErrNoWork
	}
	if err != nil {
		return err
	}

	var nodeID string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM execution_nodes
		WHERE state = 'ready' AND last_heartbeat_at > now() - interval '30 seconds'
		ORDER BY updated_at, id
		FOR UPDATE SKIP LOCKED
		LIMIT 1`).Scan(&nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoWork
	}
	if err != nil {
		return err
	}

	var generation int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation), 0) + 1 FROM execution_attempts WHERE session_id = $1`, sessionID).Scan(&generation); err != nil {
		return err
	}
	attemptID, err := identity.New("att")
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO execution_attempts(id, session_id, generation, state, node_id, supervisor_version, guest_protocol_version)
		VALUES ($1, $2, $3, 'provisioning', $4, 'prototype-v0.5', 'vsock-jsonl-demo-v1')`, attemptID, sessionID, generation, nodeID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE requests SET attempt_id = $2, updated_at = now() WHERE id = $1`, requestID, attemptID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET active_attempt_id = $2, updated_at = now() WHERE id = $1`, sessionID, attemptID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE execution_nodes SET state = 'busy', active_attempt_id = $2, updated_at = now() WHERE id = $1`, nodeID, attemptID); err != nil {
		return err
	}
	var binding *domain.ModelBinding
	if err := decodeModelBinding(bindingJSON, &binding); err != nil {
		return err
	}
	payload, err := marshalAttemptStart(attemptID, sessionID, requestID, generation, harness, input, binding)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO node_commands(node_id, attempt_id, kind, payload) VALUES ($1, $2, 'attempt.start', $3)`, nodeID, attemptID, payload); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload) VALUES ($1, $2, 'attempt.provisioning', '{}'::jsonb)`, sessionID, attemptID); err != nil {
		return err
	}
	return tx.Commit()
}

func marshalAttemptStart(attemptID, sessionID, requestID string, generation int64, harness string, input json.RawMessage, binding *domain.ModelBinding) ([]byte, error) {
	payload := map[string]any{
		"attempt_id": attemptID,
		"session_id": sessionID,
		"request_id": requestID,
		"generation": generation,
		"harness":    harness,
		"input":      json.RawMessage(input),
	}
	if binding != nil {
		payload["model_binding"] = binding
	}
	return json.Marshal(payload)
}

func encodeModelBinding(binding *domain.ModelBinding) (any, error) {
	if binding == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(binding)
	if err != nil {
		return nil, fmt.Errorf("encode model binding: %w", err)
	}
	return encoded, nil
}

func decodeModelBinding(encoded []byte, target **domain.ModelBinding) error {
	if len(encoded) == 0 || string(encoded) == "null" {
		*target = nil
		return nil
	}
	var binding domain.ModelBinding
	if err := json.Unmarshal(encoded, &binding); err != nil {
		return fmt.Errorf("decode model binding: %w", err)
	}
	*target = &binding
	return nil
}

func (s *Store) ClaimCommand(ctx context.Context, nodeID string) (Command, error) {
	// A command poll is also the node heartbeat. Keep it outside the command
	// claim transaction: the common no-work path rolls that transaction back.
	if err := s.HeartbeatNode(ctx, nodeID); err != nil {
		return Command{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Command{}, err
	}
	defer tx.Rollback()
	var command Command
	err = tx.QueryRowContext(ctx, `
		WITH candidate AS (
			SELECT id FROM node_commands
			WHERE node_id = $1 AND (state = 'pending' OR (state = 'delivered' AND lease_expires_at < now()))
			ORDER BY id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE node_commands c SET
			state = 'delivered', delivery_count = delivery_count + 1,
			delivered_at = now(), lease_expires_at = now() + interval '30 seconds'
		FROM candidate WHERE c.id = candidate.id
		RETURNING c.id, c.node_id, COALESCE(c.attempt_id, ''), c.kind, c.payload`, nodeID).Scan(
		&command.ID, &command.NodeID, &command.AttemptID, &command.Kind, &command.Payload,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Command{}, ErrNoWork
	}
	if err != nil {
		return Command{}, err
	}
	return command, tx.Commit()
}

func (s *Store) AckCommand(ctx context.Context, nodeID string, commandID int64, commandErr string) error {
	state := "completed"
	if commandErr != "" {
		state = "failed"
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE node_commands SET state = $3, error = NULLIF($4, ''), completed_at = now()
		WHERE id = $1 AND node_id = $2`, commandID, nodeID, state, commandErr)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) QueueControl(ctx context.Context, sessionID, requestID, token, kind string, payload json.RawMessage) error {
	var nodeID, attemptID, state string
	err := s.db.QueryRowContext(ctx, `
		SELECT a.node_id, a.id, r.state
		FROM requests r JOIN execution_attempts a ON a.id = r.attempt_id
		WHERE r.session_id = $1 AND r.id = $2`, sessionID, requestID).Scan(&nodeID, &attemptID, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var existingKind string
	var existingPayload []byte
	err = s.db.QueryRowContext(ctx, `
		SELECT kind, payload FROM node_commands
		WHERE attempt_id = $1 AND client_token = $2`, attemptID, token).Scan(&existingKind, &existingPayload)
	if err == nil {
		if existingKind != kind || !sameJSON(existingPayload, payload) {
			return fmt.Errorf("%w: idempotency key was used with different control input", ErrConflict)
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if state != string(domain.RequestRunning) && state != string(domain.RequestWaitingInput) {
		return fmt.Errorf("%w: request is not running", ErrConflict)
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO node_commands(node_id, attempt_id, client_token, kind, payload)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (attempt_id, client_token) WHERE client_token IS NOT NULL DO NOTHING`,
		nodeID, attemptID, token, kind, []byte(payload))
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows > 0 {
		return nil
	}
	return s.QueueControl(ctx, sessionID, requestID, token, kind, payload)
}

func sameJSON(left, right []byte) bool {
	var leftValue, rightValue any
	if json.Unmarshal(left, &leftValue) != nil || json.Unmarshal(right, &rightValue) != nil {
		return false
	}
	return reflect.DeepEqual(leftValue, rightValue)
}

func (s *Store) AppendNativeEvent(ctx context.Context, nodeID, attemptID string, payload json.RawMessage) (int64, error) {
	event, err := decodeGuestEvent(payload)
	if err != nil {
		return 0, err
	}
	channel, storedPayload, err := streamRecord(event, payload)
	if err != nil {
		return 0, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var sessionID, requestID string
	if err := tx.QueryRowContext(ctx, `
		SELECT a.session_id, r.id FROM execution_attempts a
		JOIN requests r ON r.attempt_id = a.id
		WHERE a.id = $1 AND a.node_id = $2`, attemptID, nodeID).Scan(&sessionID, &requestID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	var sequence int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO native_events(session_id, request_id, attempt_id, native_sequence, channel, payload)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (attempt_id, native_sequence) DO NOTHING
		RETURNING sequence`, sessionID, requestID, attemptID, event.Sequence, channel, []byte(storedPayload)).Scan(&sequence)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, tx.Commit()
	}
	if err != nil {
		return 0, err
	}

	switch event.Event {
	case "run.started":
		if _, err := tx.ExecContext(ctx, `UPDATE execution_attempts SET state = 'running', started_at = COALESCE(started_at, now()), updated_at = now() WHERE id = $1`, attemptID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE requests SET state = 'running', updated_at = now() WHERE id = $1`, requestID); err != nil {
			return 0, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload) VALUES ($1, $2, 'attempt.running', '{}'::jsonb)`, sessionID, attemptID)
		if err != nil {
			return 0, err
		}
	case "run.exited", "run.rejected", "service.transport_lost":
		requestState := "failed"
		attemptState := "stopped"
		lifecycleKind := "attempt.stopped"
		if event.Event == "run.exited" {
			var cancellationRequested bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM node_commands
					WHERE attempt_id = $1 AND kind = 'attempt.stop'
				)`, attemptID).Scan(&cancellationRequested); err != nil {
				return 0, err
			}
			if cancellationRequested {
				requestState = "cancelled"
			} else if event.ExitCode == 0 {
				requestState = "completed"
			}
		}
		if event.Event == "service.transport_lost" {
			attemptState = "lost"
			lifecycleKind = "attempt.lost"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE requests SET state = $2, completed_at = now(), updated_at = now() WHERE id = $1`, requestID, requestState); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE execution_attempts SET state = $2, stopped_at = now(), updated_at = now() WHERE id = $1`, attemptID, attemptState); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET active_attempt_id = NULL, updated_at = now() WHERE id = $1`, sessionID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE execution_nodes SET state = 'ready', active_attempt_id = NULL, updated_at = now() WHERE id = $1`, nodeID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE node_commands SET state = 'completed', completed_at = now() WHERE attempt_id = $1 AND kind = 'attempt.start'`, attemptID); err != nil {
			return 0, err
		}
		lifecyclePayload, _ := json.Marshal(map[string]any{"request_id": requestID, "event": event.Event})
		if _, err := tx.ExecContext(ctx, `INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload) VALUES ($1, $2, $3, $4)`, sessionID, attemptID, lifecycleKind, lifecyclePayload); err != nil {
			return 0, err
		}
	}
	return sequence, tx.Commit()
}

func decodeGuestEvent(payload json.RawMessage) (guestEvent, error) {
	if !json.Valid(payload) {
		return guestEvent{}, fmt.Errorf("native event is not valid JSON")
	}
	var event guestEvent
	if err := json.Unmarshal(payload, &event); err != nil || event.Sequence <= 0 || event.Event == "" {
		return guestEvent{}, fmt.Errorf("native event requires sequence and event")
	}
	return event, nil
}

func streamRecord(event guestEvent, envelope json.RawMessage) (string, json.RawMessage, error) {
	if event.Event != "harness.native" {
		return "lifecycle", envelope, nil
	}
	if !json.Valid(event.Payload) {
		return "", nil, fmt.Errorf("harness.native requires a valid JSON payload")
	}
	return "harness", event.Payload, nil
}

func (s *Store) ListNativeEvents(ctx context.Context, sessionID string, after int64, limit int) ([]NativeEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT sequence, channel, payload FROM native_events
		WHERE session_id = $1 AND sequence > $2
		ORDER BY sequence LIMIT $3`, sessionID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []NativeEvent
	for rows.Next() {
		var event NativeEvent
		if err := rows.Scan(&event.Sequence, &event.Channel, &event.Payload); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) Ready(ctx context.Context) error { return s.db.PingContext(ctx) }
