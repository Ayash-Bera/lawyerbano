package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/jackc/pgx/v5"
)

func loadRefund(ctx context.Context, tx pgx.Tx, id string, lock bool) (finance.Refund, bool, error) {
	var r finance.Refund
	var actor, reason *string
	var decided *time.Time
	var confirmed bool
	var last string
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF r"
	}
	err := tx.QueryRow(ctx, `SELECT r.id,r.order_id,r.policy_version_id,r.reason,r.revision,r.approval_status,r.execution_status,r.amount_paise,r.currency,r.access_treatment,r.effective_access,r.decision_actor_id,r.decision_reason,r.decided_at,r.provider_refund_id,r.created_at,r.updated_at,r.processed_at,r.last_operation_id,o.state='confirmed',l.state FROM app.refund_cases r JOIN app.financial_operations o ON o.id=r.change_operation_id JOIN app.financial_operations l ON l.id=r.last_operation_id WHERE r.id=$1`+suffix, id).Scan(&r.ID, &r.OrderID, &r.PolicyVersionID, &r.Reason, &r.Revision, &r.ApprovalStatus, &r.ExecutionStatus, &r.AmountPaise, &r.Currency, &r.AccessTreatment, &r.EffectiveAccess, &actor, &reason, &decided, &r.ProviderRefundID, &r.CreatedAt, &r.UpdatedAt, &r.ProcessedAt, &r.LastOperationID, &confirmed, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, false, checkout.ErrNotFound
	}
	if err != nil {
		return r, false, err
	}
	if actor != nil && reason != nil && decided != nil {
		r.Decision = &finance.RefundDecision{ActorID: *actor, Reason: *reason, DecidedAt: *decided}
	}
	r.OperationStatus = "pending"
	if confirmed && last == "confirmed" {
		r.OperationStatus = "confirmed"
	}
	return r, confirmed, nil
}

func financialReadCurrent(ctx context.Context, tx pgx.Tx, h financialHistory, verified bool) (bool, error) {
	if !verified {
		return false, nil
	}
	var ready bool
	err := tx.QueryRow(ctx, `SELECT NOT held AND epoch=$1 AND (SELECT revision FROM app.financial_guard WHERE singleton)=$2 FROM app.recovery_barrier WHERE singleton`, h.Epoch, h.Revision).Scan(&ready)
	return ready, err
}

func refundBalance(ctx context.Context, tx pgx.Tx, order checkout.StoredOrder) (finance.RefundBalance, bool, error) {
	f := order.State.Financial
	out := finance.RefundBalance{Currency: "INR", CapturedPaise: f.CapturedTotal.AmountPaise, ProcessedPaise: f.ProcessedRefundPaise}
	if !f.Captured {
		return out, false, nil
	}
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT p.observation FROM app.payment_observations p JOIN app.financial_operations o ON o.id=p.id WHERE p.order_id=$1 AND p.payment_id=$2 AND o.state='confirmed' ORDER BY p.observed_at DESC,p.id DESC LIMIT 1`, order.Order.ID, f.CapturedPaymentID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	var observation payments.VerifiedObservation
	if json.Unmarshal(raw, &observation) != nil || observation.Payment.ID != f.CapturedPaymentID || observation.Payment.MerchantContext != order.Snapshot.MerchantContext || !observation.RefundsComplete || observation.ProcessedRefundPaise != f.ProcessedRefundPaise {
		return out, false, nil
	}
	rows, err := tx.Query(ctx, `SELECT d.approval_operation_id,d.payment_id,coalesce(r.provider_refund_id,''),d.amount_paise,d.currency,r.execution_status,r.approval_status,o.state='confirmed' FROM app.refund_dispatches d JOIN app.refund_cases r ON r.id=d.refund_id JOIN app.financial_operations o ON o.id=r.change_operation_id WHERE d.merchant_context=$1 AND d.payment_id=$2 ORDER BY d.refund_id LIMIT 501`, order.Snapshot.MerchantContext, f.CapturedPaymentID)
	if err != nil {
		return out, false, err
	}
	defer rows.Close()
	reservations := []payments.RefundReservation{}
	for rows.Next() {
		var r payments.RefundReservation
		var state, approval string
		var confirmed bool
		if err := rows.Scan(&r.OperationID, &r.PaymentID, &r.ProviderRefundID, &r.Total.AmountPaise, &r.Total.Currency, &state, &approval, &confirmed); err != nil {
			return out, false, err
		}
		if !confirmed || len(reservations) >= 500 {
			return out, false, nil
		}
		if state == "not_submitted" {
			state = "approved"
			if approval == "canceled" {
				state = "canceled"
			}
		}
		r.State = payments.RefundExecutionState(state)
		reservations = append(reservations, r)
	}
	if err := rows.Err(); err != nil {
		return out, false, err
	}
	budget, err := payments.RefundBudgetFor(payments.RefundBudgetInput{PaymentID: f.CapturedPaymentID, Captured: f.CapturedTotal, Refunds: observation.Refunds, RefundsComplete: true, Reservations: reservations})
	if err != nil || budget.ProcessedPaise != f.ProcessedRefundPaise {
		return out, false, nil
	}
	out.ProcessedPaise, out.ReservedPaise, out.AvailablePaise = budget.ProcessedPaise, budget.ReservedPaise, budget.AvailablePaise
	return out, true, nil
}

func (s *PaymentStore) OrderRefunds(ctx context.Context, session identity.Session, order string, limit int, after string) (finance.RefundPage, error) {
	if !canonicalID(order) || limit < 1 || limit > 100 || (after != "" && !canonicalID(after)) {
		return finance.RefundPage{}, checkout.ErrValidation
	}
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.RefundPage, error) {
		page := finance.RefundPage{OrderID: order, Refunds: []finance.Refund{}, ReviewReasons: []string{}}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return page, err
		}
		v, a, err := s.refundOrder(ctx, tx, session, order, false)
		if err != nil {
			return page, err
		}
		page.Policy = finance.RefundPolicy{VersionID: v.Order.Quote.PolicyVersionID, Terms: v.Order.Quote.RefundTerms}
		page.CurrentRequestID, err = currentRefundRequest(ctx, tx, order)
		if err != nil {
			return page, err
		}
		var complete bool
		page.Balance, complete, err = refundBalance(ctx, tx, v)
		if err != nil {
			return page, err
		}
		rows, err := tx.Query(ctx, "SELECT id::text FROM app.refund_cases WHERE order_id=$1 AND ($2='' OR id>nullif($2,'')::uuid) ORDER BY id LIMIT $3", order, after, limit+1)
		if err != nil {
			return page, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return page, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			cursor := ids[limit-1]
			page.NextCursor = &cursor
		}
		for _, id := range ids {
			r, _, err := loadRefund(ctx, tx, id, false)
			if err != nil {
				return page, err
			}
			r, err = s.refundActions(ctx, tx, session, r, v, h, historyErr == nil)
			if err != nil {
				return page, err
			}
			page.Refunds = append(page.Refunds, r)
		}
		// Reads remain useful during recovery, but stale evidence never grants a new action.
		ready, err := financialReadCurrent(ctx, tx, h, historyErr == nil)
		if err != nil {
			return page, err
		}
		if !ready || !v.Confirmed {
			page.ReviewReasons = append(page.ReviewReasons, "recovery_unavailable")
		}
		if !complete {
			page.ReviewReasons = append(page.ReviewReasons, "refund_evidence_unavailable")
		}
		a, err = s.accounts.currentActor(ctx, tx, session, false)
		if err != nil {
			return page, err
		}
		page.AllowedActions.Request = ready && v.Confirmed && complete && page.CurrentRequestID == nil && page.Balance.AvailablePaise >= 100 && a.ID == v.Order.Quote.StudentID && a.Role == "student" && a.EmailVerified && a.ProfileComplete
		return page, nil
	})
}

func (s *PaymentStore) Refund(ctx context.Context, session identity.Session, id string) (finance.Refund, error) {
	if !canonicalID(id) {
		return finance.Refund{}, checkout.ErrValidation
	}
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Refund, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return finance.Refund{}, err
		}
		r, _, err := loadRefund(ctx, tx, id, false)
		if err != nil {
			return finance.Refund{}, err
		}
		o, _, err := s.refundOrder(ctx, tx, session, r.OrderID, false)
		if err != nil {
			return finance.Refund{}, err
		}
		return s.refundActions(ctx, tx, session, r, o, h, historyErr == nil)
	})
}

func (s *PaymentStore) FinanceOperation(ctx context.Context, session identity.Session, id string) (finance.Operation, error) {
	if !canonicalID(id) {
		return finance.Operation{}, checkout.ErrValidation
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.Operation{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Operation, error) {
		out := finance.Operation{OperationID: id, Status: "pending"}
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return out, err
		}
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return out, err
		}
		if _, err := s.exportBrowser(ctx, tx, session); err != nil {
			return out, err
		}
		o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
		if errors.Is(err, pgx.ErrNoRows) {
			return out, checkout.ErrNotFound
		}
		if err != nil {
			return out, err
		}
		if err := tx.QueryRow(ctx, "SELECT resource_kind,resource_id FROM app.finance_operation_resources WHERE operation_id=$1", id).Scan(&out.ResourceKind, &out.ResourceID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return out, checkout.ErrNotFound
			}
			return out, err
		}
		if err := s.financeOperationAuthority(ctx, tx, session, o, out); err != nil {
			return out, err
		}
		if o.State == "confirmed" {
			var result financialResult
			if json.Unmarshal(o.Result, &result) != nil {
				return out, checkout.ErrRecovery
			}
			out.Status = "confirmed"
			if result.Error != "" {
				out.Status, out.ErrorCode = "rejected", &result.Error
			}
		}
		_, err = s.exportBrowser(ctx, tx, session)
		return out, err
	})
}
