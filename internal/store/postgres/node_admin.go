package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ampule-project/ampule/internal/capacity"
)

const MaxNodeInventoryRows = 500

func validInfrastructureIdentity(value string) bool {
	return strings.TrimSpace(value) != "" && len(value) <= 128 && !strings.ContainsAny(value, "\r\n\x00")
}

// FenceExecutionNodeTermination persists an exact provider-instance retirement
// decision even when the node has not registered yet. The advisory transaction
// lock is also taken by RegisterNode, preventing the absent-row race that a
// SELECT FOR UPDATE alone cannot close.
func (s *Store) FenceExecutionNodeTermination(ctx context.Context, nodeID, incarnationID, pool, providerInstanceID string) error {
	if !validInfrastructureIdentity(nodeID) || !validInfrastructureIdentity(pool) ||
		!validInfrastructureIdentity(providerInstanceID) || (incarnationID != "" && !validInfrastructureIdentity(incarnationID)) {
		return fmt.Errorf("invalid node termination fence")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, nodeID); err != nil {
		return err
	}
	var existingPool, existingInstance string
	var existingIncarnation sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT pool, provider_instance_id, incarnation_id
		FROM node_retirement_fences WHERE node_id = $1 FOR UPDATE`, nodeID,
	).Scan(&existingPool, &existingInstance, &existingIncarnation)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.ExecContext(ctx, `
			INSERT INTO node_retirement_fences(node_id, pool, provider_instance_id, incarnation_id)
			VALUES ($1, $2, $3, NULLIF($4, ''))`, nodeID, pool, providerInstanceID, incarnationID)
		if err != nil {
			return err
		}
	case err != nil:
		return err
	case existingPool != pool || existingInstance != providerInstanceID ||
		(existingIncarnation.Valid && incarnationID != "" && existingIncarnation.String != incarnationID):
		return fmt.Errorf("%w: node termination fence identity changed", ErrConflict)
	case !existingIncarnation.Valid && incarnationID != "":
		if _, err := tx.ExecContext(ctx, `UPDATE node_retirement_fences SET incarnation_id = $2 WHERE node_id = $1`, nodeID, incarnationID); err != nil {
			return err
		}
	}

	var currentIncarnation, currentPool string
	err = tx.QueryRowContext(ctx, `SELECT incarnation_id, pool FROM execution_nodes WHERE id = $1 FOR UPDATE`, nodeID).Scan(&currentIncarnation, &currentPool)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	expectedIncarnation := incarnationID
	if existingIncarnation.Valid {
		expectedIncarnation = existingIncarnation.String
	}
	if currentPool != pool || (expectedIncarnation != "" && currentIncarnation != expectedIncarnation) {
		return fmt.Errorf("%w: registered node does not match termination fence", ErrConflict)
	}
	if incarnationID == "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE node_retirement_fences
			SET incarnation_id = $2
			WHERE node_id = $1 AND incarnation_id IS NULL`, nodeID, currentIncarnation); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE execution_nodes
		SET state = CASE WHEN state = 'offline' THEN 'offline' ELSE 'draining' END,
		    drain_requested_at = COALESCE(drain_requested_at, now()),
		    termination_requested_at = COALESCE(termination_requested_at, now()),
		    drained_at = CASE WHEN active_attempt_id IS NULL THEN COALESCE(drained_at, now()) ELSE NULL END,
		    updated_at = now()
		WHERE id = $1`, nodeID); err != nil {
		return err
	}
	return tx.Commit()
}

// AuthorizeNodeEnrollment permits normal InService enrollment only before a
// retirement fence exists. A terminating instance may renew credentials only
// for the exact already-registered incarnation that the fence put in draining.
func (s *Store) AuthorizeNodeEnrollment(ctx context.Context, nodeID, incarnationID, pool, providerLifecycle string) error {
	if !validInfrastructureIdentity(nodeID) || !validInfrastructureIdentity(incarnationID) || !validInfrastructureIdentity(pool) {
		return ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, nodeID); err != nil {
		return err
	}
	var fencePool, fenceInstance string
	var fenceIncarnation sql.NullString
	fenceErr := tx.QueryRowContext(ctx, `SELECT pool, provider_instance_id, incarnation_id FROM node_retirement_fences WHERE node_id = $1`, nodeID).
		Scan(&fencePool, &fenceInstance, &fenceIncarnation)
	if providerLifecycle == "InService" {
		if errors.Is(fenceErr, sql.ErrNoRows) {
			return tx.Commit()
		}
		if fenceErr != nil {
			return fenceErr
		}
		return ErrConflict
	}
	if providerLifecycle != "Terminating:Wait" && providerLifecycle != "Terminating:Retained" {
		return ErrConflict
	}
	if fenceErr != nil || fencePool != pool || !fenceIncarnation.Valid || fenceIncarnation.String != incarnationID {
		if fenceErr != nil && !errors.Is(fenceErr, sql.ErrNoRows) {
			return fenceErr
		}
		return ErrConflict
	}
	var state, registeredPool, currentIncarnation string
	err = tx.QueryRowContext(ctx, `SELECT state, pool, incarnation_id FROM execution_nodes WHERE id = $1`, nodeID).
		Scan(&state, &registeredPool, &currentIncarnation)
	if err != nil || state != "draining" || registeredPool != pool || currentIncarnation != incarnationID {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return ErrConflict
	}
	return tx.Commit()
}

func (s *Store) ListExecutionNodes(ctx context.Context, pool string, limit int, targets []capacity.NodeInventoryTarget) (capacity.NodeInventory, error) {
	if !validInfrastructureIdentity(pool) {
		return capacity.NodeInventory{}, fmt.Errorf("invalid execution pool")
	}
	if limit <= 0 || limit > MaxNodeInventoryRows {
		return capacity.NodeInventory{}, fmt.Errorf("node inventory limit must be between 1 and %d", MaxNodeInventoryRows)
	}
	if len(targets) > MaxNodeInventoryRows {
		return capacity.NodeInventory{}, fmt.Errorf("node inventory targets must not exceed %d", MaxNodeInventoryRows)
	}
	seenTargets := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		if !validInfrastructureIdentity(target.NodeID) || (target.IncarnationID != "" && !validInfrastructureIdentity(target.IncarnationID)) {
			return capacity.NodeInventory{}, fmt.Errorf("invalid node inventory target")
		}
		key := target.NodeID + "\x00" + target.IncarnationID
		if _, exists := seenTargets[key]; exists {
			return capacity.NodeInventory{}, fmt.Errorf("duplicate node inventory target")
		}
		seenTargets[key] = struct{}{}
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, incarnation_id, pool, state, active_attempt_id IS NOT NULL,
		       execution_profile->>'revision', registered_at, last_heartbeat_at,
		       drain_requested_at, termination_requested_at
		FROM execution_nodes
		WHERE pool = $1 AND state <> 'offline'
		ORDER BY termination_requested_at DESC NULLS LAST, registered_at DESC, id, incarnation_id
		LIMIT $2 + 1`, pool, limit)
	if err != nil {
		return capacity.NodeInventory{}, fmt.Errorf("query node inventory: %w", err)
	}
	defer rows.Close()
	result := capacity.NodeInventory{Items: make([]capacity.NodeInventoryItem, 0)}
	for rows.Next() {
		var item capacity.NodeInventoryItem
		var drain, termination sql.NullTime
		if err := rows.Scan(
			&item.NodeID, &item.IncarnationID, &item.Pool, &item.State, &item.Active,
			&item.ProfileRevision, &item.RegisteredAt, &item.LastHeartbeatAt, &drain, &termination,
		); err != nil {
			return capacity.NodeInventory{}, err
		}
		item.RegisteredAt = item.RegisteredAt.UTC()
		item.LastHeartbeatAt = item.LastHeartbeatAt.UTC()
		if drain.Valid {
			value := drain.Time.UTC()
			item.DrainRequestedAt = &value
		}
		if termination.Valid {
			value := termination.Time.UTC()
			item.TerminationRequestedAt = &value
		}
		if len(result.Items) == limit {
			result.Truncated = true
			continue
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return capacity.NodeInventory{}, err
	}

	// Recovery targets are read separately from the bounded operational page.
	// This makes every concurrent lifecycle target visible even when more than
	// limit unrelated nodes exist. Truncated still reports that the generic
	// inventory is incomplete, so ordinary placement mutations remain held.
	byIdentity := make(map[string]struct{}, len(result.Items))
	for _, item := range result.Items {
		byIdentity[item.NodeID+"\x00"+item.IncarnationID] = struct{}{}
	}
	if len(targets) == 0 {
		return result, nil
	}
	encodedTargets, err := json.Marshal(targets)
	if err != nil {
		return capacity.NodeInventory{}, fmt.Errorf("encode node inventory targets: %w", err)
	}
	targetRows, err := s.db.QueryContext(ctx, `
		SELECT n.id, n.incarnation_id, n.pool, n.state, n.active_attempt_id IS NOT NULL,
		       n.execution_profile->>'revision', n.registered_at, n.last_heartbeat_at,
		       n.drain_requested_at, n.termination_requested_at
		FROM jsonb_array_elements($2::jsonb) WITH ORDINALITY AS requested(value, ordinal)
		JOIN execution_nodes n
		  ON n.id = requested.value->>'node_id'
		 AND (requested.value->>'incarnation_id' = '' OR n.incarnation_id = requested.value->>'incarnation_id')
		WHERE n.pool = $1
		ORDER BY requested.ordinal`, pool, string(encodedTargets))
	if err != nil {
		return capacity.NodeInventory{}, fmt.Errorf("query targeted node inventory: %w", err)
	}
	defer targetRows.Close()
	for targetRows.Next() {
		var item capacity.NodeInventoryItem
		var drain, termination sql.NullTime
		if err := targetRows.Scan(
			&item.NodeID, &item.IncarnationID, &item.Pool, &item.State, &item.Active,
			&item.ProfileRevision, &item.RegisteredAt, &item.LastHeartbeatAt, &drain, &termination,
		); err != nil {
			return capacity.NodeInventory{}, fmt.Errorf("scan targeted node inventory: %w", err)
		}
		key := item.NodeID + "\x00" + item.IncarnationID
		if _, exists := byIdentity[key]; exists {
			continue
		}
		item.RegisteredAt = item.RegisteredAt.UTC()
		item.LastHeartbeatAt = item.LastHeartbeatAt.UTC()
		if drain.Valid {
			value := drain.Time.UTC()
			item.DrainRequestedAt = &value
		}
		if termination.Valid {
			value := termination.Time.UTC()
			item.TerminationRequestedAt = &value
		}
		result.Items = append(result.Items, item)
		byIdentity[key] = struct{}{}
	}
	if err := targetRows.Err(); err != nil {
		return capacity.NodeInventory{}, fmt.Errorf("read targeted node inventory: %w", err)
	}
	return result, nil
}

// RetireExecutionNode creates a durable retirement tombstone and immediately
// removes the exact incarnation from placement. Repeating the same action is
// idempotent.
func (s *Store) RetireExecutionNode(ctx context.Context, nodeID, incarnationID string) error {
	if !validInfrastructureIdentity(nodeID) || !validInfrastructureIdentity(incarnationID) {
		return fmt.Errorf("invalid node identity")
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE execution_nodes
		SET state = CASE WHEN state = 'offline' THEN 'offline' ELSE 'draining' END,
		    drain_requested_at = COALESCE(drain_requested_at, now()),
		    termination_requested_at = COALESCE(termination_requested_at, now()),
		    drained_at = CASE WHEN active_attempt_id IS NULL THEN COALESCE(drained_at, now()) ELSE NULL END,
		    updated_at = now()
		WHERE id = $1 AND incarnation_id = $2`, nodeID, incarnationID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		return nodeFenceError(ctx, s.db, nodeID, incarnationID)
	}
	return nil
}

// OfflineRetiredExecutionNode marks a retired incarnation offline only after
// its active attempt has left. It cannot be used as a generic node mutation.
func (s *Store) OfflineRetiredExecutionNode(ctx context.Context, nodeID, incarnationID string) error {
	if !validInfrastructureIdentity(nodeID) || !validInfrastructureIdentity(incarnationID) {
		return fmt.Errorf("invalid node identity")
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE execution_nodes
		SET state = 'offline', drained_at = COALESCE(drained_at, now()), updated_at = now()
		WHERE id = $1 AND incarnation_id = $2
		  AND termination_requested_at IS NOT NULL
		  AND state IN ('draining', 'offline')
		  AND active_attempt_id IS NULL`, nodeID, incarnationID)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows != 0 {
		return nil
	}
	var currentIncarnation string
	err = s.db.QueryRowContext(ctx, `SELECT incarnation_id FROM execution_nodes WHERE id = $1`, nodeID).Scan(&currentIncarnation)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if currentIncarnation != incarnationID {
		return fmt.Errorf("%w: execution node %s incarnation is stale", ErrStaleIncarnation, nodeID)
	}
	return ErrConflict
}
