package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PaymentOptions struct {
	MerchantContext, KeyID   string
	MaximumPaise             int64
	AssessmentGateway        *payments.GatewayBinding
	AssessmentMaximumPaise   int64
	AssessmentEnabled        bool
	RequireAssessmentGateway bool
	GatewayBindings          []payments.GatewayBinding
}
type PaymentStore struct {
	pool             *pgxpool.Pool
	accounts         *IdentityStore
	journal          recovery.EvidenceJournal
	options          PaymentOptions
	observationClock *atomic.Pointer[paymentObservationClock]
}

func NewPaymentStore(pool *pgxpool.Pool, accounts *IdentityStore, journal recovery.EvidenceJournal, options PaymentOptions) *PaymentStore {
	return &PaymentStore{pool: pool, accounts: accounts, journal: journal, options: options, observationClock: &atomic.Pointer[paymentObservationClock]{}}
}

// Tests install an immutable snapshot; nil preserves the distinct wall and database clocks.
type paymentObservationClock struct {
	at time.Time
}

func (c *paymentObservationClock) now() time.Time {
	if c != nil {
		return c.at
	}
	return time.Now()
}

func (c *paymentObservationClock) decisionTime(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	// Always read after the locks, including in tests, so query failures remain visible.
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return time.Time{}, err
	}
	if c != nil {
		return c.at, nil
	}
	return now.UTC(), nil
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
	Operations      []financialOperation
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
	}{{assessments.ErrAccess, "assessment_access_denied"}, {assessments.ErrLegacy, "assessment_legacy_attempt"}, {assessments.ErrLimit, "attempt_limit"}, {checkout.ErrNotFound, "not_found"}, {checkout.ErrConflict, "operation_conflict"}, {checkout.ErrQuoteExpired, "quote_expired"}, {checkout.ErrOfferChanged, "offer_changed"}, {checkout.ErrPurchaseExists, "purchase_exists"}, {checkout.ErrUnavailable, "checkout_unavailable"}, {checkout.ErrValidation, "validation"}} {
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
	case "assessment_access_denied":
		return assessments.ErrAccess
	case "assessment_legacy_attempt":
		return assessments.ErrLegacy
	case "attempt_limit":
		return assessments.ErrLimit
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
	if err := lockDefaultQuoteOffer(ctx, tx, s); err != nil {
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
	var resultNull bool
	var resultBytes int64
	if err := row.Scan(&o.ID, &o.Kind, &o.ActorID, &o.OrderID, &o.Epoch, &o.Hash, &o.Intent, &o.Result, &o.State, &resultNull, &resultBytes); err != nil {
		return o, err
	}
	if !json.Valid(o.Intent) || o.Epoch < 1 || resultBytes > 128<<10 || resultBytes != int64(len(o.Result)) {
		return o, checkout.ErrRecovery
	}
	switch o.State {
	case "prepared":
		if !resultNull {
			return o, checkout.ErrRecovery
		}
	case "applied", "confirmed":
		if !boundedFinancialResult(o, o.Result) {
			return o, checkout.ErrRecovery
		}
	default:
		return o, checkout.ErrRecovery
	}
	return o, nil
}

const financialColumns = "id,kind,coalesce(actor_id::text,''),coalesce(order_id::text,''),epoch,request_hash,CASE WHEN octet_length(intent_body)<=131072 THEN intent_body END,CASE WHEN octet_length(result_body)<=131072 THEN result_body END,state,result_body IS NULL,coalesce(octet_length(result_body),0)"

const boundedFinancialColumns = financialColumns

func (s *PaymentStore) history(ctx context.Context) (financialHistory, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (financialHistory, error) {
		return financialHistoryAt(ctx, tx, "")
	})
}

func financialHistoryAt(ctx context.Context, tx pgx.Tx, own string) (financialHistory, error) {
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
	rows, err := tx.Query(ctx, "SELECT "+boundedFinancialColumns+" FROM app.financial_operations ORDER BY id LIMIT 501")
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		o, err := scanFinancial(rows)
		if err != nil {
			return h, err
		}
		if (o.State != "confirmed" && o.ID != own) || o.Epoch != h.Epoch || len(h.Operations) >= 500 {
			return h, checkout.ErrRecovery
		}
		if o.State != "prepared" && o.State != "applied" && o.State != "confirmed" {
			return h, checkout.ErrRecovery
		}
		if !json.Valid(o.Intent) || (o.State != "prepared" && (!json.Valid(o.Result) || len(financeReceipt(o)) > 128<<10)) {
			return h, checkout.ErrRecovery
		}
		h.Operations = append(h.Operations, o)
		h.Records = append(h.Records, recovery.Evidence{OperationID: o.ID, Stage: "intent", Kind: o.Kind, Body: o.Intent})
		if o.State != "prepared" {
			h.Records = append(h.Records, recovery.Evidence{OperationID: o.ID, Stage: "applied", Kind: o.Kind, Body: financeReceipt(o)})
		}
	}
	return h, rows.Err()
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
	if err != nil || !sameRecoveryHistory(before, after) {
		return before, checkout.ErrRecovery
	}
	return after, nil
}
func (s *PaymentStore) CheckHistory(ctx context.Context) error {
	_, err := s.verifiedHistory(ctx)
	return err
}

func (s *PaymentStore) critical(ctx context.Context, id, kind, actor, order string, payload any, reserve func(context.Context, pgx.Tx) error, apply func(context.Context, pgx.Tx) (any, error)) (json.RawMessage, error) {
	return s.criticalAuthorized(ctx, id, kind, actor, order, payload, reserve, apply, nil)
}

func (s *PaymentStore) criticalAuthorized(ctx context.Context, id, kind, actor, order string, payload any, reserve func(context.Context, pgx.Tx) error, apply func(context.Context, pgx.Tx) (any, error), authority *financialAuthority) (json.RawMessage, error) {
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
	if len(body) > 128<<10 {
		return nil, checkout.ErrValidation
	}
	digest := sha256.Sum256(append([]byte(kind+"|"+actor+"|"+order+"|"), body...))
	existing, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (financialOperation, error) {
		return scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	var proof reviewProof
	if authority != nil {
		proof, err = s.prepareReviewProof(ctx, id)
		if err != nil {
			return nil, err
		}
	}
	var h financialHistory
	if errors.Is(err, pgx.ErrNoRows) {
		h, err = s.verifiedHistory(ctx)
	}
	if authority != nil {
		h, err = proof.financial, nil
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
		if existing.ID == "" && authority == nil {
			current, err := financialHistoryAt(ctx, tx, "")
			if err != nil || !sameRecoveryHistory(h, current) {
				return financialOperation{}, checkout.ErrRecovery
			}
		}
		if authority != nil {
			phase := financialReserve
			for _, original := range proof.financial.Operations {
				if original.ID == id && original.State == "confirmed" {
					phase = financialReplay
				}
			}
			if err := s.checkReviewAuthority(ctx, tx, proof, *authority, phase); err != nil {
				return financialOperation{}, err
			}
		}
		var present bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.financial_operations WHERE id=$1)", id).Scan(&present); err != nil {
			return financialOperation{}, err
		}
		if !present {
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM (SELECT id FROM app.financial_operations LIMIT 501) bounded").Scan(&count); err != nil {
				return financialOperation{}, err
			}
			if count >= 500 {
				return financialOperation{}, checkout.ErrRecovery
			}
		}
		intent, err := encodeFinancialIntent(id, kind, actor, order, epoch, digest, body)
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
		if !bytes.Equal(o.Hash, digest[:]) || o.Kind != kind || o.ActorID != actor || o.OrderID != order {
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
	if authority != nil {
		proof, err = s.advanceReviewProof(ctx, proof, op)
		if err != nil {
			return nil, err
		}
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
			if authority != nil {
				if err := s.checkReviewAuthority(ctx, tx, proof, *authority, financialApply); err != nil {
					return nil, err
				}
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
			if !boundedFinancialResult(op, encoded) {
				return nil, checkout.ErrValidation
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
	op.State = "confirmed"
	if authority != nil {
		proof, err = s.advanceReviewProof(ctx, proof, op)
		if err != nil {
			return nil, err
		}
		if err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, _, err := s.lock(ctx, tx); err != nil {
				return err
			}
			return s.checkReviewAuthority(ctx, tx, proof, *authority, financialFinal)
		}); err != nil {
			return nil, err
		}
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
		expected := o
		expected.State = current.State
		if (current.State != "applied" && current.State != "confirmed") || !sameRecoveryHistory(current, expected) {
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
