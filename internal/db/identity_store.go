package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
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
	AccountID     string                 `json:"account_id,omitempty"`
	Revision      uint64                 `json:"revision,omitempty"`
	SessionID     string                 `json:"session_id,omitempty"`
	Generation    uint64                 `json:"generation,omitempty"`
	Error         string                 `json:"error,omitempty"`
	Grant         *grantEvidence         `json:"grant,omitempty"`
	ResourceType  string                 `json:"resource_type,omitempty"`
	ResourceID    string                 `json:"resource_id,omitempty"`
	Catalogue     json.RawMessage        `json:"catalogue,omitempty"`
	PasswordFloor *passwordFloorEvidence `json:"password_floor,omitempty"`
}
type grantEvidence struct {
	ID        string     `json:"id"`
	GrantorID string     `json:"grantor_id"`
	GranteeID string     `json:"grantee_id"`
	Action    string     `json:"action"`
	ScopeKind string     `json:"scope_kind"`
	ScopeID   string     `json:"scope_id"`
	StartsAt  time.Time  `json:"starts_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}
type operation struct {
	ID, Kind, ActorID, TargetID, State string
	Intent, Result, Hash               []byte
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
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock account authority: %w", err)
		}
	}
	return nil
}
func businessCode(err error) string {
	switch {
	case errors.Is(err, catalog.ErrPublicationBlocked):
		return "publication_blocked"
	case errors.Is(err, identity.ErrSessionStale):
		return "session_stale"
	case errors.Is(err, identity.ErrForbidden):
		return "forbidden"
	case errors.Is(err, identity.ErrSecurityUnavailable):
		return "security_unavailable"
	case errors.Is(err, identity.ErrUnauthenticated):
		return "authentication_required"
	case errors.Is(err, identity.ErrEmailConflict):
		return "account_conflict"
	case errors.Is(err, ErrRevision):
		return "revision_conflict"
	case errors.Is(err, ErrLastAdmin):
		return "last_super_admin"
	case errors.Is(err, ErrOperation):
		return "operation_conflict"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	default:
		return ""
	}
}
func codeError(code string) error {
	switch code {
	case "publication_blocked":
		return catalog.ErrPublicationBlocked
	case "":
		return nil
	case "session_stale":
		return identity.ErrSessionStale
	case "forbidden":
		return identity.ErrForbidden
	case "security_unavailable":
		return identity.ErrSecurityUnavailable
	case "authentication_required":
		return identity.ErrUnauthenticated
	case "account_conflict":
		return identity.ErrEmailConflict
	case "revision_conflict":
		return ErrRevision
	case "last_super_admin":
		return ErrLastAdmin
	case "not_found":
		return ErrNotFound
	default:
		return ErrOperation
	}
}

// All external receipt writes occur between short transactions, never under row locks.
func (s *IdentityStore) critical(ctx context.Context, id, kind, actor, target string, payload any, apply func(context.Context, pgx.Tx) (operationResult, error)) (operationResult, error) {
	return s.criticalWithAuthority(ctx, id, kind, actor, target, payload, apply, nil)
}

func (s *IdentityStore) criticalWithAuthority(ctx context.Context, id, kind, actor, target string, payload any, apply func(context.Context, pgx.Tx) (operationResult, error), authorize func(context.Context, pgx.Tx) error) (operationResult, error) {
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
	if len(body) > 128<<10 {
		return operationResult{}, ErrOperation
	}
	digest := sha256.Sum256(append([]byte(kind+"|"+actor+"|"+target+"|"), body...))
	var proof securityProof
	if authorize != nil {
		proof, err = s.prepareSecurityProof(ctx, id)
		if err != nil {
			return operationResult{}, err
		}
	}
	op, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (operation, error) {
		if err := s.lockGuard(ctx, tx); err != nil {
			return operation{}, err
		}
		epoch, err := securityEpochAt(ctx, tx)
		if err != nil {
			return operation{}, err
		}
		if authorize != nil {
			if err := checkSecurityProofCurrent(ctx, tx, proof); err != nil {
				return operation{}, err
			}
			if err := authorize(ctx, tx); err != nil {
				return operation{}, err
			}
		}
		var present bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.security_operations WHERE id=$1)", id).Scan(&present); err != nil {
			return operation{}, err
		}
		if !present {
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM (SELECT id FROM app.security_operations LIMIT 501) bounded").Scan(&count); err != nil {
				return operation{}, err
			}
			if count >= 500 {
				return operation{}, identity.ErrRecoveryUnavailable
			}
		}
		intent, err := encodeSecurityIntent(id, kind, actor, target, epoch, digest, body)
		if err != nil {
			return operation{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.security_operations(id,kind,actor_id,target_id,request_hash,intent_body) VALUES($1,$2,nullif($3,'')::uuid,nullif($4,'')::uuid,$5,$6) ON CONFLICT(id) DO NOTHING`, id, kind, actor, target, digest[:], intent); err != nil {
			return operation{}, err
		}
		o, err := scanSecurityOriginal(tx.QueryRow(ctx, "SELECT "+boundedSecurityColumns+" FROM app.security_operations WHERE id=$1 FOR UPDATE", id))
		if err != nil {
			return o, err
		}
		if !bytes.Equal(o.Hash, digest[:]) || o.Kind != kind || o.ActorID != actor || o.TargetID != target || !bytes.Equal(o.Intent, intent) {
			return o, ErrOperation
		}
		if o.Epoch != epoch {
			return o, identity.ErrRecoveryUnavailable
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
	if authorize != nil {
		proof, err = s.advanceSecurityProof(ctx, proof, op)
		if err != nil {
			return operationResult{}, err
		}
	}
	if op.State == "prepared" {
		result, applyErr := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]byte, error) {
			if err := s.lockGuard(ctx, tx); err != nil {
				return nil, err
			}
			epoch, err := securityEpochAt(ctx, tx)
			if err != nil {
				return nil, err
			}
			if epoch != op.Epoch {
				return nil, identity.ErrRecoveryUnavailable
			}
			if authorize != nil {
				if err := checkSecurityProofCurrent(ctx, tx, proof); err != nil {
					return nil, err
				}
				if err := authorize(ctx, tx); err != nil {
					return nil, err
				}
			}
			current, err := scanSecurityOriginal(tx.QueryRow(ctx, "SELECT "+boundedSecurityColumns+" FROM app.security_operations WHERE id=$1 FOR UPDATE", id))
			if err != nil {
				return nil, err
			}
			if !sameSecurityMetadata(current, op) {
				return nil, identity.ErrRecoveryUnavailable
			}
			if current.State != "prepared" {
				return current.Result, nil
			}
			domain, err := tx.Begin(ctx)
			if err != nil {
				return nil, err
			}
			var r operationResult
			applyErr := lockAnchors(ctx, domain, true, actor, target)
			if applyErr == nil {
				r, applyErr = apply(ctx, domain)
			}
			if applyErr != nil {
				if err := domain.Rollback(ctx); err != nil {
					return nil, errors.Join(applyErr, err)
				}
				code := businessCode(applyErr)
				if code == "" {
					return nil, applyErr
				}
				r = operationResult{Error: code}
			} else if err := domain.Commit(ctx); err != nil {
				return nil, err
			}
			result, err := json.Marshal(r)
			if err != nil {
				return nil, err
			}
			candidate := op
			candidate.Result = result
			if !boundedSecurityResult(candidate) {
				return nil, ErrOperation
			}
			_, err = tx.Exec(ctx, "UPDATE app.security_operations SET state='applied',result_body=$2 WHERE id=$1", id, result)
			return result, err
		})
		if applyErr != nil {
			return operationResult{}, fmt.Errorf("apply security operation: %w", errors.Join(identity.ErrRecoveryUnavailable, applyErr))
		}
		op.Result = result
	}
	op.State = "applied"
	receipt := securityReceipt(op)
	if err := s.journal.Record(ctx, recovery.Evidence{OperationID: id, Stage: "applied", Kind: kind, Body: receipt}); err != nil {
		return operationResult{}, identity.ErrRecoveryUnavailable
	}
	if authorize != nil {
		proof, err = s.advanceSecurityProof(ctx, proof, op)
		if err != nil {
			return operationResult{}, err
		}
	}
	if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockGuard(ctx, tx); err != nil {
			return err
		}
		epoch, err := securityEpochAt(ctx, tx)
		if err != nil {
			return err
		}
		if epoch != op.Epoch {
			return identity.ErrRecoveryUnavailable
		}
		if authorize != nil {
			if err := checkSecurityProofCurrent(ctx, tx, proof); err != nil {
				return err
			}
			if err := authorize(ctx, tx); err != nil {
				return err
			}
		}
		current, err := scanSecurityOriginal(tx.QueryRow(ctx, "SELECT "+boundedSecurityColumns+" FROM app.security_operations WHERE id=$1 FOR UPDATE", id))
		if err != nil {
			return err
		}
		expected := op
		expected.State = current.State
		if (current.State != "applied" && current.State != "confirmed") || !sameRecoveryHistory(current, expected) {
			return identity.ErrRecoveryUnavailable
		}
		if _, err := tx.Exec(ctx, "UPDATE app.security_operations SET state='confirmed',confirmed_at=now() WHERE id=$1 AND state='applied'", id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.accounts SET security_pending=NULL WHERE security_pending=$1", id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE app.identity_sessions SET security_pending=NULL WHERE security_pending=$1", id)
		return err
	}); err != nil {
		return operationResult{}, identity.ErrRecoveryUnavailable
	}
	op.State = "confirmed"
	if authorize != nil {
		proof, err = s.advanceSecurityProof(ctx, proof, op)
		if err != nil {
			return operationResult{}, err
		}
		if err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.lockGuard(ctx, tx); err != nil {
				return err
			}
			_, err := securityEpochAt(ctx, tx)
			if err != nil {
				return err
			}
			if err := checkSecurityProofCurrent(ctx, tx, proof); err != nil {
				return err
			}
			return authorize(ctx, tx)
		}); err != nil {
			return operationResult{}, err
		}
	}
	return decode()
}

func (s *IdentityStore) PutTransaction(ctx context.Context, t identity.Transaction) error {
	if s.journal == nil {
		return identity.ErrRecoveryUnavailable
	}
	var proof securityProof
	var err error
	var originalID, originalGeneration, originalIssuer, originalSubject any
	if t.Reauthentication != nil {
		binding := *t.Reauthentication
		t.Reauthentication = &binding
		if !validReauthentication(t.Reauthentication) {
			return identity.ErrTransaction
		}
		proof, err = s.prepareSecurityProof(ctx, "")
		if err != nil {
			return err
		}
		originalID, originalGeneration, originalIssuer, originalSubject = binding.SessionID, int64(binding.Generation), binding.Key.Issuer, binding.Key.Subject
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockGuard(ctx, tx); err != nil {
			return err
		}
		if _, err := securityEpochAt(ctx, tx); err != nil {
			return err
		}
		if t.Reauthentication != nil {
			if err := checkSecurityProofCurrent(ctx, tx, proof); err != nil {
				return err
			}
			if _, err := reauthenticationAt(ctx, tx, t.Reauthentication); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO app.login_transactions(state_hash,browser_hash,nonce,verifier,return_path,expires_at,reauthentication_session_id,reauthentication_generation,reauthentication_issuer,reauthentication_subject) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, t.StateHash[:], t.BrowserHash[:], t.Nonce, t.Verifier, t.ReturnPath, t.ExpiresAt, originalID, originalGeneration, originalIssuer, originalSubject)
		return err
	})
}
func (s *IdentityStore) TakeTransaction(ctx context.Context, state, browser identity.Digest, now time.Time) (identity.Transaction, error) {
	t, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (identity.Transaction, error) {
		var t identity.Transaction
		var hash []byte
		var originalID, originalIssuer, originalSubject *string
		var originalGeneration *int64
		err := tx.QueryRow(ctx, `DELETE FROM app.login_transactions WHERE state_hash=$1 RETURNING browser_hash,nonce,verifier,return_path,expires_at,reauthentication_session_id,reauthentication_generation,reauthentication_issuer,reauthentication_subject`, state[:]).Scan(&hash, &t.Nonce, &t.Verifier, &t.ReturnPath, &t.ExpiresAt, &originalID, &originalGeneration, &originalIssuer, &originalSubject)
		if originalID != nil || originalGeneration != nil || originalIssuer != nil || originalSubject != nil {
			t.Reauthentication = &identity.ReauthenticationBinding{}
			if originalID != nil && originalGeneration != nil && *originalGeneration > 0 && originalIssuer != nil && originalSubject != nil {
				t.Reauthentication = &identity.ReauthenticationBinding{SessionID: *originalID, Generation: uint64(*originalGeneration), Key: identity.Key{Issuer: *originalIssuer, Subject: *originalSubject}}
			}
		}
		copy(t.BrowserHash[:], hash)
		t.StateHash = state
		return t, err
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (t.BrowserHash != browser || !now.Before(t.ExpiresAt) || (t.Reauthentication != nil && !validReauthentication(t.Reauthentication))) {
		return identity.Transaction{}, identity.ErrTransaction
	}
	return t, err
}

var ErrRevision = errors.New("account revision conflict")
var ErrLastAdmin = errors.New("last super admin is protected")
var ErrOperation = errors.New("security operation conflict")
var ErrNotFound = errors.New("account not found")
