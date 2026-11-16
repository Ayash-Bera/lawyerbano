package db

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func liveOperationStatus(o liveOperation, verified bool) (live.Operation, error) {
	out := live.Operation{OperationID: o.ID, Kind: o.Kind, Status: "pending", ResourceID: &o.ResourceID, ResourceKind: &o.ResourceKind}
	if !verified || o.State != "confirmed" {
		return out, nil
	}
	var result liveResult
	if json.Unmarshal(o.Result, &result) != nil {
		return live.Operation{}, live.ErrRecovery
	}
	out.Status = "confirmed"
	if result.Error != "" {
		out.Status = "rejected"
		out.ErrorCode = &result.Error
	}
	return out, nil
}

func (s *LiveStore) Operation(ctx context.Context, session identity.Session, id string) (live.Operation, error) {
	if !canonicalID(id) {
		return live.Operation{}, live.ErrValidation
	}
	proof, historyErr := s.proof(ctx, id, "")
	if ctx.Err() != nil {
		return live.Operation{}, ctx.Err()
	}
	security, err := s.securityProof(ctx)
	if err != nil {
		return live.Operation{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.Operation, error) {
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return live.Operation{}, err
		}
		var epoch, revision int64
		if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
			return live.Operation{}, err
		}
		if err := tx.QueryRow(ctx, "SELECT app.lock_live_guard()").Scan(&revision); err != nil {
			return live.Operation{}, err
		}
		if err := exportSecurityCurrent(ctx, tx, security); err != nil {
			return live.Operation{}, err
		}
		o, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", id))
		if errors.Is(err, pgx.ErrNoRows) {
			return live.Operation{}, live.ErrNotFound
		}
		if err != nil {
			return live.Operation{}, err
		}
		if _, err = operationAuthority(o); err != nil {
			return live.Operation{}, err
		}
		actor, _, err := s.browserActor(ctx, tx, session)
		if err != nil {
			return live.Operation{}, err
		}
		if actor.ID != o.ActorID && actor.Role != "super_admin" && actor.Role != "admin" {
			return live.Operation{}, live.ErrNotFound
		}
		verified := historyErr == nil && epoch == proof.History.Epoch && revision == proof.History.Revision
		if verified {
			if err = exportSecurityCurrent(ctx, tx, proof.Security); err != nil {
				return live.Operation{}, err
			}
		}
		return liveOperationStatus(o, verified)
	})
}
