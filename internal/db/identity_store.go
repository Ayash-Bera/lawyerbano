package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type IdentityStore struct {
	pool    *pgxpool.Pool
	journal recovery.EvidenceJournal
}

func NewIdentityStore(pool *pgxpool.Pool, journal recovery.EvidenceJournal) *IdentityStore {
	return &IdentityStore{pool: pool, journal: journal}
}

type operationResult struct {
	AccountID  string `json:"account_id,omitempty"`
	Revision   uint64 `json:"revision,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Error      string `json:"error,omitempty"`
}
type operation struct {
	ID, Kind, ActorID, TargetID, State string
	Intent, Result                     []byte
	Epoch                              int64
}

func (s *IdentityStore) lockGuard(ctx context.Context, tx pgx.Tx) error {
	var ok bool
	return tx.QueryRow(ctx, "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE").Scan(&ok)
}
func lockAnchors(ctx context.Context, tx pgx.Tx, exclusive bool, ids ...string) error {
	sort.Strings(ids)
	suffix := " FOR SHARE"
	if exclusive {
		suffix = " FOR UPDATE"
	}
	previous := ""
	for _, id := range ids {
		if id == "" || id == previous {
			continue
		}
		previous = id
		var revision uint64
		if err := tx.QueryRow(ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1"+suffix, id).Scan(&revision); err != nil {
			return fmt.Errorf("lock account authority: %w", err)
		}
	}
	return nil
}
func businessCode(err error) string {
	switch {
	case errors.Is(err, identity.ErrSessionStale):
		return "session_stale"
	case errors.Is(err, identity.ErrForbidden):
		return "forbidden"
	case errors.Is(err, identity.ErrEmailConflict):
		return "account_conflict"
	case errors.Is(err, ErrRevision):
		return "revision_conflict"
	case errors.Is(err, ErrLastAdmin):
		return "last_super_admin"
	case errors.Is(err, ErrOperation):
		return "operation_conflict"
	default:
		return ""
	}
}
func codeError(code string) error {
	switch code {
	case "":
		return nil
	case "session_stale":
		return identity.ErrSessionStale
	case "forbidden":
		return identity.ErrForbidden
	case "account_conflict":
		return identity.ErrEmailConflict
	case "revision_conflict":
		return ErrRevision
	case "last_super_admin":
		return ErrLastAdmin
	default:
		return ErrOperation
	}
}

// All external receipt writes occur between short transactions, never under row locks.
func (s *IdentityStore) critical(ctx context.Context, id, kind, actor, target string, payload any, apply func(context.Context, pgx.Tx) (operationResult, error)) (operationResult, error) {
	if s.journal == nil {
		return operationResult{}, identity.ErrRecoveryUnavailable
	}
	if _, err := uuid.Parse(id); err != nil {
		return operationResult{}, ErrOperation
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return operationResult{}, fmt.Errorf("encode security intent: %w", err)
	}
	digest := sha256.Sum256(append([]byte(kind+"|"+actor+"|"+target+"|"), body...))
	op, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (operation, error) {
		if err := s.lockGuard(ctx, tx); err != nil {
			return operation{}, err
		}
		var epoch int64
		if err := tx.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&epoch); err != nil {
			return operation{}, err
		}
		intent, err := json.Marshal(map[string]any{"operation_id": id, "kind": kind, "actor_id": actor, "target_id": target, "epoch": epoch, "request_sha256": hex.EncodeToString(digest[:]), "request": json.RawMessage(body)})
		if err != nil {
			return operation{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.security_operations(id,kind,actor_id,target_id,request_hash,intent_body) VALUES($1,$2,nullif($3,'')::uuid,nullif($4,'')::uuid,$5,$6) ON CONFLICT(id) DO NOTHING`, id, kind, actor, target, digest[:], intent); err != nil {
			return operation{}, err
		}
		o := operation{ID: id, Kind: kind, ActorID: actor, TargetID: target, Epoch: epoch}
		var stored []byte
		if err := tx.QueryRow(ctx, "SELECT request_hash,intent_body,state,result_body FROM app.security_operations WHERE id=$1 FOR UPDATE", id).Scan(&stored, &o.Intent, &o.State, &o.Result); err != nil {
			return o, err
		}
		if hex.EncodeToString(stored) != hex.EncodeToString(digest[:]) {
			return o, ErrOperation
		}
		return o, nil
	})
	if err != nil {
		return operationResult{}, fmt.Errorf("prepare security operation: %w", err)
	}
	decode := func() (operationResult, error) {
		var r operationResult
		if err := json.Unmarshal(op.Result, &r); err != nil {
			return r, identity.ErrRecoveryUnavailable
		}
		return r, codeError(r.Error)
	}
	if op.State == "confirmed" {
		return decode()
	}
	if err := s.journal.Record(ctx, recovery.Evidence{OperationID: id, Stage: "intent", Kind: kind, Body: op.Intent}); err != nil {
		return operationResult{}, identity.ErrRecoveryUnavailable
	}
	if op.State == "prepared" {
		result, applyErr := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]byte, error) {
			if err := s.lockGuard(ctx, tx); err != nil {
				return nil, err
			}
			var state string
			var result []byte
			if err := tx.QueryRow(ctx, "SELECT state,result_body FROM app.security_operations WHERE id=$1 FOR UPDATE", id).Scan(&state, &result); err != nil {
				return nil, err
			}
			if state != "prepared" {
				return result, nil
			}
			if err := lockAnchors(ctx, tx, true, actor, target); err != nil {
				return nil, err
			}
			r, err := apply(ctx, tx)
			if err != nil {
				return nil, err
			}
			result, err = json.Marshal(r)
			if err != nil {
				return nil, err
			}
			_, err = tx.Exec(ctx, "UPDATE app.security_operations SET state='applied',result_body=$2 WHERE id=$1", id, result)
			return result, err
		})
		if applyErr != nil {
			code := businessCode(applyErr)
			if code == "" {
				return operationResult{}, fmt.Errorf("apply security operation: %w", errors.Join(identity.ErrRecoveryUnavailable, applyErr))
			}
			result, _ = json.Marshal(operationResult{Error: code})
			if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "UPDATE app.security_operations SET state='applied',result_body=$2 WHERE id=$1 AND state='prepared'", id, result)
				return err
			}); err != nil {
				return operationResult{}, identity.ErrRecoveryUnavailable
			}
		}
		op.Result = result
	}
	receipt, _ := json.Marshal(map[string]any{"epoch": op.Epoch, "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(op.Intent)), "result": json.RawMessage(op.Result)})
	if err := s.journal.Record(ctx, recovery.Evidence{OperationID: id, Stage: "applied", Kind: kind, Body: receipt}); err != nil {
		return operationResult{}, identity.ErrRecoveryUnavailable
	}
	if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockGuard(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.security_operations SET state='confirmed',confirmed_at=now() WHERE id=$1 AND state='applied'", id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.accounts SET security_pending=NULL WHERE security_pending=$1", id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE app.identity_sessions SET security_pending=NULL WHERE security_pending=$1", id)
		return err
	}); err != nil {
		return operationResult{}, identity.ErrRecoveryUnavailable
	}
	return decode()
}

func (s *IdentityStore) PutTransaction(ctx context.Context, t identity.Transaction) error {
	if s.journal == nil {
		return identity.ErrRecoveryUnavailable
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO app.login_transactions(state_hash,browser_hash,nonce,verifier,return_path,expires_at) VALUES($1,$2,$3,$4,$5,$6)`, t.StateHash[:], t.BrowserHash[:], t.Nonce, t.Verifier, t.ReturnPath, t.ExpiresAt)
		return err
	})
}
func (s *IdentityStore) TakeTransaction(ctx context.Context, state, browser identity.Digest, now time.Time) (identity.Transaction, error) {
	t, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (identity.Transaction, error) {
		var t identity.Transaction
		var hash []byte
		err := tx.QueryRow(ctx, `DELETE FROM app.login_transactions WHERE state_hash=$1 RETURNING browser_hash,nonce,verifier,return_path,expires_at`, state[:]).Scan(&hash, &t.Nonce, &t.Verifier, &t.ReturnPath, &t.ExpiresAt)
		copy(t.BrowserHash[:], hash)
		t.StateHash = state
		return t, err
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (t.BrowserHash != browser || !now.Before(t.ExpiresAt)) {
		return identity.Transaction{}, identity.ErrTransaction
	}
	return t, err
}

var ErrRevision = errors.New("account revision conflict")
var ErrLastAdmin = errors.New("last super admin is protected")
var ErrOperation = errors.New("security operation conflict")
