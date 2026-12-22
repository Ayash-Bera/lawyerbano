package db

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func priorCaptureTiming(ctx context.Context, tx pgx.Tx, order, payment string, current payments.CaptureEvidence) (payments.CaptureEvidence, error) {
	rows, err := tx.Query(ctx, `SELECT p.observation FROM app.payment_observations p JOIN app.financial_operations f ON f.id=p.id WHERE p.order_id=$1 AND p.payment_id=$2 AND f.state='confirmed' ORDER BY p.observed_at LIMIT 501`, order, payment)
	if err != nil {
		return current, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		if count > 500 {
			return current, checkout.ErrRecovery
		}
		var raw []byte
		var old payments.VerifiedObservation
		if err = rows.Scan(&raw); err != nil {
			return current, err
		}
		if json.Unmarshal(raw, &old) != nil {
			return current, checkout.ErrRecovery
		}
		t := old.CaptureTiming
		if old.Payment.Captured && t.Kind == payments.ServerObserved && !t.CapturedBy.IsZero() && t.Reference != "" && (current.Kind != payments.ServerObserved || current.CapturedBy.IsZero() || t.CapturedBy.Before(current.CapturedBy)) {
			current = t
		}
	}
	return current, rows.Err()
}

func (s *PaymentStore) Observe(ctx context.Context, id string, observation payments.VerifiedObservation) error {
	return s.observeRefunds(ctx, id, observation, nil)
}

func (s *PaymentStore) ObserveRefunds(ctx context.Context, id string, observation payments.VerifiedObservation, details []payments.RefundDetails) error {
	if err := validateRefundDetails(observation, details); err != nil {
		return err
	}
	return s.observeRefunds(ctx, id, observation, details)
}

func (s *PaymentStore) observeRefunds(ctx context.Context, id string, observation payments.VerifiedObservation, details []payments.RefundDetails) error {
	var input any = observation
	if details != nil {
		input = map[string]any{"observation": observation, "refund_details": details}
	}
	encoded, err := json.Marshal(input)
	if err != nil || len(encoded) > 96<<10 || len(observation.Refunds) > 100 {
		return finance.ErrRefundEvidence
	}
	before, err := s.LoadForReconciliation(ctx, id)
	if err != nil {
		return err
	}
	if before.Order.ProviderOrderID == nil || observation.Order.ID != *before.Order.ProviderOrderID || observation.Payment.OrderID != observation.Order.ID || observation.Payment.ID == "" || observation.Order.MerchantContext != s.options.MerchantContext || observation.Payment.MerchantContext != s.options.MerchantContext {
		return checkout.ErrConflict
	}
	securityVerified := s.accounts.CheckHistory(ctx) == nil
	op := uuid.NewString()
	_, err = s.critical(ctx, op, "payment_observe", before.Snapshot.Quote.StudentID, id, input, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, err := loadOrder(ctx, tx, id, true)
		if err != nil {
			return nil, err
		}
		if !v.Confirmed {
			return nil, checkout.ErrRecovery
		}
		var clock *paymentObservationClock
		if s.observationClock != nil {
			clock = s.observationClock.Load()
		}
		offer, err := currentQuotedOfferWithClock(ctx, tx, v.Snapshot, clock)
		if err != nil {
			return nil, err
		}
		decision := payments.DecisionContext{Offer: offer}
		var existing payments.ExistingPurchase
		var confirmed bool
		err = tx.QueryRow(ctx, `SELECT e.order_id,e.payment_id,e.purchase_confirmed_at,o.state='confirmed' FROM app.purchase_enrollments e JOIN app.financial_operations o ON o.id=e.change_operation_id WHERE e.student_id=$1 AND e.batch_id=$2 FOR UPDATE OF e`, v.Order.Quote.StudentID, v.Order.Quote.BatchID).Scan(&existing.LocalOrderID, &existing.PaymentID, &existing.PurchaseConfirmedAt, &confirmed)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if err == nil {
			if !confirmed {
				return nil, checkout.ErrRecovery
			}
			decision.ExistingStudentBatchPurchase = &existing
		}
		observation.CaptureTiming, err = priorCaptureTiming(ctx, tx, id, observation.Payment.ID, observation.CaptureTiming)
		if err != nil {
			return nil, err
		}
		var eligible bool
		err = tx.QueryRow(ctx, `SELECT NOT a.blocked AND a.role='student' AND a.email_verified AND a.name<>'' AND a.phone<>'' AND a.security_pending IS NULL AND s.exists_at_provider AND NOT s.blocked AND s.checked_at<=clock_timestamp() AND s.checked_at>clock_timestamp()-interval '5 minutes' AND NOT EXISTS(SELECT 1 FROM app.security_operations WHERE state<>'confirmed') FROM app.accounts a JOIN app.identity_security s ON s.issuer=a.provider_issuer AND s.subject=a.provider_subject WHERE a.id=$1`, v.Order.Quote.StudentID).Scan(&eligible)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		decision.CommitTime, err = clock.decisionTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		hash, err := hex.DecodeString(v.SnapshotHash)
		if err != nil {
			return nil, checkout.ErrRecovery
		}
		transition, err := payments.ReducePurchase(quoteDomain(v.Snapshot, hash, id), v.State, observation, decision)
		if err != nil {
			return nil, checkout.ErrValidation
		}
		refundChanges, err := applyObservedRefunds(ctx, tx, v, op, observation, details, decision.CommitTime, &transition)
		if err != nil {
			return nil, err
		}
		if transition.FulfillmentRequested {
			if !securityVerified || !eligible {
				transition.FulfillmentRequested = false
				transition.Access.EnrollmentState = entitlements.PendingAdmission
				transition.ReviewReasons = append(transition.ReviewReasons, payments.ReviewReason("account_unavailable"))
			}
		}
		state := payments.PurchaseState{Financial: transition.Financial, Access: transition.Access}
		stateBytes, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		observationBytes, err := json.Marshal(observation)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.payment_observations(id,order_id,payment_id,merchant_context,observation) VALUES($1,$2,$3,$4,$5)`, op, id, observation.Payment.ID, s.options.MerchantContext, observationBytes); err != nil {
			return nil, err
		}
		attemptReasons := transition.ReviewReasons
		reviewCases, err := paymentReviews(ctx, tx, v, op, observation, decision, &transition)
		if err != nil {
			return nil, err
		}
		reasons := transition.ReviewReasons
		if reasons == nil {
			reasons = []payments.ReviewReason{}
		}
		status := observation.Payment.Status
		if state.Financial.Captured {
			status = "captured"
		}
		reconcile := "complete"
		if len(reasons) > 0 {
			reconcile = "review_required"
		}
		reasonBytes, err := json.Marshal(reasons)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.checkout_orders SET purchase_state=$2,payment_status=$3,review_reasons=$4::jsonb,reconciliation_state=$5,change_operation_id=$6,revision=revision+1,updated_at=clock_timestamp() WHERE id=$1`, id, stateBytes, status, string(reasonBytes), reconcile, op); err != nil {
			return nil, err
		}
		if state.Financial.Captured && (decision.ExistingStudentBatchPurchase == nil || existing.LocalOrderID == id) {
			expires, err := entitlements.AccessExpiresAt(state.Financial.PurchaseConfirmedAt)
			if err != nil {
				return nil, checkout.ErrValidation
			}
			if _, err = tx.Exec(ctx, `INSERT INTO app.purchase_enrollments(student_id,batch_id,order_id,payment_id,purchase_confirmed_at,access_expires_at,state,change_operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(student_id,batch_id) DO UPDATE SET state=excluded.state,change_operation_id=excluded.change_operation_id WHERE app.purchase_enrollments.order_id=excluded.order_id`, v.Order.Quote.StudentID, v.Order.Quote.BatchID, id, state.Financial.CapturedPaymentID, state.Financial.PurchaseConfirmedAt, expires, state.Access.EnrollmentState, op); err != nil {
				return nil, err
			}
		}
		effects := []map[string]any{}
		if transition.NewlyConfirmedCapture {
			for _, kind := range []string{"invoice", "purchase_notification"} {
				effectID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("purchase:"+id+":"+kind)).String()
				payload := map[string]any{"quote": v.Snapshot, "state": state, "order_id": id, "effect_id": effectID, "kind": kind, "snapshot_hash": v.SnapshotHash}
				encoded, err := json.Marshal(payload)
				if err != nil {
					return nil, err
				}
				if _, err = tx.Exec(ctx, `INSERT INTO app.purchase_outbox(id,order_id,kind,operation_id,payload) VALUES($1,$2,$3,$4,$5) ON CONFLICT(order_id,kind) DO NOTHING`, effectID, id, kind, op, encoded); err != nil {
					return nil, err
				}
				effects = append(effects, payload)
			}
		}
		audit := uuid.NewString()
		if _, err = tx.Exec(ctx, `INSERT INTO app.audit_events(id,action,resource_id,revision,operation_id,reason) VALUES($1,'payment_observe',$2,$3,$4,'verified provider observation')`, audit, id, v.Order.Revision+1, op); err != nil {
			return nil, err
		}
		result := map[string]any{"observation": observation, "refund_changes": refundChanges, "quote": v.Snapshot, "snapshot_hash": v.SnapshotHash, "transition": transition, "attempt_review_reasons": attemptReasons, "review_cases": reviewCases, "decision_at": decision.CommitTime, "order_revision": v.Order.Revision + 1, "outbox": effects, "audit_id": audit}
		body, err := json.Marshal(result)
		if err != nil || len(body) > 224<<10 {
			return nil, finance.ErrRefundEvidence
		}
		return result, nil
	})
	return err
}
