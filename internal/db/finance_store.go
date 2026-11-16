package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PaymentOptions struct {
	MerchantContext, KeyID string
	MaximumPaise           int64
}
type PaymentStore struct {
	pool     *pgxpool.Pool
	accounts *IdentityStore
	journal  recovery.EvidenceJournal
	options  PaymentOptions
}

func NewPaymentStore(pool *pgxpool.Pool, accounts *IdentityStore, journal recovery.EvidenceJournal, options PaymentOptions) *PaymentStore {
	return &PaymentStore{pool, accounts, journal, options}
}

type financialResult struct {
	Error string          `json:"error,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}
type financialOperation struct {
	ID, Kind, ActorID, OrderID, State string
	Epoch                             int64
	Intent, Result, Hash              []byte
}
type financialHistory struct {
	Epoch, Revision int64
	Records         []recovery.Evidence
}

func canonicalID(v string) bool {
	id, err := uuid.Parse(v)
	return err == nil && id != uuid.Nil && id.String() == v
}
func financeCode(err error) string {
	if errors.Is(err, finance.ErrRefundState) {
		return "refund_state_conflict"
	}
	if errors.Is(err, finance.ErrRefundBalance) {
		return "insufficient_refund_balance"
	}
	if errors.Is(err, finance.ErrRefundEvidence) {
		return "refund_evidence_unavailable"
	}
	for _, v := range []struct {
		err  error
		code string
	}{{checkout.ErrNotFound, "not_found"}, {checkout.ErrConflict, "operation_conflict"}, {checkout.ErrQuoteExpired, "quote_expired"}, {checkout.ErrOfferChanged, "offer_changed"}, {checkout.ErrPurchaseExists, "purchase_exists"}, {checkout.ErrUnavailable, "checkout_unavailable"}, {checkout.ErrValidation, "validation"}} {
		if errors.Is(err, v.err) {
			return v.code
		}
	}
	return businessCode(err)
}
func financeError(code string) error {
	switch code {
	case "":
		return nil
	case "not_found":
		return checkout.ErrNotFound
	case "refund_state_conflict":
		return finance.ErrRefundState
	case "insufficient_refund_balance":
		return finance.ErrRefundBalance
	case "refund_evidence_unavailable":
		return finance.ErrRefundEvidence
	case "quote_expired":
		return checkout.ErrQuoteExpired
	case "offer_changed":
		return checkout.ErrOfferChanged
	case "purchase_exists":
		return checkout.ErrPurchaseExists
	case "checkout_unavailable":
		return checkout.ErrUnavailable
	case "validation":
		return checkout.ErrValidation
	case "operation_conflict", "operation_aborted":
		return checkout.ErrConflict
	default:
		return codeError(code)
	}
}
func (s *PaymentStore) lock(ctx context.Context, tx pgx.Tx) (int64, int64, error) {
	if err := s.accounts.lockGuard(ctx, tx); err != nil {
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
		return 0, 0, checkout.ErrRecovery
	}
	if err := tx.QueryRow(ctx, "SELECT revision FROM app.financial_guard WHERE singleton FOR UPDATE").Scan(&revision); err != nil {
		return 0, 0, err
	}
	var conflict bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.payment_events WHERE conflict)").Scan(&conflict); err != nil {
		return 0, 0, err
	}
	if conflict {
		return 0, 0, checkout.ErrRecovery
	}
	return epoch, revision, nil
}
func bumpFinance(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "UPDATE app.financial_guard SET revision=revision+1 WHERE singleton")
	return err
}
func financeReceipt(o financialOperation) []byte {
	b, _ := json.Marshal(map[string]any{"epoch": o.Epoch, "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(o.Intent)), "result": json.RawMessage(o.Result)})
	return b
}
func scanFinancial(row pgx.Row) (financialOperation, error) {
	var o financialOperation
	err := row.Scan(&o.ID, &o.Kind, &o.ActorID, &o.OrderID, &o.Epoch, &o.Hash, &o.Intent, &o.Result, &o.State)
	return o, err
}

const financialColumns = "id,kind,coalesce(actor_id::text,''),coalesce(order_id::text,''),epoch,request_hash,intent_body,result_body,state"

func (s *PaymentStore) history(ctx context.Context) (financialHistory, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (financialHistory, error) {
		h := financialHistory{}
		var held bool
		if err := tx.QueryRow(ctx, "SELECT epoch,held,(SELECT revision FROM app.financial_guard WHERE singleton) FROM app.recovery_barrier WHERE singleton").Scan(&h.Epoch, &held, &h.Revision); err != nil {
			return h, err
		}
		if held {
			return h, checkout.ErrRecovery
		}
		var eventConflict bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.payment_events WHERE conflict)").Scan(&eventConflict); err != nil {
			return h, err
		}
		if eventConflict {
			return h, checkout.ErrRecovery
		}
		rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations ORDER BY id LIMIT 501")
		if err != nil {
			return h, err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := scanFinancial(rows)
			if err != nil {
				return h, err
			}
			if o.State != "confirmed" || o.Epoch != h.Epoch || len(h.Records) >= 1000 {
				return h, checkout.ErrRecovery
			}
			h.Records = append(h.Records, recovery.Evidence{OperationID: o.ID, Stage: "intent", Kind: o.Kind, Body: o.Intent}, recovery.Evidence{OperationID: o.ID, Stage: "applied", Kind: o.Kind, Body: financeReceipt(o)})
		}
		return h, rows.Err()
	})
}
func (s *PaymentStore) verifiedHistory(ctx context.Context) (financialHistory, error) {
	if s == nil || s.journal == nil || s.accounts == nil {
		return financialHistory{}, checkout.ErrRecovery
	}
	before, err := s.history(ctx)
	if err != nil {
		return before, checkout.ErrRecovery
	}
	if err := s.journal.Verify(ctx, before.Epoch, before.Records); err != nil {
		return before, checkout.ErrRecovery
	}
	after, err := s.history(ctx)
	if err != nil || after.Epoch != before.Epoch || after.Revision != before.Revision {
		return before, checkout.ErrRecovery
	}
	return after, nil
}
func (s *PaymentStore) CheckHistory(ctx context.Context) error {
	_, err := s.verifiedHistory(ctx)
	return err
}

func (s *PaymentStore) critical(ctx context.Context, id, kind, actor, order string, payload any, reserve func(context.Context, pgx.Tx) error, apply func(context.Context, pgx.Tx) (any, error)) (json.RawMessage, error) {
	if !canonicalID(id) || !canonicalID(actor) || (order != "" && !canonicalID(order)) {
		return nil, checkout.ErrValidation
	}
	if s.journal == nil {
		return nil, checkout.ErrRecovery
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(append([]byte(kind+"|"+actor+"|"+order+"|"), body...))
	existing, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (financialOperation, error) {
		return scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
	})
	var h financialHistory
	if errors.Is(err, pgx.ErrNoRows) {
		h, err = s.verifiedHistory(ctx)
	}
	if err != nil {
		return nil, err
	}
	op, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (financialOperation, error) {
		epoch, revision, err := s.lock(ctx, tx)
		if err != nil {
			return financialOperation{}, err
		}
		if existing.ID == "" && (h.Epoch != epoch || h.Revision != revision) {
			return financialOperation{}, checkout.ErrRecovery
		}
		intent, err := json.Marshal(map[string]any{"epoch": epoch, "operation_id": id, "kind": kind, "actor_id": actor, "order_id": order, "request_sha256": hex.EncodeToString(digest[:]), "request": json.RawMessage(body)})
		if err != nil {
			return financialOperation{}, err
		}
		tag, err := tx.Exec(ctx, "INSERT INTO app.financial_operations(id,kind,actor_id,order_id,epoch,request_hash,intent_body) VALUES($1,$2,$3,nullif($4,'')::uuid,$5,$6,$7) ON CONFLICT(id) DO NOTHING", id, kind, actor, order, epoch, digest[:], intent)
		if err != nil {
			return financialOperation{}, err
		}
		o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1 FOR UPDATE", id))
		if err != nil {
			return o, err
		}
		if !bytes.Equal(o.Hash, digest[:]) {
			return o, checkout.ErrConflict
		}
		if o.Epoch != epoch {
			return o, checkout.ErrRecovery
		}
		if tag.RowsAffected() > 0 {
			if reserve != nil {
				if err := reserve(ctx, tx); err != nil {
					return o, err
				}
			}
			err = bumpFinance(ctx, tx)
		}
		return o, err
	})
	if err != nil {
		return nil, err
	}
	decode := func() (json.RawMessage, error) {
		var r financialResult
		if json.Unmarshal(op.Result, &r) != nil {
			return nil, checkout.ErrRecovery
		}
		return r.Data, financeError(r.Error)
	}
	if op.State == "confirmed" {
		return decode()
	}
	if err := s.journal.Record(ctx, recovery.Evidence{OperationID: id, Stage: "intent", Kind: kind, Body: op.Intent}); err != nil {
		return nil, checkout.ErrPending
	}
	if op.State == "prepared" {
		op.Result, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]byte, error) {
			epoch, _, err := s.lock(ctx, tx)
			if err != nil {
				return nil, err
			}
			if epoch != op.Epoch {
				return nil, checkout.ErrRecovery
			}
			current, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1 FOR UPDATE", id))
			if err != nil {
				return nil, err
			}
			if current.State != "prepared" {
				return current.Result, nil
			}
			domain, err := tx.Begin(ctx)
			if err != nil {
				return nil, err
			}
			var value any
			err = lockAnchors(ctx, domain, false, actor)
			if err == nil {
				value, err = apply(ctx, domain)
			}
			result := financialResult{}
			if err != nil {
				if e := domain.Rollback(ctx); e != nil {
					return nil, errors.Join(err, e)
				}
				result.Error = financeCode(err)
				if result.Error == "" {
					return nil, err
				}
			} else {
				if err := domain.Commit(ctx); err != nil {
					return nil, err
				}
				result.Data, err = json.Marshal(value)
				if err != nil {
					return nil, err
				}
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				return nil, err
			}
			if _, err = tx.Exec(ctx, "UPDATE app.financial_operations SET state='applied',result_body=$2 WHERE id=$1", id, encoded); err != nil {
				return nil, err
			}
			return encoded, bumpFinance(ctx, tx)
		})
		if err != nil {
			return nil, fmt.Errorf("apply financial operation: %w", errors.Join(checkout.ErrPending, err))
		}
	}
	if err := s.confirm(ctx, op); err != nil {
		return nil, checkout.ErrPending
	}
	return decode()
}
func (s *PaymentStore) confirm(ctx context.Context, o financialOperation) error {
	if err := s.journal.Record(ctx, recovery.Evidence{OperationID: o.ID, Stage: "intent", Kind: o.Kind, Body: o.Intent}); err != nil {
		return err
	}
	if err := s.journal.Record(ctx, recovery.Evidence{OperationID: o.ID, Stage: "applied", Kind: o.Kind, Body: financeReceipt(o)}); err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		epoch, _, err := s.lock(ctx, tx)
		if err != nil {
			return err
		}
		if epoch != o.Epoch {
			return checkout.ErrRecovery
		}
		current, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1 FOR UPDATE", o.ID))
		if err != nil {
			return err
		}
		if (current.State != "applied" && current.State != "confirmed") || !bytes.Equal(current.Result, o.Result) || !bytes.Equal(current.Intent, o.Intent) {
			return checkout.ErrRecovery
		}
		if current.State == "confirmed" {
			return nil
		}
		if _, err := tx.Exec(ctx, "UPDATE app.financial_operations SET state='confirmed' WHERE id=$1", o.ID); err != nil {
			return err
		}
		return bumpFinance(ctx, tx)
	})
}
func (s *PaymentStore) student(ctx context.Context, tx pgx.Tx, session identity.Session, purchase bool) error {
	a, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return err
	}
	if purchase && (a.Role != "student" || !a.ProfileComplete || !a.EmailVerified) {
		return identity.ErrForbidden
	}
	return nil
}
