package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/ampule-project/ampule/internal/capacity"
)

type capacityKey struct {
	pool    string
	profile string
}

func (s *Store) CapacitySnapshot(ctx context.Context) (capacity.Snapshot, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return capacity.Snapshot{}, err
	}
	defer tx.Rollback()

	generatedAt := time.Now().UTC()
	items := make(map[capacityKey]*capacity.Demand)
	itemFor := func(pool, profile string) *capacity.Demand {
		key := capacityKey{pool: pool, profile: profile}
		if existing := items[key]; existing != nil {
			return existing
		}
		item := &capacity.Demand{ExecutionPool: pool, ExecutionProfile: profile}
		items[key] = item
		return item
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT s.execution_pool,
		       COALESCE(NULLIF(s.execution_profile->>'revision', ''), $1),
		       count(*), min(r.created_at)
		FROM requests r
		JOIN agent_sessions s ON s.id = r.session_id
		WHERE r.state = 'accepted' AND r.attempt_id IS NULL AND s.state = 'active'
		GROUP BY 1, 2`, capacity.UnassignedProfile)
	if err != nil {
		return capacity.Snapshot{}, fmt.Errorf("query queued demand: %w", err)
	}
	for rows.Next() {
		var pool, profile string
		var count int64
		var oldest time.Time
		if err := rows.Scan(&pool, &profile, &count, &oldest); err != nil {
			rows.Close()
			return capacity.Snapshot{}, err
		}
		item := itemFor(pool, profile)
		item.QueuedRequests = count
		oldest = oldest.UTC()
		item.OldestQueuedAt = &oldest
	}
	if err := rows.Close(); err != nil {
		return capacity.Snapshot{}, err
	}
	if err := rows.Err(); err != nil {
		return capacity.Snapshot{}, err
	}

	rows, err = tx.QueryContext(ctx, `
		SELECT s.execution_pool,
		       COALESCE(NULLIF(a.execution_profile->>'revision', ''), $1),
		       a.state, count(*)
		FROM execution_attempts a
		JOIN agent_sessions s ON s.id = a.session_id
		WHERE a.state IN ('provisioning', 'booting', 'running', 'checkpointing')
		GROUP BY 1, 2, 3`, capacity.UnassignedProfile)
	if err != nil {
		return capacity.Snapshot{}, fmt.Errorf("query active attempts: %w", err)
	}
	for rows.Next() {
		var pool, profile, state string
		var count int64
		if err := rows.Scan(&pool, &profile, &state, &count); err != nil {
			rows.Close()
			return capacity.Snapshot{}, err
		}
		attempts := &itemFor(pool, profile).Attempts
		switch state {
		case "provisioning":
			attempts.Provisioning = count
		case "booting":
			attempts.Booting = count
		case "running":
			attempts.Running = count
		case "checkpointing":
			attempts.Checkpointing = count
		}
	}
	if err := rows.Close(); err != nil {
		return capacity.Snapshot{}, err
	}
	if err := rows.Err(); err != nil {
		return capacity.Snapshot{}, err
	}

	rows, err = tx.QueryContext(ctx, `
		SELECT pool,
		       COALESCE(NULLIF(execution_profile->>'revision', ''), $1),
		       state, count(*),
		       COALESCE(sum(GREATEST((capacity->>'max_microvms')::bigint, 0)), 0)
		FROM execution_nodes
		GROUP BY 1, 2, 3`, capacity.UnassignedProfile)
	if err != nil {
		return capacity.Snapshot{}, fmt.Errorf("query node capacity: %w", err)
	}
	for rows.Next() {
		var pool, profile, state string
		var count, slots int64
		if err := rows.Scan(&pool, &profile, &state, &count, &slots); err != nil {
			rows.Close()
			return capacity.Snapshot{}, err
		}
		item := itemFor(pool, profile)
		if state != "offline" {
			item.RegisteredSlots += slots
		}
		switch state {
		case "ready":
			item.Nodes.Ready = count
			item.ImmediatelyEligibleSlots += slots
		case "busy":
			item.Nodes.Busy = count
		case "draining":
			item.Nodes.Draining = count
		case "offline":
			item.Nodes.Offline = count
		}
	}
	if err := rows.Close(); err != nil {
		return capacity.Snapshot{}, err
	}
	if err := rows.Err(); err != nil {
		return capacity.Snapshot{}, err
	}

	if err := tx.Commit(); err != nil {
		return capacity.Snapshot{}, err
	}
	result := capacity.Snapshot{GeneratedAt: generatedAt, Items: make([]capacity.Demand, 0, len(items))}
	for _, item := range items {
		result.Items = append(result.Items, *item)
	}
	sort.Slice(result.Items, func(i, j int) bool {
		if result.Items[i].ExecutionPool != result.Items[j].ExecutionPool {
			return result.Items[i].ExecutionPool < result.Items[j].ExecutionPool
		}
		return result.Items[i].ExecutionProfile < result.Items[j].ExecutionProfile
	})
	return result, nil
}

func (s *Store) LifecycleDurations(ctx context.Context) ([]capacity.PhaseDuration, error) {
	rows, err := s.db.QueryContext(ctx, `
		WITH durations AS (
			SELECT s.execution_pool AS pool,
			       COALESCE(NULLIF(a.execution_profile->>'revision', ''), $1) AS profile,
			       'queue'::text AS phase,
			       EXTRACT(epoch FROM (a.created_at - r.created_at))::double precision AS seconds
			FROM requests r JOIN execution_attempts a ON a.id = r.attempt_id
			JOIN agent_sessions s ON s.id = r.session_id
			UNION ALL
			SELECT s.execution_pool, COALESCE(NULLIF(a.execution_profile->>'revision', ''), $1),
			       'provisioning', EXTRACT(epoch FROM (a.started_at - a.created_at))::double precision
			FROM execution_attempts a JOIN agent_sessions s ON s.id = a.session_id
			WHERE a.started_at IS NOT NULL
			UNION ALL
			SELECT s.execution_pool, COALESCE(NULLIF(a.execution_profile->>'revision', ''), $1),
			       'execution', EXTRACT(epoch FROM (a.terminal_received_at - a.started_at))::double precision
			FROM execution_attempts a JOIN agent_sessions s ON s.id = a.session_id
			WHERE a.started_at IS NOT NULL AND a.terminal_received_at IS NOT NULL
			UNION ALL
			SELECT s.execution_pool, COALESCE(NULLIF(a.execution_profile->>'revision', ''), $1),
			       'checkpoint', EXTRACT(epoch FROM (COALESCE(c.committed_at, c.failed_at) - c.created_at))::double precision
			FROM checkpoints c JOIN execution_attempts a ON a.id = c.attempt_id
			JOIN agent_sessions s ON s.id = c.session_id
			WHERE c.committed_at IS NOT NULL OR c.failed_at IS NOT NULL
			UNION ALL
			SELECT s.execution_pool, COALESCE(NULLIF(a.execution_profile->>'revision', ''), $1),
			       'request_total', EXTRACT(epoch FROM (r.completed_at - r.created_at))::double precision
			FROM requests r JOIN execution_attempts a ON a.id = r.attempt_id
			JOIN agent_sessions s ON s.id = r.session_id
			WHERE r.completed_at IS NOT NULL
		), valid AS (
			SELECT * FROM durations WHERE seconds >= 0
		)
		SELECT pool, profile, phase, count(*), COALESCE(sum(seconds), 0),
		       count(*) FILTER (WHERE seconds <= 0.1),
		       count(*) FILTER (WHERE seconds <= 0.25),
		       count(*) FILTER (WHERE seconds <= 0.5),
		       count(*) FILTER (WHERE seconds <= 1),
		       count(*) FILTER (WHERE seconds <= 2.5),
		       count(*) FILTER (WHERE seconds <= 5),
		       count(*) FILTER (WHERE seconds <= 10),
		       count(*) FILTER (WHERE seconds <= 30),
		       count(*) FILTER (WHERE seconds <= 60),
		       count(*) FILTER (WHERE seconds <= 120),
		       count(*) FILTER (WHERE seconds <= 300),
		       count(*) FILTER (WHERE seconds <= 600)
		FROM valid GROUP BY pool, profile, phase ORDER BY pool, profile, phase`, capacity.UnassignedProfile)
	if err != nil {
		return nil, fmt.Errorf("query lifecycle durations: %w", err)
	}
	defer rows.Close()
	var result []capacity.PhaseDuration
	for rows.Next() {
		entry := capacity.PhaseDuration{Buckets: make(map[float64]uint64, len(capacity.DurationBuckets))}
		counts := make([]uint64, len(capacity.DurationBuckets))
		destinations := []any{&entry.ExecutionPool, &entry.ExecutionProfile, &entry.Phase, &entry.Count, &entry.SumSeconds}
		for index := range counts {
			destinations = append(destinations, &counts[index])
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, err
		}
		for index, upperBound := range capacity.DurationBuckets {
			entry.Buckets[upperBound] = counts[index]
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}
