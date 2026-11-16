package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type refundResultDeadlineKey struct{}

func checkRefundResultDeadline(ctx context.Context, tx pgx.Tx) error {
	deadline, ok := ctx.Value(refundResultDeadlineKey{}).(time.Time)
	if !ok {
		return nil
	}
	var current bool
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()<$1", deadline).Scan(&current); err != nil {
		return err
	}
	if !current {
		return finance.ErrRefundState
	}
	return nil
}

func loadRefundDispatch(ctx context.Context, tx pgx.Tx, r finance.Refund, o checkout.StoredOrder) (finance.RefundDispatch, error) {
	d := finance.RefundDispatch{RefundID: r.ID, OrderID: r.OrderID}
	var hash []byte
	var confirmed bool
	err := tx.QueryRow(ctx, `SELECT d.approval_operation_id,d.approval_revision,d.merchant_context,d.payment_id,d.idempotency_key,d.receipt,d.amount_paise,d.currency,d.payload,d.payload_hash,f.state='confirmed' FROM app.refund_dispatches d JOIN app.financial_operations f ON f.id=d.approval_operation_id WHERE d.refund_id=$1`, r.ID).Scan(&d.ApprovalOperationID, &d.ApprovalRevision, &d.MerchantContext, &d.Request.PaymentID, &d.Request.IdempotencyKey, &d.Request.Receipt, &d.Request.Total.AmountPaise, &d.Request.Total.Currency, &d.Payload, &hash, &confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, finance.ErrRefundState
	}
	if err != nil {
		return d, err
	}
	payload, err := payments.RefundPayload(d.Request)
	digest := sha256.Sum256(d.Payload)
	if err != nil || !confirmed || !bytes.Equal(payload, d.Payload) || !bytes.Equal(digest[:], hash) || d.MerchantContext != o.Snapshot.MerchantContext || d.Request.PaymentID != o.State.Financial.CapturedPaymentID || r.AmountPaise == nil || *r.AmountPaise != d.Request.Total.AmountPaise || r.Currency != d.Request.Total.Currency || r.ApprovalStatus != "approved" {
		return d, checkout.ErrRecovery
	}
	return d, nil
}

func (s *PaymentStore) ClaimRefundDispatch(ctx context.Context, session identity.Session, id, op string, in finance.RevisionRequest) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(op) || in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 {
		return finance.Operation{}, checkout.ErrValidation
	}
	return s.changeRefund(ctx, session, id, op, "refund_dispatch", in.ExpectedRevision, in, func(ctx context.Context, tx pgx.Tx, r finance.Refund, o checkout.StoredOrder) (any, error) {
		if r.ApprovalStatus != "approved" || r.ProviderRefundID != nil || (r.ExecutionStatus != "not_submitted" && r.ExecutionStatus != "unknown" && r.ExecutionStatus != "submitting") {
			return nil, finance.ErrRefundState
		}
		var live bool
		if err := tx.QueryRow(ctx, "SELECT claim_token IS NOT NULL AND claim_expires_at>clock_timestamp() FROM app.refund_cases WHERE id=$1", id).Scan(&live); err != nil {
			return nil, err
		}
		if live {
			return nil, finance.ErrRefundState
		}
		d, err := loadRefundDispatch(ctx, tx, r, o)
		if err != nil {
			return nil, err
		}
		_, complete, err := refundBalance(ctx, tx, o)
		if err != nil {
			return nil, err
		}
		if !complete {
			return nil, finance.ErrRefundEvidence
		}
		evidenceID, evidence, err := refundApprovalEvidence(ctx, tx, o)
		if err != nil {
			return nil, err
		}
		var now time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return nil, err
		}
		d.ClaimToken, d.ExpiresAt = op, now.UTC().Add(30*time.Second)
		if _, err = tx.Exec(ctx, `INSERT INTO app.refund_dispatch_claims(operation_id,refund_id,actor_id,expires_at,created_at) VALUES($1,$2,$3,$4,$5)`, op, id, session.Account.ID, d.ExpiresAt, now); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.refund_cases SET execution_status='unknown',claim_token=$2,claim_expires_at=$3,change_operation_id=$2,revision=revision+1,updated_at=$4 WHERE id=$1`, id, op, d.ExpiresAt, now); err != nil {
			return nil, err
		}
		audit, err := refundDispatchAudit(ctx, tx, r, op, session.Account.ID, "refund_dispatch")
		if err != nil {
			return nil, err
		}
		return map[string]any{"dispatch": d, "provider_observation_id": evidenceID, "provider_observation": evidence, "external_outcome": "unknown", "audit_id": audit}, nil
	})
}

func refundClaim(ctx context.Context, tx pgx.Tx, id, token string, consumed bool) (time.Time, error) {
	var expires time.Time
	var valid bool
	err := tx.QueryRow(ctx, `SELECT least(c.expires_at,r.claim_expires_at),r.claim_token=$2 AND r.approval_status='approved' AND r.execution_status='unknown' AND (c.consumed_at IS NOT NULL)=$3 AND f.state='confirmed' AND c.expires_at>clock_timestamp() AND r.claim_expires_at>clock_timestamp() FROM app.refund_dispatch_claims c JOIN app.refund_cases r ON r.id=c.refund_id JOIN app.financial_operations f ON f.id=c.operation_id WHERE c.refund_id=$1 AND c.operation_id=$2 FOR UPDATE OF c`, id, token, consumed).Scan(&expires, &valid)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !valid {
		return expires, finance.ErrRefundState
	}
	return expires, err
}

func (s *PaymentStore) AuthorizeRefundDispatch(ctx context.Context, session identity.Session, id, token string) (finance.RefundDispatch, error) {
	if !canonicalID(id) || !canonicalID(token) {
		return finance.RefundDispatch{}, checkout.ErrValidation
	}
	if err := s.accounts.CheckHistory(ctx); err != nil {
		return finance.RefundDispatch{}, checkout.ErrRecovery
	}
	h, err := s.verifiedHistory(ctx)
	if err != nil {
		return finance.RefundDispatch{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.RefundDispatch, error) {
		epoch, revision, err := s.lock(ctx, tx)
		if err != nil {
			return finance.RefundDispatch{}, err
		}
		if epoch != h.Epoch || revision != h.Revision {
			return finance.RefundDispatch{}, checkout.ErrRecovery
		}
		if err = lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return finance.RefundDispatch{}, err
		}
		r, _, err := loadRefund(ctx, tx, id, false)
		if err != nil {
			return finance.RefundDispatch{}, err
		}
		r, o, err := s.refundDecisionState(ctx, tx, session, id, token, r.Revision)
		if err != nil {
			return finance.RefundDispatch{}, err
		}
		d, err := loadRefundDispatch(ctx, tx, r, o)
		if err != nil {
			return d, err
		}
		d.ClaimToken = token
		d.ExpiresAt, err = refundClaim(ctx, tx, id, token, false)
		if err != nil {
			return d, err
		}
		var actor string
		if err = tx.QueryRow(ctx, "SELECT actor_id FROM app.refund_dispatch_claims WHERE operation_id=$1", token).Scan(&actor); err != nil {
			return d, err
		}
		if actor != session.Account.ID {
			return d, identity.ErrForbidden
		}
		// Consumption is operational ownership; the confirmed claim already receipts uncertainty.
		tag, err := tx.Exec(ctx, `UPDATE app.refund_dispatch_claims SET consumed_at=clock_timestamp() WHERE operation_id=$1 AND consumed_at IS NULL AND expires_at>clock_timestamp() AND $2::timestamptz>clock_timestamp()`, token, d.ExpiresAt)
		if err != nil {
			return d, err
		}
		if tag.RowsAffected() != 1 {
			return d, finance.ErrRefundState
		}
		return d, nil
	})
}

func (s *PaymentStore) RecordRefundSubmission(ctx context.Context, id, token string, v payments.RefundDetails) error {
	if !canonicalID(id) || !canonicalID(token) {
		return checkout.ErrValidation
	}
	var before finance.Refund
	var o checkout.StoredOrder
	var expires time.Time
	err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		before, _, err = loadRefund(ctx, tx, id, false)
		if err != nil {
			return err
		}
		o, err = loadOrder(ctx, tx, before.OrderID, false)
		if err != nil {
			return err
		}
		d, err := loadRefundDispatch(ctx, tx, before, o)
		if err != nil {
			return err
		}
		if expires, err = refundClaim(ctx, tx, id, token, true); err != nil {
			return err
		}
		if !refundMatches(d, v) {
			return checkout.ErrConflict
		}
		return nil
	})
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, refundResultDeadlineKey{}, expires)
	op := uuid.NewString()
	_, err = s.critical(ctx, op, "refund_submission", o.Order.Quote.StudentID, o.Order.ID, map[string]any{"refund_id": id, "claim_token": token, "provider": v}, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		current, err := loadOrder(ctx, tx, o.Order.ID, true)
		if err != nil {
			return nil, err
		}
		r, confirmed, err := loadRefund(ctx, tx, id, true)
		if err != nil {
			return nil, err
		}
		if !confirmed || !current.Confirmed || r.OperationStatus != "confirmed" {
			return nil, checkout.ErrRecovery
		}
		if _, err = refundClaim(ctx, tx, id, token, true); err != nil {
			return nil, err
		}
		d, err := loadRefundDispatch(ctx, tx, r, current)
		if err != nil {
			return nil, err
		}
		if !refundMatches(d, v) {
			return nil, checkout.ErrConflict
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.refund_observations(id,refund_id,merchant_context,payment_id,provider_refund_id,observation) VALUES($1,$2,$3,$4,$5,$6)`, op, id, v.MerchantContext, v.Refund.PaymentID, v.Refund.ID, raw); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.refund_cases SET provider_refund_id=$2,execution_status='pending',change_operation_id=$3,last_operation_id=$3,revision=revision+1,updated_at=clock_timestamp(),claim_token=NULL,claim_expires_at=NULL WHERE id=$1`, id, v.Refund.ID, op); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'refund',$2)`, op, id); err != nil {
			return nil, err
		}
		var actor string
		if err = tx.QueryRow(ctx, "SELECT actor_id FROM app.refund_dispatch_claims WHERE operation_id=$1", token).Scan(&actor); err != nil {
			return nil, err
		}
		audit, err := refundDispatchAudit(ctx, tx, r, op, actor, "refund_submission")
		if err != nil {
			return nil, err
		}
		return map[string]any{"refund_id": id, "claim_token": token, "provider": v, "execution_status": "pending", "awaiting_complete_evidence": true, "audit_id": audit}, nil
	})
	return err
}

func refundMatches(d finance.RefundDispatch, v payments.RefundDetails) bool {
	return v.MerchantContext == d.MerchantContext && v.Receipt == d.Request.Receipt && strings.HasPrefix(v.Refund.ID, "rfnd_") && len(v.Refund.ID) > 5 && eventKey.MatchString(v.Refund.ID) && v.Refund.PaymentID == d.Request.PaymentID && v.Refund.Total == d.Request.Total && (v.Refund.Status == "pending" || v.Refund.Status == "processed" || v.Refund.Status == "failed")
}

func refundDispatchAudit(ctx context.Context, tx pgx.Tx, r finance.Refund, op, actor, action string) (string, error) {
	id := uuid.NewString()
	_, err := tx.Exec(ctx, `INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$2,$3,$4,$5,$6,'original approved refund payload')`, id, actor, action, r.ID, r.Revision+1, op)
	return id, err
}
