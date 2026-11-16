package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

// Abandoned intents settle without replay; applied decisions only finish their receipts.
func (s *IdentityStore) ReconcileApplied(ctx context.Context) error {
	if s.journal == nil {
		return identity.ErrRecoveryUnavailable
	}
	if err := s.abortAbandoned(ctx); err != nil {
		return err
	}
	pending, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]operation, error) {
		var epoch int64
		if err := tx.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&epoch); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, "SELECT id,kind,intent_body,result_body FROM app.security_operations WHERE state='applied' ORDER BY created_at LIMIT 20")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		list := []operation{}
		for rows.Next() {
			var o operation
			if err := rows.Scan(&o.ID, &o.Kind, &o.Intent, &o.Result); err != nil {
				return nil, err
			}
			o.Epoch = epoch
			list = append(list, o)
		}
		return list, rows.Err()
	})
	if err != nil {
		return err
	}
	for _, o := range pending {
		var header struct {
			Epoch int64 `json:"epoch"`
		}
		if json.Unmarshal(o.Intent, &header) != nil || header.Epoch != o.Epoch {
			return identity.ErrRecoveryUnavailable
		}
		receipt, _ := json.Marshal(map[string]any{"epoch": o.Epoch, "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(o.Intent)), "result": json.RawMessage(o.Result)})
		if err := s.journal.Record(ctx, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "intent", Body: o.Intent}); err != nil {
			return identity.ErrRecoveryUnavailable
		}
		if err := s.journal.Record(ctx, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: receipt}); err != nil {
			return identity.ErrRecoveryUnavailable
		}
		if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.lockGuard(ctx, tx); err != nil {
				return err
			}
			var epoch int64
			if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
				return err
			}
			if epoch != o.Epoch {
				return identity.ErrRecoveryUnavailable
			}
			var stored []byte
			var state string
			if err := tx.QueryRow(ctx, "SELECT state,result_body FROM app.security_operations WHERE id=$1 FOR UPDATE", o.ID).Scan(&state, &stored); err != nil {
				return err
			}
			if (state != "applied" && state != "confirmed") || !bytes.Equal(stored, o.Result) {
				return identity.ErrRecoveryUnavailable
			}
			if _, err := tx.Exec(ctx, "UPDATE app.security_operations SET state='confirmed',confirmed_at=now() WHERE id=$1 AND state='applied' AND result_body=$2", o.ID, o.Result); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE app.accounts SET security_pending=NULL WHERE security_pending=$1 AND EXISTS(SELECT 1 FROM app.security_operations WHERE id=$1 AND state='confirmed')", o.ID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "UPDATE app.identity_sessions SET security_pending=NULL WHERE security_pending=$1 AND EXISTS(SELECT 1 FROM app.security_operations WHERE id=$1 AND state='confirmed')", o.ID)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *IdentityStore) abortAbandoned(ctx context.Context) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockGuard(ctx, tx); err != nil {
			return err
		}
		var epoch int64
		if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT id,intent_body FROM app.security_operations WHERE state='prepared' AND created_at<clock_timestamp()-interval '2 minutes' ORDER BY created_at LIMIT 20 FOR UPDATE")
		if err != nil {
			return err
		}
		type stale struct {
			id     string
			intent []byte
		}
		intents, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (stale, error) { var v stale; err := r.Scan(&v.id, &v.intent); return v, err })
		if err != nil {
			return err
		}
		result, err := json.Marshal(operationResult{Error: "operation_aborted"})
		if err != nil {
			return err
		}
		for _, v := range intents {
			var header struct {
				Epoch int64 `json:"epoch"`
			}
			if json.Unmarshal(v.intent, &header) != nil || header.Epoch != epoch {
				return identity.ErrRecoveryUnavailable
			}
			if _, err := tx.Exec(ctx, "UPDATE app.security_operations SET state='applied',result_body=$2 WHERE id=$1 AND state='prepared'", v.id, result); err != nil {
				return err
			}
		}
		return nil
	})
}
