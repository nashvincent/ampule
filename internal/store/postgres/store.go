package postgres

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/ampule-project/ampule/db/migrations"
	"github.com/ampule-project/ampule/internal/domain"
	"github.com/ampule-project/ampule/internal/executionprofile"
	"github.com/ampule-project/ampule/internal/identity"
	nodev1 "github.com/ampule-project/ampule/pkg/protocol/node/v1"
	_ "github.com/jackc/pgx/v5/stdlib"
)

var (
	ErrNotFound           = errors.New("not found")
	ErrConflict           = errors.New("conflict")
	ErrStaleIncarnation   = errors.New("stale node incarnation")
	ErrNoWork             = errors.New("no schedulable work")
	ErrLegacyModelBinding = errors.New("legacy session is missing model binding")
	ErrInvalidCheckpoint  = errors.New("session latest checkpoint is not restorable")
)

const (
	defaultMaxNativeOutputBytes  int64 = 64 << 20
	defaultMaxNativeOutputEvents int64 = 100_000
)

type Store struct {
	db                    *sql.DB
	maxNativeOutputBytes  int64
	maxNativeOutputEvents int64
}

type rowQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func nodeFenceError(ctx context.Context, query rowQueryer, nodeID, incarnationID string) error {
	var current string
	err := query.QueryRowContext(ctx, `SELECT incarnation_id FROM execution_nodes WHERE id = $1`, nodeID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if current != incarnationID {
		return fmt.Errorf("%w: execution node %s incarnation is stale", ErrStaleIncarnation, nodeID)
	}
	return ErrNotFound
}

type NodeRegistration = nodev1.RegisterRequest

type Command = nodev1.Command

type SessionStreamEvent struct {
	Sequence int64           `json:"sequence"`
	Channel  string          `json:"channel"`
	Payload  json.RawMessage `json:"payload"`
}

type CheckpointCommit struct {
	Generation               int64
	WorkspaceManifestDigest  string
	WorkspaceManifestKey     string
	WorkspaceObjectDigest    string
	WorkspaceObjectSizeBytes int64
}

type CheckpointFailure struct {
	Generation  int64
	FailureCode string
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
	return &Store{
		db: db, maxNativeOutputBytes: defaultMaxNativeOutputBytes,
		maxNativeOutputEvents: defaultMaxNativeOutputEvents,
	}, nil
}

func (s *Store) SetNativeOutputLimits(maxBytes, maxEvents int64) error {
	if maxBytes <= 0 || maxEvents <= 0 {
		return errors.New("native output byte and event limits must be positive")
	}
	s.maxNativeOutputBytes = maxBytes
	s.maxNativeOutputEvents = maxEvents
	return nil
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
	return s.CreateSessionInPool(ctx, id, token, harness, "local", binding)
}

func (s *Store) CreateSessionInPool(ctx context.Context, id, token, harness, executionPool string, binding *domain.ModelBinding) (domain.AgentSession, error) {
	now := time.Now().UTC()
	bindingValue, err := encodeModelBinding(binding)
	if err != nil {
		return domain.AgentSession{}, err
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_sessions(id, create_token, harness, execution_pool, model_binding, state, labels, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, 'active', '{}'::jsonb, $6, $6)
		ON CONFLICT (create_token) DO NOTHING`, id, token, harness, executionPool, bindingValue, now)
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
	if !sessionCreateMatches(existing, harness, executionPool, binding) {
		return domain.AgentSession{}, fmt.Errorf("%w: idempotency key was used with another harness, execution pool, or model route", ErrConflict)
	}
	return existing, nil
}

func (s *Store) getSessionByCreateToken(ctx context.Context, token string) (domain.AgentSession, error) {
	var session domain.AgentSession
	var labels, binding, profile []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT id, harness, execution_pool, model_binding, execution_profile, state, COALESCE(active_attempt_id, ''), COALESCE(latest_checkpoint_id, ''), labels, created_at, updated_at
		FROM agent_sessions WHERE create_token = $1`, token).Scan(
		&session.ID, &session.Harness, &session.ExecutionPool, &binding, &profile, &session.State, &session.ActiveAttemptID,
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
	if err := decodeExecutionProfile(profile, &session.ExecutionProfile); err != nil {
		return domain.AgentSession{}, err
	}
	if err := json.Unmarshal(labels, &session.Labels); err != nil {
		return domain.AgentSession{}, fmt.Errorf("decode session labels: %w", err)
	}
	return session, nil
}

func sessionCreateMatches(existing domain.AgentSession, harness, executionPool string, binding *domain.ModelBinding) bool {
	return existing.Harness == harness && existing.ExecutionPool == executionPool && reflect.DeepEqual(existing.ModelBinding, binding)
}

func (s *Store) GetSession(ctx context.Context, id string) (domain.AgentSession, error) {
	var session domain.AgentSession
	var labels, binding, profile []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT id, harness, execution_pool, model_binding, execution_profile, state, COALESCE(active_attempt_id, ''), COALESCE(latest_checkpoint_id, ''), labels, created_at, updated_at
		FROM agent_sessions WHERE id = $1`, id).Scan(
		&session.ID, &session.Harness, &session.ExecutionPool, &binding, &profile, &session.State, &session.ActiveAttemptID,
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
	if err := decodeExecutionProfile(profile, &session.ExecutionProfile); err != nil {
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
	if registration.Validate() != nil ||
		executionprofile.Validate(registration.ExecutionProfile) != nil || registration.ExecutionProfile.Architecture != registration.Architecture {
		return fmt.Errorf("invalid node registration")
	}
	capacityJSON, err := json.Marshal(registration.Capacity)
	if err != nil {
		return err
	}
	profileJSON, err := json.Marshal(registration.ExecutionProfile)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, registration.ID); err != nil {
		return err
	}
	var fencedIncarnation sql.NullString
	var fencedPool string
	fenceErr := tx.QueryRowContext(ctx, `SELECT pool, incarnation_id FROM node_retirement_fences WHERE node_id = $1`, registration.ID).
		Scan(&fencedPool, &fencedIncarnation)
	if fenceErr != nil && !errors.Is(fenceErr, sql.ErrNoRows) {
		return fenceErr
	}
	var activeAttemptID, currentIncarnation, currentState, currentPool, currentArchitecture, currentProfileRevision string
	var drainRequestedAt, terminationRequestedAt sql.NullTime
	var lastHeartbeat time.Time
	err = tx.QueryRowContext(ctx, `
		SELECT incarnation_id, state, pool, architecture, execution_profile->>'revision', COALESCE(active_attempt_id, ''), drain_requested_at, termination_requested_at, last_heartbeat_at FROM execution_nodes
		WHERE id = $1 FOR UPDATE`, registration.ID).Scan(&currentIncarnation, &currentState, &currentPool, &currentArchitecture, &currentProfileRevision, &activeAttemptID, &drainRequestedAt, &terminationRequestedAt, &lastHeartbeat)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if errors.Is(err, sql.ErrNoRows) {
		if fenceErr == nil {
			return fmt.Errorf("%w: execution node %s is fenced before registration", ErrConflict, registration.ID)
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO execution_nodes(id, incarnation_id, pool, architecture, execution_profile, state, capacity, last_heartbeat_at)
			VALUES ($1, $2, $3, $4, $5, 'ready', $6, now())`, registration.ID,
			registration.IncarnationID, registration.Pool, registration.Architecture, profileJSON, capacityJSON)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	if fenceErr == nil && (fencedPool != registration.Pool || !fencedIncarnation.Valid || fencedIncarnation.String != registration.IncarnationID || currentState != "draining") {
		return fmt.Errorf("%w: execution node %s registration is blocked by a retirement fence", ErrConflict, registration.ID)
	}
	incarnationChanged := currentIncarnation != registration.IncarnationID
	if incarnationChanged && terminationRequestedAt.Valid {
		return fmt.Errorf("%w: execution node %s was retired and cannot register a new incarnation", ErrConflict, registration.ID)
	}
	if !incarnationChanged && (currentPool != registration.Pool || currentArchitecture != registration.Architecture || currentProfileRevision != registration.ExecutionProfile.Revision) {
		return fmt.Errorf("%w: live node incarnation cannot change pool, architecture, or execution profile", ErrConflict)
	}
	if incarnationChanged && activeAttemptID != "" && currentState != "offline" && lastHeartbeat.After(time.Now().Add(-45*time.Second)) {
		return fmt.Errorf("%w: execution node %s already has a live incarnation", ErrConflict, registration.ID)
	}
	if incarnationChanged && activeAttemptID != "" {
		var attemptState, sessionID, requestID, sessionPool string
		var attemptProfileJSON, sessionProfileJSON []byte
		err = tx.QueryRowContext(ctx, `
			SELECT a.state, a.session_id, r.id, a.execution_profile, s.execution_profile, s.execution_pool
			FROM execution_attempts a
			JOIN requests r ON r.attempt_id = a.id
			JOIN agent_sessions s ON s.id = a.session_id
			WHERE a.id = $1 FOR UPDATE OF a, r, s`, activeAttemptID).Scan(
			&attemptState, &sessionID, &requestID, &attemptProfileJSON, &sessionProfileJSON, &sessionPool,
		)
		if errors.Is(err, sql.ErrNoRows) {
			activeAttemptID = ""
		} else if err != nil {
			return err
		} else if attemptState == string(domain.AttemptCheckpointing) {
			var attemptProfile, sessionProfile *domain.ExecutionProfile
			if err := decodeExecutionProfile(attemptProfileJSON, &attemptProfile); err != nil {
				return err
			}
			if err := decodeExecutionProfile(sessionProfileJSON, &sessionProfile); err != nil {
				return err
			}
			if attemptProfile == nil || sessionProfile == nil || sessionPool != registration.Pool ||
				!executionprofile.Equal(*attemptProfile, registration.ExecutionProfile) ||
				!executionprofile.Equal(*sessionProfile, registration.ExecutionProfile) {
				return fmt.Errorf("%w: replacement incarnation is incompatible with checkpointing attempt %s", ErrConflict, activeAttemptID)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE execution_attempts SET node_incarnation_id = $2, updated_at = now() WHERE id = $1`, activeAttemptID, registration.IncarnationID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE requests SET state = 'failed', completed_at = now(), updated_at = now()
				WHERE id = $1 AND state IN ('accepted', 'running', 'waiting_input')`, requestID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE execution_attempts SET state = 'lost', stopped_at = now(), updated_at = now()
				WHERE id = $1`, activeAttemptID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE agent_sessions SET active_attempt_id = NULL, version = version + 1, updated_at = now()
				WHERE id = $1 AND active_attempt_id = $2`, sessionID, activeAttemptID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE node_commands SET state = 'failed', completed_at = now(), error = 'node agent restarted'
				WHERE attempt_id = $1 AND state IN ('pending', 'delivered')`, activeAttemptID); err != nil {
				return err
			}
			payload, _ := json.Marshal(map[string]any{
				"request_id": requestID,
				"event":      "node.agent_restarted",
			})
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
				VALUES ($1, $2, 'attempt.lost', $3)`, sessionID, activeAttemptID, payload); err != nil {
				return err
			}
			activeAttemptID = ""
		}
	}
	nextState := currentState
	if incarnationChanged {
		if activeAttemptID != "" {
			nextState = "busy"
		} else {
			nextState = "ready"
		}
	} else if drainRequestedAt.Valid {
		nextState = "draining"
	} else if activeAttemptID != "" {
		nextState = "busy"
	} else {
		nextState = "ready"
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO execution_nodes(id, incarnation_id, pool, architecture, execution_profile, state, capacity, last_heartbeat_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (id) DO UPDATE SET
			registered_at = CASE
				WHEN execution_nodes.incarnation_id <> EXCLUDED.incarnation_id THEN now()
				ELSE execution_nodes.registered_at
			END,
			incarnation_id = EXCLUDED.incarnation_id,
			pool = EXCLUDED.pool,
			architecture = EXCLUDED.architecture,
			execution_profile = EXCLUDED.execution_profile,
			capacity = EXCLUDED.capacity,
			state = EXCLUDED.state,
			active_attempt_id = NULLIF($8, ''),
			drain_requested_at = CASE WHEN $9 THEN NULL ELSE execution_nodes.drain_requested_at END,
			drained_at = CASE WHEN $9 THEN NULL ELSE execution_nodes.drained_at END,
			last_heartbeat_at = now(),
			updated_at = now()`, registration.ID, registration.IncarnationID, registration.Pool, registration.Architecture,
		profileJSON, nextState, capacityJSON, activeAttemptID, incarnationChanged)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) HeartbeatNode(ctx context.Context, nodeID, incarnationID string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE execution_nodes SET last_heartbeat_at = now(), updated_at = now()
		WHERE id = $1 AND incarnation_id = $2 AND state <> 'offline'`, nodeID, incarnationID)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		var exists, current bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM execution_nodes WHERE id = $1), EXISTS (SELECT 1 FROM execution_nodes WHERE id = $1 AND incarnation_id = $2)`, nodeID, incarnationID).Scan(&exists, &current); err != nil {
			return err
		}
		if exists {
			if !current {
				return fmt.Errorf("%w: execution node %s incarnation is stale", ErrStaleIncarnation, nodeID)
			}
			return fmt.Errorf("%w: execution node %s is offline and must re-register", ErrConflict, nodeID)
		}
		return ErrNotFound
	}
	return nil
}

// AuthorizeNodePoolIfRegistered closes the gap between a signed pool claim and
// the pool already recorded for a live node incarnation. An absent or stale
// incarnation is left to the lifecycle operation so it can preserve its
// authoritative not-found or fencing response.
func (s *Store) AuthorizeNodePoolIfRegistered(ctx context.Context, nodeID, incarnationID, pool string) error {
	var registeredPool string
	err := s.db.QueryRowContext(ctx, `
		SELECT pool FROM execution_nodes WHERE id = $1 AND incarnation_id = $2
	`, nodeID, incarnationID).Scan(&registeredPool)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if registeredPool != pool {
		return fmt.Errorf("%w: node credential pool does not match registered node pool", ErrConflict)
	}
	return nil
}

// DrainNode removes a live node from placement immediately while allowing its
// current attempt, if any, to reach the normal durable checkpoint boundary.
func (s *Store) DrainNode(ctx context.Context, nodeID, incarnationID string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE execution_nodes SET state = 'draining', drain_requested_at = COALESCE(drain_requested_at, now()),
			drained_at = CASE WHEN active_attempt_id IS NULL THEN COALESCE(drained_at, now()) ELSE NULL END, updated_at = now()
		WHERE id = $1 AND incarnation_id = $2 AND state IN ('ready', 'busy', 'draining')`, nodeID, incarnationID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		return ErrConflict
	}
	return nil
}

// OfflineNode is the final graceful scale-in fence. It succeeds only after a
// draining node has no active attempt.
func (s *Store) OfflineNode(ctx context.Context, nodeID, incarnationID string) error {
	result, err := s.db.ExecContext(ctx, `
		UPDATE execution_nodes SET state = 'offline', drained_at = COALESCE(drained_at, now()), updated_at = now()
		WHERE id = $1 AND incarnation_id = $2 AND state = 'draining' AND active_attempt_id IS NULL`, nodeID, incarnationID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		return ErrConflict
	}
	return nil
}

func (s *Store) ScheduleOne(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var requestID, sessionID, harness, sessionPool, latestCheckpointID string
	var nodeID, nodeIncarnationID string
	var restoreCheckpointID, restoreManifestDigest, restoreManifestKey sql.NullString
	var input, bindingJSON, sessionProfileJSON, nodeProfileJSON []byte
	err = tx.QueryRowContext(ctx, `
		SELECT r.id, r.session_id, r.native_input, s.harness, s.execution_pool, s.model_binding, s.execution_profile,
		       COALESCE(s.latest_checkpoint_id, ''), c.id,
		       c.workspace_manifest_digest, c.workspace_manifest_key,
		       n.id, n.incarnation_id, n.execution_profile
		FROM requests r
		JOIN agent_sessions s ON s.id = r.session_id
		JOIN execution_nodes n
		  ON n.state = 'ready'
		 AND n.last_heartbeat_at > now() - interval '30 seconds'
		 AND n.pool = s.execution_pool
		 AND n.execution_profile->'harness_versions' ? s.harness
		 AND (s.execution_profile IS NULL OR n.execution_profile->>'revision' = s.execution_profile->>'revision')
		LEFT JOIN checkpoints c
		  ON c.id = s.latest_checkpoint_id
		 AND c.session_id = s.id
		 AND c.state = 'committed'
		 AND c.workspace_manifest_digest IS NOT NULL
		 AND c.workspace_manifest_key IS NOT NULL
		WHERE r.state = 'accepted' AND r.attempt_id IS NULL AND s.state = 'active' AND s.active_attempt_id IS NULL
		  AND (s.harness = 'raw-process' OR s.model_binding IS NOT NULL)
		  AND (s.latest_checkpoint_id IS NULL OR c.id IS NOT NULL)
		ORDER BY r.created_at, r.id, n.updated_at, n.id
		FOR UPDATE OF r, s, n SKIP LOCKED
		LIMIT 1`).Scan(
		&requestID, &sessionID, &input, &harness, &sessionPool, &bindingJSON, &sessionProfileJSON, &latestCheckpointID,
		&restoreCheckpointID, &restoreManifestDigest, &restoreManifestKey,
		&nodeID, &nodeIncarnationID, &nodeProfileJSON,
	)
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
		var invalidSessionID, invalidCheckpointID string
		invalidErr := tx.QueryRowContext(ctx, `
			SELECT s.id, s.latest_checkpoint_id
			FROM requests r
			JOIN agent_sessions s ON s.id = r.session_id
			LEFT JOIN checkpoints c
			  ON c.id = s.latest_checkpoint_id
			 AND c.session_id = s.id
			 AND c.state = 'committed'
			 AND c.workspace_manifest_digest IS NOT NULL
			 AND c.workspace_manifest_key IS NOT NULL
			WHERE r.state = 'accepted' AND r.attempt_id IS NULL
			  AND s.state = 'active' AND s.active_attempt_id IS NULL
			  AND s.latest_checkpoint_id IS NOT NULL AND c.id IS NULL
			ORDER BY r.created_at, r.id
			LIMIT 1`).Scan(&invalidSessionID, &invalidCheckpointID)
		if invalidErr == nil {
			return fmt.Errorf("%w: session %s references checkpoint %s", ErrInvalidCheckpoint, invalidSessionID, invalidCheckpointID)
		}
		if !errors.Is(invalidErr, sql.ErrNoRows) {
			return invalidErr
		}
		return ErrNoWork
	}
	if err != nil {
		return err
	}
	if latestCheckpointID != "" && !restoreCheckpointID.Valid {
		return fmt.Errorf("%w: session %s references checkpoint %s", ErrInvalidCheckpoint, sessionID, latestCheckpointID)
	}

	var sessionProfile *domain.ExecutionProfile
	if err := decodeExecutionProfile(sessionProfileJSON, &sessionProfile); err != nil {
		return err
	}
	var nodeProfile *domain.ExecutionProfile
	if err := decodeExecutionProfile(nodeProfileJSON, &nodeProfile); err != nil || nodeProfile == nil {
		return fmt.Errorf("invalid execution profile for node %s: %w", nodeID, err)
	}
	if sessionProfile == nil {
		sessionProfile = nodeProfile
		if _, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET execution_profile = $2, updated_at = now() WHERE id = $1 AND execution_profile IS NULL`, sessionID, nodeProfileJSON); err != nil {
			return err
		}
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
		INSERT INTO execution_attempts(
			id, session_id, generation, state, node_id, node_incarnation_id, execution_profile, restored_checkpoint_id,
			supervisor_version, guest_protocol_version
		)
		VALUES ($1, $2, $3, 'provisioning', $4, $5, $6, NULLIF($7, ''), $8, $9)`,
		attemptID, sessionID, generation, nodeID, nodeIncarnationID, nodeProfileJSON, restoreCheckpointID.String,
		nodeProfile.SupervisorVersion, nodeProfile.GuestProtocolVersion); err != nil {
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
	var restore *domain.WorkspaceRestore
	if restoreCheckpointID.Valid {
		restore = &domain.WorkspaceRestore{
			CheckpointID:   restoreCheckpointID.String,
			ManifestDigest: restoreManifestDigest.String,
			ManifestKey:    restoreManifestKey.String,
		}
	}
	payload, err := marshalAttemptStart(attemptID, sessionID, requestID, generation, harness, input, binding, sessionProfile, restore)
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

func marshalAttemptStart(
	attemptID, sessionID, requestID string,
	generation int64,
	harness string,
	input json.RawMessage,
	binding *domain.ModelBinding,
	profile *domain.ExecutionProfile,
	restore *domain.WorkspaceRestore,
) ([]byte, error) {
	payload := nodev1.AttemptStart{
		AttemptID: attemptID, SessionID: sessionID, RequestID: requestID,
		Generation: generation, Harness: harness, Input: json.RawMessage(input),
		ModelBinding: binding, ExecutionProfile: profile, WorkspaceRestore: restore,
	}
	if err := payload.Validate(); err != nil {
		return nil, err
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

func decodeExecutionProfile(encoded []byte, target **domain.ExecutionProfile) error {
	if len(encoded) == 0 || string(encoded) == "null" {
		*target = nil
		return nil
	}
	var profile domain.ExecutionProfile
	if err := json.Unmarshal(encoded, &profile); err != nil {
		return fmt.Errorf("decode execution profile: %w", err)
	}
	if err := executionprofile.Validate(profile); err != nil {
		return err
	}
	*target = &profile
	return nil
}

func (s *Store) ClaimCommand(ctx context.Context, nodeID, incarnationID string) (Command, error) {
	// A command poll is also the node heartbeat. Keep it outside the command
	// claim transaction: the common no-work path rolls that transaction back.
	if err := s.HeartbeatNode(ctx, nodeID, incarnationID); err != nil {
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
			SELECT c.id FROM node_commands c
			JOIN execution_nodes n ON n.id = c.node_id
			WHERE c.node_id = $1 AND n.incarnation_id = $2
			  AND (c.state = 'pending' OR (c.state = 'delivered' AND c.lease_expires_at < now()))
			ORDER BY id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE node_commands c SET
			state = 'delivered', delivery_count = delivery_count + 1,
			delivered_at = now(), lease_expires_at = now() + interval '30 seconds'
		FROM candidate WHERE c.id = candidate.id
		RETURNING c.id, c.node_id, COALESCE(c.attempt_id, ''), c.kind, c.payload, c.delivery_count`, nodeID, incarnationID).Scan(
		&command.ID, &command.NodeID, &command.AttemptID, &command.Kind, &command.Payload, &command.DeliveryCount,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Command{}, ErrNoWork
	}
	if err != nil {
		return Command{}, err
	}
	return command, tx.Commit()
}

func (s *Store) AckCommand(ctx context.Context, nodeID, incarnationID string, commandID int64, commandErr string) error {
	if commandErr != "" {
		var kind, attemptID, checkpointID string
		var generation int64
		err := s.db.QueryRowContext(ctx, `
			SELECT c.kind, COALESCE(c.attempt_id, ''),
			       COALESCE(k.id, ''), COALESCE(k.generation, 0)
			FROM node_commands c JOIN execution_nodes n ON n.id = c.node_id
			LEFT JOIN checkpoints k ON k.attempt_id = c.attempt_id
			WHERE c.id = $1 AND c.node_id = $2 AND n.incarnation_id = $3`, commandID, nodeID, incarnationID).Scan(
			&kind, &attemptID, &checkpointID, &generation,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nodeFenceError(ctx, s.db, nodeID, incarnationID)
		}
		if err != nil {
			return err
		}
		if kind == "checkpoint.create" {
			// Durable identity comes from the checkpoint row, not the command
			// payload. That lets a newer control plane safely release the fence
			// when an older node rejects an unknown or changed wire shape.
			if checkpointID == "" || generation <= 0 || attemptID == "" {
				return fmt.Errorf("%w: checkpoint command %d has no durable checkpoint identity", ErrConflict, commandID)
			}
			return s.FailCheckpoint(ctx, nodeID, incarnationID, attemptID, checkpointID, CheckpointFailure{
				Generation: generation, FailureCode: "checkpoint_command_failed",
			})
		}
	}
	state := "completed"
	if commandErr != "" {
		state = "failed"
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE node_commands SET
			state = CASE WHEN state IN ('completed', 'failed') THEN state ELSE $3 END,
			error = CASE WHEN state IN ('completed', 'failed') THEN error ELSE NULLIF($4, '') END,
			completed_at = COALESCE(completed_at, now())
		WHERE id = $1 AND node_id = $2
		  AND EXISTS (SELECT 1 FROM execution_nodes n WHERE n.id = node_commands.node_id AND n.incarnation_id = $5)`, commandID, nodeID, state, commandErr, incarnationID)
	if err != nil {
		return err
	}
	rows, _ := result.RowsAffected()
	if rows == 0 {
		return nodeFenceError(ctx, s.db, nodeID, incarnationID)
	}
	return nil
}

func (s *Store) QueueControl(ctx context.Context, sessionID, requestID, token, kind string, payload json.RawMessage) error {
	var nodeID, attemptID, state, attemptState string
	err := s.db.QueryRowContext(ctx, `
		SELECT a.node_id, a.id, r.state, a.state
		FROM requests r JOIN execution_attempts a ON a.id = r.attempt_id
		WHERE r.session_id = $1 AND r.id = $2`, sessionID, requestID).Scan(&nodeID, &attemptID, &state, &attemptState)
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
	if (state != string(domain.RequestRunning) && state != string(domain.RequestWaitingInput)) ||
		attemptState != string(domain.AttemptRunning) {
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

func (s *Store) AppendNativeEvent(ctx context.Context, nodeID, incarnationID, attemptID string, payload json.RawMessage) (int64, error) {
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
	var sessionID, requestID, attemptState, sessionActiveAttemptID, nodeActiveAttemptID string
	var generation int64
	var nativeOutputBytes, nativeOutputEvents int64
	var outputLimitReached bool
	var existingTerminalEvent sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT a.session_id, r.id, a.generation, a.state,
		       COALESCE(s.active_attempt_id, ''), COALESCE(n.active_attempt_id, ''),
		       a.terminal_event, r.native_output_bytes, r.native_output_events, r.output_limit_reached
		FROM execution_attempts a
		JOIN requests r ON r.attempt_id = a.id
		JOIN agent_sessions s ON s.id = a.session_id
		JOIN execution_nodes n ON n.id = a.node_id
		WHERE a.id = $1 AND a.node_id = $2 AND a.node_incarnation_id = $3 AND n.incarnation_id = $3
		FOR UPDATE OF a, r, s, n`, attemptID, nodeID, incarnationID).Scan(
		&sessionID, &requestID, &generation, &attemptState,
		&sessionActiveAttemptID, &nodeActiveAttemptID, &existingTerminalEvent,
		&nativeOutputBytes, &nativeOutputEvents, &outputLimitReached,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nodeFenceError(ctx, tx, nodeID, incarnationID)
		}
		return 0, err
	}
	outputEvent := event.Event == "harness.native" || event.Event == "process.output"
	var duplicateSequence int64
	var duplicateChannel string
	var duplicatePayload []byte
	duplicateErr := tx.QueryRowContext(ctx, `
		SELECT sequence, channel, payload FROM native_events
		WHERE attempt_id = $1 AND native_sequence = $2`, attemptID, event.Sequence).Scan(
		&duplicateSequence, &duplicateChannel, &duplicatePayload,
	)
	if duplicateErr == nil {
		if outputEvent && outputLimitReached {
			var limited guestEvent
			if json.Unmarshal(duplicatePayload, &limited) == nil && limited.Event == "service.output_limit_exceeded" {
				return duplicateSequence, tx.Commit()
			}
		}
		if duplicateChannel != channel || !sameJSON(duplicatePayload, storedPayload) {
			return 0, fmt.Errorf("%w: native sequence %d was reused with another event", ErrConflict, event.Sequence)
		}
		return duplicateSequence, tx.Commit()
	}
	if !errors.Is(duplicateErr, sql.ErrNoRows) {
		return 0, duplicateErr
	}

	limitedOutput := false
	if outputEvent {
		if outputLimitReached {
			return 0, tx.Commit()
		}
		maxBytes := s.maxNativeOutputBytes
		maxEvents := s.maxNativeOutputEvents
		if maxBytes <= 0 {
			maxBytes = defaultMaxNativeOutputBytes
		}
		if maxEvents <= 0 {
			maxEvents = defaultMaxNativeOutputEvents
		}
		if nativeOutputBytes+int64(len(storedPayload)) > maxBytes || nativeOutputEvents+1 > maxEvents {
			limitedOutput = true
			channel = "lifecycle"
			storedPayload, _ = json.Marshal(map[string]any{
				"sequence": event.Sequence, "event": "service.output_limit_exceeded",
				"max_bytes": maxBytes, "max_events": maxEvents,
			})
			if _, err := tx.ExecContext(ctx, `UPDATE requests SET output_limit_reached = true, updated_at = now() WHERE id = $1`, requestID); err != nil {
				return 0, err
			}
			failurePayload, _ := json.Marshal(map[string]any{"reason": "native_output_limit_exceeded"})
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO node_commands(node_id, attempt_id, kind, payload)
				SELECT $1, $2, 'attempt.fail', $3
				WHERE NOT EXISTS (
					SELECT 1 FROM node_commands WHERE attempt_id = $2 AND kind = 'attempt.fail'
				)`, nodeID, attemptID, failurePayload); err != nil {
				return 0, err
			}
		}
	}
	var sequence int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO native_events(session_id, request_id, attempt_id, native_sequence, channel, payload)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (attempt_id, native_sequence) DO NOTHING
		RETURNING sequence`, sessionID, requestID, attemptID, event.Sequence, channel, []byte(storedPayload)).Scan(&sequence)
	if errors.Is(err, sql.ErrNoRows) {
		var existingChannel string
		var existingPayload []byte
		if err := tx.QueryRowContext(ctx, `
			SELECT sequence, channel, payload FROM native_events
			WHERE attempt_id = $1 AND native_sequence = $2`, attemptID, event.Sequence).Scan(
			&sequence, &existingChannel, &existingPayload,
		); err != nil {
			return 0, err
		}
		if existingChannel != channel || !sameJSON(existingPayload, storedPayload) {
			return 0, fmt.Errorf("%w: native sequence %d was reused with another event", ErrConflict, event.Sequence)
		}
		return sequence, tx.Commit()
	}
	if err != nil {
		return 0, err
	}
	if outputEvent && !limitedOutput {
		if _, err := tx.ExecContext(ctx, `
			UPDATE requests SET
				native_output_bytes = native_output_bytes + $2,
				native_output_events = native_output_events + 1,
				updated_at = now()
			WHERE id = $1`, requestID, len(storedPayload)); err != nil {
			return 0, err
		}
	}

	switch event.Event {
	case "run.started":
		if sessionActiveAttemptID != attemptID || nodeActiveAttemptID != attemptID {
			return 0, fmt.Errorf("%w: attempt %s is no longer current", ErrConflict, attemptID)
		}
		if existingTerminalEvent.Valid || (attemptState != string(domain.AttemptProvisioning) && attemptState != string(domain.AttemptBooting)) {
			return 0, fmt.Errorf("%w: attempt %s cannot start from %s", ErrConflict, attemptID, attemptState)
		}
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
	case "run.exited":
		if sessionActiveAttemptID != attemptID || nodeActiveAttemptID != attemptID {
			return 0, fmt.Errorf("%w: attempt %s is no longer current", ErrConflict, attemptID)
		}
		if existingTerminalEvent.Valid || attemptState != string(domain.AttemptRunning) {
			return 0, fmt.Errorf("%w: attempt %s already received a terminal event", ErrConflict, attemptID)
		}
		requestState := "failed"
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
		if _, err := tx.ExecContext(ctx, `
			UPDATE execution_attempts SET
				state = 'checkpointing', terminal_event = 'run.exited',
				terminal_exit_code = $2, terminal_request_state = $3,
				terminal_native_sequence = $4, terminal_event_sequence = $5,
				terminal_received_at = now(), updated_at = now()
			WHERE id = $1`, attemptID, event.ExitCode, requestState, event.Sequence, sequence); err != nil {
			return 0, err
		}
		checkpointID, err := identity.New("chk")
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO checkpoints(id, session_id, attempt_id, generation, state, native_stream_cursor)
			VALUES ($1, $2, $3, $4, 'uploading', $5)`,
			checkpointID, sessionID, attemptID, generation, fmt.Sprint(sequence)); err != nil {
			return 0, err
		}
		commandPayload, err := json.Marshal(nodev1.CheckpointCreate{
			CheckpointID: checkpointID, SessionID: sessionID,
			AttemptID: attemptID, Generation: generation,
		})
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO node_commands(node_id, attempt_id, kind, payload)
			VALUES ($1, $2, 'checkpoint.create', $3)`, nodeID, attemptID, commandPayload); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE node_commands SET state = 'completed', completed_at = now()
			WHERE attempt_id = $1 AND kind = 'attempt.start'`, attemptID); err != nil {
			return 0, err
		}
		lifecyclePayload, _ := json.Marshal(map[string]any{"request_id": requestID, "checkpoint_id": checkpointID})
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
			VALUES ($1, $2, 'attempt.checkpointing', $3)`, sessionID, attemptID, lifecyclePayload); err != nil {
			return 0, err
		}
	case "run.rejected", "service.transport_lost":
		if sessionActiveAttemptID != attemptID || nodeActiveAttemptID != attemptID {
			return 0, fmt.Errorf("%w: attempt %s is no longer current", ErrConflict, attemptID)
		}
		if existingTerminalEvent.Valid || attemptState == string(domain.AttemptCheckpointing) ||
			attemptState == string(domain.AttemptStopped) || attemptState == string(domain.AttemptLost) {
			return 0, fmt.Errorf("%w: attempt %s already received a terminal event", ErrConflict, attemptID)
		}
		attemptTerminalState := string(domain.AttemptStopped)
		lifecycleKind := "attempt.stopped"
		if event.Event == "service.transport_lost" {
			attemptTerminalState = string(domain.AttemptLost)
			lifecycleKind = "attempt.lost"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE requests SET state = 'failed', completed_at = now(), updated_at = now() WHERE id = $1`, requestID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE execution_attempts SET
				state = $2, terminal_event = $3, terminal_request_state = 'failed',
				terminal_native_sequence = $4, terminal_event_sequence = $5,
				terminal_received_at = now(), stopped_at = now(), updated_at = now()
			WHERE id = $1`, attemptID, attemptTerminalState, event.Event, event.Sequence, sequence); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE agent_sessions SET active_attempt_id = NULL, updated_at = now() WHERE id = $1 AND active_attempt_id = $2`, sessionID, attemptID); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE execution_nodes SET state = CASE WHEN drain_requested_at IS NULL THEN 'ready' ELSE 'draining' END, active_attempt_id = NULL, drained_at = CASE WHEN drain_requested_at IS NULL THEN NULL ELSE now() END, updated_at = now() WHERE id = $1 AND active_attempt_id = $2`, nodeID, attemptID); err != nil {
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

type checkpointTransition struct {
	State                      string
	Generation                 int64
	SessionID                  string
	RequestID                  string
	RequestState               string
	NodeID                     string
	NodeState                  string
	AttemptState               string
	SessionState               string
	TerminalRequestState       string
	SessionActiveAttemptID     string
	NodeActiveAttemptID        string
	LatestCheckpointID         string
	LatestCheckpointGeneration int64
	ManifestDigest             sql.NullString
	ManifestKey                sql.NullString
	ObjectDigest               sql.NullString
	ObjectSizeBytes            sql.NullInt64
	FailureCode                sql.NullString
}

func loadCheckpointTransition(
	ctx context.Context,
	tx *sql.Tx,
	nodeID, incarnationID, attemptID, checkpointID string,
) (checkpointTransition, error) {
	var transition checkpointTransition
	err := tx.QueryRowContext(ctx, `
		SELECT c.state, c.generation, c.session_id, r.id, r.state,
		       a.node_id, n.state, a.state, s.state,
		       COALESCE(a.terminal_request_state, ''),
		       COALESCE(s.active_attempt_id, ''), COALESCE(n.active_attempt_id, ''),
		       COALESCE(s.latest_checkpoint_id, ''), COALESCE(latest.generation, 0),
		       c.workspace_manifest_digest, c.workspace_manifest_key,
		       c.workspace_object_digest, c.workspace_object_size_bytes, c.failure_code
		FROM checkpoints c
		JOIN execution_attempts a
		  ON a.id = c.attempt_id AND a.session_id = c.session_id AND a.generation = c.generation
		JOIN requests r ON r.attempt_id = a.id
		JOIN agent_sessions s ON s.id = c.session_id
		JOIN execution_nodes n ON n.id = a.node_id
		LEFT JOIN checkpoints latest
		  ON latest.id = s.latest_checkpoint_id AND latest.session_id = s.id
		WHERE c.id = $1 AND a.id = $2 AND a.node_id = $3
		  AND a.node_incarnation_id = $4 AND n.incarnation_id = $4
		FOR UPDATE OF c, a, r, s, n`, checkpointID, attemptID, nodeID, incarnationID).Scan(
		&transition.State, &transition.Generation, &transition.SessionID,
		&transition.RequestID, &transition.RequestState, &transition.NodeID,
		&transition.NodeState, &transition.AttemptState, &transition.SessionState,
		&transition.TerminalRequestState, &transition.SessionActiveAttemptID,
		&transition.NodeActiveAttemptID, &transition.LatestCheckpointID,
		&transition.LatestCheckpointGeneration, &transition.ManifestDigest,
		&transition.ManifestKey, &transition.ObjectDigest, &transition.ObjectSizeBytes,
		&transition.FailureCode,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return checkpointTransition{}, nodeFenceError(ctx, tx, nodeID, incarnationID)
	}
	return transition, err
}

func validateCheckpointFence(transition checkpointTransition, attemptID string, generation int64) error {
	if transition.Generation != generation {
		return fmt.Errorf("%w: checkpoint generation %d does not match %d", ErrConflict, generation, transition.Generation)
	}
	if transition.AttemptState != string(domain.AttemptCheckpointing) ||
		transition.SessionActiveAttemptID != attemptID || transition.NodeActiveAttemptID != attemptID {
		return fmt.Errorf("%w: attempt %s no longer owns the session and node fence", ErrConflict, attemptID)
	}
	if transition.RequestState != string(domain.RequestRunning) && transition.RequestState != string(domain.RequestWaitingInput) {
		return fmt.Errorf("%w: request is already %s", ErrConflict, transition.RequestState)
	}
	if transition.SessionState != string(domain.SessionActive) || (transition.NodeState != "busy" && transition.NodeState != "draining") {
		return fmt.Errorf("%w: session or node no longer accepts checkpoint completion", ErrConflict)
	}
	if transition.TerminalRequestState != string(domain.RequestCompleted) &&
		transition.TerminalRequestState != string(domain.RequestCancelled) &&
		transition.TerminalRequestState != string(domain.RequestFailed) {
		return fmt.Errorf("%w: attempt %s has no terminal request outcome", ErrConflict, attemptID)
	}
	if transition.LatestCheckpointID != "" && transition.LatestCheckpointGeneration >= transition.Generation {
		return fmt.Errorf("%w: a newer checkpoint already owns the session restore point", ErrConflict)
	}
	return nil
}

// CommitCheckpoint atomically makes a portable workspace artifact visible as
// the session restore point and only then makes the Request terminal.
func (s *Store) CommitCheckpoint(
	ctx context.Context,
	nodeID, incarnationID, attemptID, checkpointID string,
	commit CheckpointCommit,
) error {
	if commit.Generation <= 0 || !validSHA256Digest(commit.WorkspaceManifestDigest) ||
		commit.WorkspaceManifestKey != checkpointManifestKey(commit.WorkspaceManifestDigest) ||
		!validSHA256Digest(commit.WorkspaceObjectDigest) ||
		commit.WorkspaceObjectSizeBytes <= 0 {
		return fmt.Errorf("invalid checkpoint commit")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	transition, err := loadCheckpointTransition(ctx, tx, nodeID, incarnationID, attemptID, checkpointID)
	if err != nil {
		return err
	}
	if transition.State == string(domain.CheckpointCommitted) {
		if transition.Generation == commit.Generation &&
			transition.ManifestDigest.String == commit.WorkspaceManifestDigest &&
			transition.ManifestKey.String == commit.WorkspaceManifestKey &&
			transition.ObjectDigest.String == commit.WorkspaceObjectDigest &&
			transition.ObjectSizeBytes.Int64 == commit.WorkspaceObjectSizeBytes {
			return tx.Commit()
		}
		return fmt.Errorf("%w: checkpoint was committed with another artifact", ErrConflict)
	}
	if transition.State != string(domain.CheckpointUploading) {
		return fmt.Errorf("%w: checkpoint is %s", ErrConflict, transition.State)
	}
	if err := validateCheckpointFence(transition, attemptID, commit.Generation); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE checkpoints SET
			state = 'committed', workspace_manifest_digest = $2,
			workspace_manifest_key = $3, workspace_object_digest = $4,
			workspace_object_size_bytes = $5, committed_at = now(),
			failure_code = NULL, failed_at = NULL
		WHERE id = $1`, checkpointID, commit.WorkspaceManifestDigest,
		commit.WorkspaceManifestKey, commit.WorkspaceObjectDigest,
		commit.WorkspaceObjectSizeBytes); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE requests SET state = $2, completed_at = now(), updated_at = now()
		WHERE id = $1`, transition.RequestID, transition.TerminalRequestState); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE execution_attempts SET state = 'stopped', stopped_at = now(), updated_at = now()
		WHERE id = $1`, attemptID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE agent_sessions SET latest_checkpoint_id = $3, active_attempt_id = NULL,
			version = version + 1, updated_at = now()
		WHERE id = $1 AND active_attempt_id = $2`, transition.SessionID, attemptID, checkpointID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return fmt.Errorf("%w: session attempt fence changed", ErrConflict)
	}
	result, err = tx.ExecContext(ctx, `
		UPDATE execution_nodes SET state = CASE WHEN drain_requested_at IS NULL THEN 'ready' ELSE 'draining' END,
			active_attempt_id = NULL, drained_at = CASE WHEN drain_requested_at IS NULL THEN NULL ELSE now() END, updated_at = now()
		WHERE id = $1 AND active_attempt_id = $2`, nodeID, attemptID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return fmt.Errorf("%w: node attempt fence changed", ErrConflict)
	}
	result, err = tx.ExecContext(ctx, `
		UPDATE node_commands SET state = 'completed', completed_at = now(), error = NULL
		WHERE attempt_id = $1 AND kind = 'checkpoint.create'`, attemptID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return fmt.Errorf("%w: checkpoint command is missing", ErrConflict)
	}
	checkpointPayload, _ := json.Marshal(map[string]any{
		"request_id":    transition.RequestID,
		"checkpoint_id": checkpointID,
		"generation":    transition.Generation,
	})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
		VALUES ($1, $2, 'checkpoint.committed', $3)`, transition.SessionID, attemptID, checkpointPayload); err != nil {
		return err
	}
	stoppedPayload, _ := json.Marshal(map[string]any{
		"request_id": transition.RequestID,
		"event":      "run.exited",
	})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
		VALUES ($1, $2, 'attempt.stopped', $3)`, transition.SessionID, attemptID, stoppedPayload); err != nil {
		return err
	}
	return tx.Commit()
}

func validSHA256Digest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}

func checkpointManifestKey(digest string) string {
	return "workspace/manifests/sha256/" + strings.TrimPrefix(digest, "sha256:") + ".json"
}

// FailCheckpoint records a permanent upload failure without replacing the
// previous committed restore point.
func (s *Store) FailCheckpoint(
	ctx context.Context,
	nodeID, incarnationID, attemptID, checkpointID string,
	failure CheckpointFailure,
) error {
	if failure.Generation <= 0 || failure.FailureCode == "" {
		return fmt.Errorf("invalid checkpoint failure")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	transition, err := loadCheckpointTransition(ctx, tx, nodeID, incarnationID, attemptID, checkpointID)
	if err != nil {
		return err
	}
	if transition.State == string(domain.CheckpointFailed) {
		if transition.Generation == failure.Generation && transition.FailureCode.String == failure.FailureCode {
			return tx.Commit()
		}
		return fmt.Errorf("%w: checkpoint was failed with another result", ErrConflict)
	}
	if transition.State != string(domain.CheckpointUploading) {
		return fmt.Errorf("%w: checkpoint is %s", ErrConflict, transition.State)
	}
	if err := validateCheckpointFence(transition, attemptID, failure.Generation); err != nil {
		return err
	}
	return failCheckpointTransaction(ctx, tx, transition, attemptID, checkpointID, failure.FailureCode, false)
}

func failCheckpointTransaction(
	ctx context.Context,
	tx *sql.Tx,
	transition checkpointTransition,
	attemptID, checkpointID, failureCode string,
	nodeOffline bool,
) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE checkpoints SET state = 'failed', failure_code = $2, failed_at = now()
		WHERE id = $1 AND state = 'uploading'`, checkpointID, failureCode); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE requests SET state = 'failed', completed_at = now(), updated_at = now()
		WHERE id = $1 AND state IN ('accepted', 'running', 'waiting_input')`, transition.RequestID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE execution_attempts SET state = 'lost', stopped_at = now(), updated_at = now()
		WHERE id = $1`, attemptID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE agent_sessions SET active_attempt_id = NULL, version = version + 1, updated_at = now()
		WHERE id = $1 AND active_attempt_id = $2`, transition.SessionID, attemptID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return fmt.Errorf("%w: session attempt fence changed", ErrConflict)
	}
	nodeState := "ready"
	if nodeOffline {
		nodeState = "offline"
	}
	result, err = tx.ExecContext(ctx, `
		UPDATE execution_nodes SET state = CASE WHEN $3 = 'offline' THEN 'offline' WHEN drain_requested_at IS NOT NULL THEN 'draining' ELSE 'ready' END,
			active_attempt_id = NULL, drained_at = CASE WHEN $3 <> 'offline' AND drain_requested_at IS NOT NULL THEN now() ELSE drained_at END, updated_at = now()
		WHERE id = $1 AND active_attempt_id = $2`, transition.NodeID, attemptID, nodeState)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return fmt.Errorf("%w: node attempt fence changed", ErrConflict)
	}
	result, err = tx.ExecContext(ctx, `
		UPDATE node_commands SET state = 'failed', completed_at = now(), error = $2
		WHERE attempt_id = $1 AND kind = 'checkpoint.create'`, attemptID, failureCode)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 1 {
		return fmt.Errorf("%w: checkpoint command is missing", ErrConflict)
	}
	failurePayload, _ := json.Marshal(map[string]any{
		"request_id":    transition.RequestID,
		"checkpoint_id": checkpointID,
		"failure_code":  failureCode,
	})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
		VALUES ($1, $2, 'checkpoint.failed', $3)`, transition.SessionID, attemptID, failurePayload); err != nil {
		return err
	}
	lostPayload, _ := json.Marshal(map[string]any{
		"request_id": transition.RequestID,
		"event":      "checkpoint.failed",
	})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
		VALUES ($1, $2, 'attempt.lost', $3)`, transition.SessionID, attemptID, lostPayload); err != nil {
		return err
	}
	return tx.Commit()
}

// ReconcileOneStaleNode fences one active node whose heartbeats have expired.
// It is intentionally one-at-a-time so multiple control-plane replicas can use
// SKIP LOCKED without contending on the whole fleet.
func (s *Store) ReconcileOneStaleNode(ctx context.Context, staleBefore time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var transition checkpointTransition
	var attemptID string
	err = tx.QueryRowContext(ctx, `
		SELECT n.id, a.id, a.session_id, r.id, a.generation, a.state,
		       COALESCE(a.terminal_request_state, ''),
		       COALESCE(s.active_attempt_id, ''), COALESCE(n.active_attempt_id, ''),
		       COALESCE(s.latest_checkpoint_id, ''), COALESCE(latest.generation, 0)
		FROM execution_nodes n
		JOIN execution_attempts a ON a.id = n.active_attempt_id
		JOIN agent_sessions s ON s.id = a.session_id
		JOIN requests r ON r.attempt_id = a.id
		LEFT JOIN checkpoints latest
		  ON latest.id = s.latest_checkpoint_id AND latest.session_id = s.id
		WHERE n.state IN ('busy', 'draining')
		  AND n.active_attempt_id IS NOT NULL
		  AND n.last_heartbeat_at < $1
		ORDER BY n.last_heartbeat_at, n.id
		FOR UPDATE OF n, a, s, r SKIP LOCKED
		LIMIT 1`, staleBefore).Scan(
		&transition.NodeID, &attemptID, &transition.SessionID, &transition.RequestID,
		&transition.Generation, &transition.AttemptState, &transition.TerminalRequestState,
		&transition.SessionActiveAttemptID, &transition.NodeActiveAttemptID,
		&transition.LatestCheckpointID, &transition.LatestCheckpointGeneration,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoWork
	}
	if err != nil {
		return err
	}
	var checkpointID string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM checkpoints
		WHERE attempt_id = $1 AND state = 'uploading'
		FOR UPDATE`, attemptID).Scan(&checkpointID)
	if err == nil {
		return failCheckpointTransaction(ctx, tx, transition, attemptID, checkpointID, "node_heartbeat_expired", true)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE requests SET state = 'failed', completed_at = now(), updated_at = now()
		WHERE id = $1 AND state IN ('accepted', 'running', 'waiting_input')`, transition.RequestID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE execution_attempts SET state = 'lost', stopped_at = now(), updated_at = now()
		WHERE id = $1`, attemptID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE agent_sessions SET active_attempt_id = NULL, version = version + 1, updated_at = now()
		WHERE id = $1 AND active_attempt_id = $2`, transition.SessionID, attemptID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE execution_nodes SET state = 'offline', active_attempt_id = NULL, updated_at = now()
		WHERE id = $1 AND active_attempt_id = $2`, transition.NodeID, attemptID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE node_commands SET state = 'failed', completed_at = now(), error = 'node heartbeat expired'
		WHERE attempt_id = $1 AND state IN ('pending', 'delivered')`, attemptID); err != nil {
		return err
	}
	lostPayload, _ := json.Marshal(map[string]any{
		"request_id": transition.RequestID,
		"event":      "node.heartbeat_expired",
	})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
		VALUES ($1, $2, 'attempt.lost', $3)`, transition.SessionID, attemptID, lostPayload); err != nil {
		return err
	}
	return tx.Commit()
}

// ReconcileOneStaleIdleNode makes the persisted fleet state honest for an idle
// process that stopped heartbeating. Busy/checkpointing nodes use the stronger
// attempt-loss transition above.
func (s *Store) ReconcileOneStaleIdleNode(ctx context.Context, staleBefore time.Time) error {
	result, err := s.db.ExecContext(ctx, `
		WITH candidate AS (
			SELECT id FROM execution_nodes
			WHERE state IN ('ready', 'draining') AND active_attempt_id IS NULL AND last_heartbeat_at < $1
			ORDER BY last_heartbeat_at, id
			FOR UPDATE SKIP LOCKED LIMIT 1
		)
		UPDATE execution_nodes n SET state = 'offline', drained_at = COALESCE(drained_at, now()), updated_at = now()
		FROM candidate WHERE n.id = candidate.id`, staleBefore)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		return ErrNoWork
	}
	return nil
}

// ReconcileOneExpiredRequest stops one active attempt that exceeded the
// administrator-owned execution deadline. The distinct attempt.fail command
// preserves failure semantics; a user-requested attempt.stop remains a
// cancellation.
func (s *Store) ReconcileOneExpiredRequest(ctx context.Context, startedBefore time.Time) error {
	if startedBefore.IsZero() {
		return errors.New("request execution deadline is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var attemptID, sessionID, requestID, nodeID string
	err = tx.QueryRowContext(ctx, `
		SELECT a.id, a.session_id, r.id, a.node_id
		FROM execution_attempts a
		JOIN requests r ON r.attempt_id = a.id
		JOIN agent_sessions s ON s.id = a.session_id
		JOIN execution_nodes n ON n.id = a.node_id
		WHERE a.state = 'running' AND a.started_at < $1
		  AND s.active_attempt_id = a.id AND n.active_attempt_id = a.id
		  AND NOT EXISTS (
			SELECT 1 FROM node_commands c
			WHERE c.attempt_id = a.id AND c.kind IN ('attempt.stop', 'attempt.fail')
		  )
		ORDER BY a.started_at, a.id
		FOR UPDATE OF a, r, s, n SKIP LOCKED
		LIMIT 1`, startedBefore).Scan(&attemptID, &sessionID, &requestID, &nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoWork
	}
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]any{"reason": "maximum_request_runtime_exceeded"})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO node_commands(node_id, attempt_id, kind, payload)
		VALUES ($1, $2, 'attempt.fail', $3)`, nodeID, attemptID, payload); err != nil {
		return err
	}
	lifecyclePayload, _ := json.Marshal(map[string]any{
		"request_id": requestID, "reason": "maximum_request_runtime_exceeded",
	})
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO lifecycle_events(session_id, attempt_id, kind, payload)
		VALUES ($1, $2, 'request.limit_exceeded', $3)`, sessionID, attemptID, lifecyclePayload); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListSessionStreamEvents(ctx context.Context, sessionID string, after int64, limit int) ([]SessionStreamEvent, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT sequence, channel, payload FROM session_stream_events
		WHERE session_id = $1 AND sequence > $2
		ORDER BY sequence LIMIT $3`, sessionID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []SessionStreamEvent
	for rows.Next() {
		var event SessionStreamEvent
		if err := rows.Scan(&event.Sequence, &event.Channel, &event.Payload); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) Ready(ctx context.Context) error { return s.db.PingContext(ctx) }
