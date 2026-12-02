package cluster

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// SetInstanceClaimHold records that the hold of the claim of instanceID started at heldSince.
func SetInstanceClaimHold(ctx context.Context, tx *sql.Tx, instanceID int64, heldSince time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO instance_claim_holds (instance_id, held_since) VALUES (?, ?)`, instanceID, heldSince.UTC())
	if err != nil {
		return fmt.Errorf("Failed recording the claim hold of instance %d: %w", instanceID, err)
	}

	return nil
}

// GetInstanceClaimHold returns the start of the hold of the claim of instanceID, and false when the instance has no
// hold.
func GetInstanceClaimHold(ctx context.Context, tx *sql.Tx, instanceID int64) (time.Time, bool, error) {
	var heldSince time.Time
	err := tx.QueryRowContext(ctx, `SELECT held_since FROM instance_claim_holds WHERE instance_id = ?`, instanceID).Scan(&heldSince)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}

	if err != nil {
		return time.Time{}, false, fmt.Errorf("Failed reading the claim hold of instance %d: %w", instanceID, err)
	}

	return heldSince, true, nil
}

// GetInstanceClaimHoldOnNode returns the start of the hold of the claim of instanceID, and false when the instance has
// no hold or its row does not name member nodeID.
func GetInstanceClaimHoldOnNode(ctx context.Context, tx *sql.Tx, instanceID int64, nodeID int64) (time.Time, bool, error) {
	var heldSince time.Time
	err := tx.QueryRowContext(ctx, `
SELECT instance_claim_holds.held_since
  FROM instance_claim_holds
  JOIN instances ON instances.id = instance_claim_holds.instance_id
 WHERE instance_claim_holds.instance_id = ? AND instances.node_id = ?`, instanceID, nodeID).Scan(&heldSince)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}

	if err != nil {
		return time.Time{}, false, fmt.Errorf("Failed reading the claim hold of instance %d on member %d: %w", instanceID, nodeID, err)
	}

	return heldSince, true, nil
}

// DeleteInstanceClaimHold deletes the hold of the claim of instanceID.
func DeleteInstanceClaimHold(ctx context.Context, tx *sql.Tx, instanceID int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM instance_claim_holds WHERE instance_id = ?`, instanceID)
	if err != nil {
		return fmt.Errorf("Failed deleting the claim hold of instance %d: %w", instanceID, err)
	}

	return nil
}

// GetNodeClaimHolds returns the start of the hold of each instance whose row names member nodeID, by instance ID.
func GetNodeClaimHolds(ctx context.Context, tx *sql.Tx, nodeID int64) (map[int64]time.Time, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT instance_claim_holds.instance_id, instance_claim_holds.held_since
  FROM instance_claim_holds
  JOIN instances ON instances.id = instance_claim_holds.instance_id
 WHERE instances.node_id = ?`, nodeID)
	if err != nil {
		return nil, fmt.Errorf("Failed reading the claim holds of member %d: %w", nodeID, err)
	}

	defer func() { _ = rows.Close() }()

	holds := map[int64]time.Time{}
	for rows.Next() {
		var instanceID int64
		var heldSince time.Time
		err := rows.Scan(&instanceID, &heldSince)
		if err != nil {
			return nil, fmt.Errorf("Failed reading the claim holds of member %d: %w", nodeID, err)
		}

		holds[instanceID] = heldSince
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("Failed reading the claim holds of member %d: %w", nodeID, err)
	}

	return holds, nil
}
