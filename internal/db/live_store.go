package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type LiveOptions struct{ ProviderAccountID string }
type LiveStore struct {
	pool     *pgxpool.Pool
	accounts *IdentityStore
	payments *PaymentStore
	journal  recovery.EvidenceJournal
	options  LiveOptions
}

func NewLiveStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore, journal recovery.EvidenceJournal, options LiveOptions) *LiveStore {
	return &LiveStore{pool: pool, accounts: accounts, payments: payments, journal: journal, options: options}
}

type liveCommand struct {
	ID, Kind, ActorID, ResourceKind, ResourceID string
	Payload                                     any
}
type liveOperation struct {
	ID, Kind, ActorID, ResourceKind, ResourceID, State string
	Epoch                                              int64
	Hash, Intent, Result                               []byte
}
type liveIntent struct {
	Epoch               int64           `json:"epoch"`
	OperationID         string          `json:"operation_id"`
	Kind                string          `json:"kind"`
	ActorID             string          `json:"actor_id"`
	ResourceKind        string          `json:"resource_kind"`
	ResourceID          string          `json:"resource_id"`
	RequestHash         string          `json:"request_sha256"`
	Authority           live.Authority  `json:"authority"`
	Request             json.RawMessage `json:"request"`
	CapacityReservation string          `json:"capacity_reservation,omitempty"`
}
type liveResult struct {
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}
type liveAuthorize func(context.Context, pgx.Tx) (live.Authority, error)

var liveBusinessErrors = []struct {
	code string
	err  error
}{
	{"validation", live.ErrValidation}, {"operation_conflict", live.ErrConflict},
	{"not_found", live.ErrNotFound}, {"live_unavailable", live.ErrUnavailable},
	{"permit_expired", live.ErrPermitExpired}, {"permit_consumed", live.ErrPermitConsumed},
	{"registration_pending", live.ErrRegistrationPending}, {"join_unavailable", live.ErrJoinUnavailable},
	{"forbidden", identity.ErrForbidden}, {"session_stale", identity.ErrSessionStale},
	{"security_unavailable", identity.ErrSecurityUnavailable}, {"authentication_required", identity.ErrUnauthenticated},
}

func liveCode(err error) string {
	for _, item := range liveBusinessErrors {
		if errors.Is(err, item.err) {
			return item.code
		}
	}
	return ""
}

func liveCodeError(code string) error {
	if code == "" {
		return nil
	}
	if code == "operation_aborted" {
		return live.ErrConflict
	}
	for _, item := range liveBusinessErrors {
		if item.code == code {
			return item.err
		}
	}
	return live.ErrRecovery
}

var liveName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

const liveColumns = "id,kind,actor_id,resource_kind,resource_id,state,epoch,request_hash,intent_body,result_body"

func scanLive(row pgx.Row) (liveOperation, error) {
	var o liveOperation
	err := row.Scan(&o.ID, &o.Kind, &o.ActorID, &o.ResourceKind, &o.ResourceID, &o.State, &o.Epoch, &o.Hash, &o.Intent, &o.Result)
	return o, err
}
func liveReceipt(o liveOperation) []byte {
	b, _ := json.Marshal(struct {
		Epoch  int64           `json:"epoch"`
		Hash   string          `json:"intent_sha256"`
		Result json.RawMessage `json:"result"`
	}{o.Epoch, hex.EncodeToString(hashBytes(o.Intent)), o.Result})
	return b
}
func hashBytes(b []byte) []byte { h := sha256.Sum256(b); return h[:] }
func livePending(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return checkout.ErrPending
}

func (s *LiveStore) lock(ctx context.Context, tx pgx.Tx) (int64, int64, error) {
	if err := s.accounts.lockGuard(ctx, tx); err != nil {
		return 0, 0, err
	}
	if err := liveAuthorityAnchors(ctx, tx); err != nil {
		return 0, 0, err
	}
	var epoch, revision int64
	if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
		return 0, 0, err
	}
	var held bool
	if err := tx.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil {
		return 0, 0, err
	}
	if held {
		return 0, 0, live.ErrRecovery
	}
	if err := tx.QueryRow(ctx, "SELECT app.lock_live_guard()").Scan(&revision); err != nil {
		return 0, 0, err
	}
	return epoch, revision, nil
}

func checkLiveAuthority(ctx context.Context, tx pgx.Tx, auth liveAuthorize, want live.Authority) error {
	got, err := auth(ctx, tx)
	if err != nil {
		return err
	}
	if got != want {
		return identity.ErrForbidden
	}
	return nil
}
func operationAuthority(o liveOperation) (live.Authority, error) {
	var in liveIntent
	if json.Unmarshal(o.Intent, &in) != nil || in.OperationID != o.ID || in.Kind != o.Kind || in.ActorID != o.ActorID || in.ResourceKind != o.ResourceKind || in.ResourceID != o.ResourceID || in.Epoch != o.Epoch || in.RequestHash != hex.EncodeToString(o.Hash) || in.Authority.AccountID != o.ActorID || in.Authority.Issuer == "" || in.Authority.Subject == "" {
		return live.Authority{}, live.ErrRecovery
	}
	digest := hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), in.Request...))
	if !bytes.Equal(digest, o.Hash) {
		return live.Authority{}, live.ErrRecovery
	}
	return in.Authority, nil
}

// Callbacks perform local SQL only. Independent evidence is verified outside every transaction.
func (s *LiveStore) critical(ctx context.Context, c liveCommand, auth liveAuthorize, reserve func(context.Context, pgx.Tx) error, apply func(context.Context, pgx.Tx) (any, error)) (json.RawMessage, error) {
	if !canonicalID(c.ID) || !canonicalID(c.ActorID) || !canonicalID(c.ResourceID) || !liveName.MatchString(c.Kind) || !liveName.MatchString(c.ResourceKind) || auth == nil || apply == nil {
		return nil, live.ErrValidation
	}
	body, err := json.Marshal(c.Payload)
	if err != nil || len(body) > 64<<10 {
		return nil, live.ErrValidation
	}
	digest := hashBytes(append([]byte(c.Kind+"|"+c.ActorID+"|"+c.ResourceKind+"|"+c.ResourceID+"|"), body...))
	proof, err := s.proof(ctx, c.ID, "")
	if err != nil {
		return nil, err
	}
	op, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveOperation, error) {
		if err := s.checkProof(ctx, tx, proof); err != nil {
			return liveOperation{}, err
		}
		authority, err := auth(ctx, tx)
		if err != nil {
			return liveOperation{}, err
		}
		if authority.AccountID != c.ActorID || authority.Issuer == "" || authority.Subject == "" {
			return liveOperation{}, identity.ErrForbidden
		}
		old, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", c.ID))
		if err == nil {
			if !bytes.Equal(old.Hash, digest) || old.Kind != c.Kind || old.ActorID != c.ActorID || old.ResourceKind != c.ResourceKind || old.ResourceID != c.ResourceID {
				return old, live.ErrConflict
			}
			want, e := operationAuthority(old)
			if e != nil {
				return old, e
			}
			if want != authority {
				return old, identity.ErrForbidden
			}
			return old, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return old, err
		}
		if len(proof.History.Operations) >= 500 {
			return old, live.ErrRecovery
		}
		reservation, err := liveCapacityAdmissionAt(ctx, tx, c, proof.History)
		if err != nil {
			return old, err
		}
		intent, err := json.Marshal(liveIntent{Epoch: proof.History.Epoch, OperationID: c.ID, Kind: c.Kind, ActorID: c.ActorID, ResourceKind: c.ResourceKind, ResourceID: c.ResourceID, RequestHash: hex.EncodeToString(digest), Authority: authority, Request: body, CapacityReservation: reservation})
		if err != nil || len(intent) > 128<<10 {
			return old, live.ErrValidation
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", c.ID, c.Kind, c.ActorID, c.ResourceKind, c.ResourceID, proof.History.Epoch, digest, intent); err != nil {
			return old, err
		}
		if reservation != "" {
			if _, err = tx.Exec(ctx, "INSERT INTO app.live_capacity_charges(operation_id,reservation_id) VALUES($1,$2)", c.ID, reservation); err != nil {
				return old, err
			}
		}
		if reserve != nil {
			if err = reserve(ctx, tx); err != nil {
				return old, err
			}
		}
		if err = checkLiveAuthority(ctx, tx, auth, authority); err != nil {
			return old, err
		}
		return scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", c.ID))
	})
	if err != nil {
		return nil, err
	}
	if op.State == "confirmed" {
		return decodeLive(op)
	}
	if err = s.journal.Record(ctx, recovery.Evidence{OperationID: op.ID, Kind: op.Kind, Stage: "intent", Body: op.Intent}); err != nil {
		return nil, livePending(ctx)
	}
	proof, err = s.proof(ctx, c.ID, "intent")
	if err != nil {
		return nil, err
	}
	op, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveOperation, error) {
		if err := s.checkProof(ctx, tx, proof); err != nil {
			return liveOperation{}, err
		}
		o, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", c.ID))
		if err != nil {
			return o, err
		}
		if o.State != "prepared" {
			return o, nil
		}
		authority, err := operationAuthority(o)
		if err != nil {
			return o, err
		}
		domain, err := tx.Begin(ctx)
		if err != nil {
			return o, err
		}
		value := any(nil)
		err = checkLiveAuthority(ctx, domain, auth, authority)
		if err == nil {
			value, err = apply(ctx, domain)
		}
		if err == nil {
			err = checkLiveAuthority(ctx, domain, auth, authority)
		}
		result := liveResult{}
		if err == nil {
			result.Data, err = json.Marshal(value)
			if err == nil {
				o.Result, err = json.Marshal(result)
			}
			if err == nil && len(liveReceipt(o)) > 128<<10 {
				err = live.ErrValidation
			}
		}
		if err != nil {
			if e := domain.Rollback(ctx); e != nil {
				return o, errors.Join(err, e)
			}
			result = liveResult{Error: liveCode(err)}
			if result.Error == "" {
				return o, err
			}
		} else {
			if err = domain.Commit(ctx); err != nil {
				return o, err
			}
		}
		o.Result, err = json.Marshal(result)
		if err != nil || len(liveReceipt(o)) > 128<<10 {
			return o, live.ErrValidation
		}
		_, err = tx.Exec(ctx, "UPDATE app.live_operations SET state='applied',result_body=$2 WHERE id=$1", o.ID, o.Result)
		o.State = "applied"
		return o, err
	})
	if err != nil {
		return nil, err
	}
	if err = s.confirm(ctx, op); err != nil {
		return nil, err
	}
	// Receipt confirmation may wait on remote storage, so authorize the response afterward.
	proof, err = s.proof(ctx, c.ID, "applied")
	if err != nil {
		return nil, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (json.RawMessage, error) {
		if err := s.checkProof(ctx, tx, proof); err != nil {
			return nil, err
		}
		authority, err := operationAuthority(op)
		if err != nil {
			return nil, err
		}
		if err = checkLiveAuthority(ctx, tx, auth, authority); err != nil {
			return nil, err
		}
		return decodeLive(op)
	})
}
func decodeLive(o liveOperation) (json.RawMessage, error) {
	var r liveResult
	if json.Unmarshal(o.Result, &r) != nil {
		return nil, live.ErrRecovery
	}
	return r.Data, liveCodeError(r.Error)
}
