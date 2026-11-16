package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) refundDecisionState(ctx context.Context, tx pgx.Tx, session identity.Session, id, op string, revision uint64) (finance.Refund, checkout.StoredOrder, error) {
	r, _, err := loadRefund(ctx, tx, id, false)
	if err != nil {
		return r, checkout.StoredOrder{}, err
	}
	o, err := loadOrder(ctx, tx, r.OrderID, true)
	if err != nil {
		return r, o, err
	}
	r, confirmed, err := loadRefund(ctx, tx, id, true)
	if err != nil {
		return r, o, err
	}
	a, err := s.accounts.currentActor(ctx, tx, session, true)
	if err != nil {
		return r, o, err
	}
	if a.Role != "super_admin" {
		return r, o, identity.ErrForbidden
	}
	if !o.Confirmed || !confirmed || o.Snapshot.MerchantContext != s.options.MerchantContext || (r.OperationStatus != "confirmed" && (r.LastOperationID == nil || *r.LastOperationID != op)) {
		return r, o, checkout.ErrRecovery
	}
	if r.Revision != revision {
		return r, o, checkout.ErrConflict
	}
	return r, o, nil
}

func (s *PaymentStore) changeRefund(ctx context.Context, session identity.Session, id, op, kind string, revision uint64, input any, apply func(context.Context, pgx.Tx, finance.Refund, checkout.StoredOrder) (any, error)) (finance.Operation, error) {
	before, err := s.Refund(ctx, session, id)
	if err != nil {
		return finance.Operation{}, err
	}
	if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return err
		}
		a, err := s.accounts.currentActor(ctx, tx, session, true)
		if err != nil {
			return err
		}
		if a.Role != "super_admin" {
			return identity.ErrForbidden
		}
		return nil
	}); err != nil {
		return finance.Operation{}, err
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return err
		}
		if _, _, err := s.refundDecisionState(ctx, tx, session, id, op, revision); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'refund',$2)", op, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE app.refund_cases SET last_operation_id=$2 WHERE id=$1", id, op)
		return err
	}
	payload := map[string]any{"refund_id": id, "request": input}
	_, opErr := s.critical(ctx, op, kind, session.Account.ID, before.OrderID, payload, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		r, o, err := s.refundDecisionState(ctx, tx, session, id, op, revision)
		if err != nil {
			return nil, err
		}
		return apply(ctx, tx, r, o)
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	result, err := s.FinanceOperation(ctx, session, op)
	if err != nil {
		return finance.Operation{}, err
	}
	return result, opErr
}

func refundApprovalEvidence(ctx context.Context, tx pgx.Tx, o checkout.StoredOrder) (string, json.RawMessage, error) {
	var id string
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT p.id,p.observation FROM app.payment_observations p JOIN app.financial_operations f ON f.id=p.id WHERE p.order_id=$1 AND p.payment_id=$2 AND f.state='confirmed' ORDER BY p.observed_at DESC,p.id DESC LIMIT 1`, o.Order.ID, o.State.Financial.CapturedPaymentID).Scan(&id, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, finance.ErrRefundEvidence
	}
	if err != nil {
		return "", nil, err
	}
	var v payments.VerifiedObservation
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return "", nil, err
	}
	f := o.State.Financial
	if json.Unmarshal(raw, &v) != nil || !v.RefundsComplete || v.Payment.ID != f.CapturedPaymentID || v.Payment.OrderID != f.ProviderOrderID || v.Order.ID != f.ProviderOrderID || v.Payment.MerchantContext != o.Snapshot.MerchantContext || v.Order.MerchantContext != o.Snapshot.MerchantContext || v.Payment.Total != f.CapturedTotal || !v.Payment.Captured || v.RefundsObservedAt.IsZero() || v.RefundsObservedAt.After(now) || now.Sub(v.RefundsObservedAt) >= time.Minute || v.ProcessedRefundPaise != f.ProcessedRefundPaise || v.Payment.AmountRefundedPaise != f.ProcessedRefundPaise {
		return "", nil, finance.ErrRefundEvidence
	}
	return id, json.RawMessage(raw), nil
}

func (s *PaymentStore) DecideRefund(ctx context.Context, session identity.Session, id, op string, in finance.DecideRefund) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(op) || finance.ValidateRefundDecision(in) != nil {
		return finance.Operation{}, checkout.ErrValidation
	}
	return s.changeRefund(ctx, session, id, op, "refund_decision", in.ExpectedRevision, in, func(ctx context.Context, tx pgx.Tx, r finance.Refund, o checkout.StoredOrder) (any, error) {
		if r.ApprovalStatus != "requested" || r.ExecutionStatus != "not_submitted" {
			return nil, finance.ErrRefundState
		}
		var evidenceID string
		var evidence json.RawMessage
		var balance finance.RefundBalance
		var payload []byte
		var err error
		if in.Decision == "approve" {
			var complete bool
			balance, complete, err = refundBalance(ctx, tx, o)
			if err != nil {
				return nil, err
			}
			if !complete {
				return nil, finance.ErrRefundEvidence
			}
			if *in.AmountPaise > balance.AvailablePaise {
				return nil, finance.ErrRefundBalance
			}
			if *in.AmountPaise == balance.CapturedPaise-balance.ProcessedPaise && *in.AccessTreatment != payments.RefundRevoke {
				return nil, finance.ErrValidation
			}
			evidenceID, evidence, err = refundApprovalEvidence(ctx, tx, o)
			if err != nil {
				return nil, err
			}
			payload, err = payments.RefundPayload(payments.RefundRequest{PaymentID: o.State.Financial.CapturedPaymentID, IdempotencyKey: op, Receipt: id, Total: payments.Money{AmountPaise: *in.AmountPaise, Currency: "INR"}})
			if err != nil {
				return nil, finance.ErrRefundEvidence
			}
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return nil, err
		}
		now = now.UTC()
		status := "rejected"
		if in.Decision == "approve" {
			status = "approved"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.refund_decisions(id,refund_id,actor_id,decision,amount_paise,access_treatment,reason,revision,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, op, id, session.Account.ID, in.Decision, in.AmountPaise, in.AccessTreatment, in.Reason, r.Revision+1, now); err != nil {
			return nil, err
		}
		var dispatch any
		if in.Decision == "approve" {
			hash := sha256.Sum256(payload)
			if _, err := tx.Exec(ctx, `INSERT INTO app.refund_dispatches(refund_id,approval_operation_id,approval_revision,merchant_context,payment_id,idempotency_key,receipt,amount_paise,currency,access_treatment,payload,payload_hash,created_at) VALUES($1,$2,$3,$4,$5,$2,$1,$6,'INR',$7,$8,$9,$10)`, id, op, r.Revision+1, o.Snapshot.MerchantContext, o.State.Financial.CapturedPaymentID, in.AmountPaise, in.AccessTreatment, payload, hash[:], now); err != nil {
				return nil, err
			}
			dispatch = map[string]any{"refund_id": id, "approval_operation_id": op, "approval_revision": r.Revision + 1, "merchant_context": o.Snapshot.MerchantContext, "payment_id": o.State.Financial.CapturedPaymentID, "idempotency_key": op, "receipt": id, "amount_paise": *in.AmountPaise, "currency": "INR", "access_treatment": *in.AccessTreatment, "payload": json.RawMessage(payload), "payload_sha256": hex.EncodeToString(hash[:]), "created_at": now}
		}
		if _, err := tx.Exec(ctx, `UPDATE app.refund_cases SET approval_status=$2,amount_paise=$3,access_treatment=$4,decision_actor_id=$5,decision_reason=$6,decided_at=$7,revision=revision+1,change_operation_id=$8,updated_at=$7 WHERE id=$1`, id, status, in.AmountPaise, in.AccessTreatment, session.Account.ID, in.Reason, now, op); err != nil {
			return nil, err
		}
		return refundDecisionResult(ctx, tx, session, id, op, in.Decision, in.Reason, now, map[string]any{"budget": balance, "provider_observation_id": evidenceID, "provider_observation": evidence, "dispatch": dispatch})
	})
}

func refundDecisionResult(ctx context.Context, tx pgx.Tx, session identity.Session, id, op, decision, reason string, now time.Time, facts map[string]any) (any, error) {
	r, _, err := loadRefund(ctx, tx, id, false)
	if err != nil {
		return nil, err
	}
	audit := uuid.NewString()
	if _, err := tx.Exec(ctx, `INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$2,$3,$4,$5,$6,$7)`, audit, session.Account.ID, "refund_"+decision, id, r.Revision, op, reason); err != nil {
		return nil, err
	}
	facts["refund"], facts["audit_id"] = r, audit
	facts["decision"] = map[string]any{"id": op, "refund_id": id, "actor_id": session.Account.ID, "decision": decision, "reason": reason, "revision": r.Revision, "amount_paise": r.AmountPaise, "access_treatment": r.AccessTreatment, "created_at": now}
	return facts, nil
}

func (s *PaymentStore) CancelRefund(ctx context.Context, session identity.Session, id, op string, in finance.ReasonRequest) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(op) || in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 || finance.ValidateRefundRequest(finance.RequestRefund{Reason: in.Reason}) != nil {
		return finance.Operation{}, checkout.ErrValidation
	}
	return s.changeRefund(ctx, session, id, op, "refund_cancel", in.ExpectedRevision, in, func(ctx context.Context, tx pgx.Tx, r finance.Refund, _ checkout.StoredOrder) (any, error) {
		if (r.ApprovalStatus != "requested" && r.ApprovalStatus != "approved") || r.ExecutionStatus != "not_submitted" {
			return nil, finance.ErrRefundState
		}
		var claimed bool
		if err := tx.QueryRow(ctx, "SELECT claim_token IS NOT NULL FROM app.refund_cases WHERE id=$1", id).Scan(&claimed); err != nil {
			return nil, err
		}
		if claimed {
			return nil, finance.ErrRefundState
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return nil, err
		}
		now = now.UTC()
		if _, err := tx.Exec(ctx, `INSERT INTO app.refund_decisions(id,refund_id,actor_id,decision,amount_paise,access_treatment,reason,revision,created_at) VALUES($1,$2,$3,'cancel',$4,$5,$6,$7,$8)`, op, id, session.Account.ID, r.AmountPaise, r.AccessTreatment, in.Reason, r.Revision+1, now); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE app.refund_cases SET approval_status='canceled',execution_status='canceled',decision_actor_id=$2,decision_reason=$3,decided_at=$4,revision=revision+1,change_operation_id=$5,updated_at=$4 WHERE id=$1`, id, session.Account.ID, in.Reason, now, op); err != nil {
			return nil, err
		}
		return refundDecisionResult(ctx, tx, session, id, op, "cancel", in.Reason, now, map[string]any{"dispatch_proven_unsent": true})
	})
}
