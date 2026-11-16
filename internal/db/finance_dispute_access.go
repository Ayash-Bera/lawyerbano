package db

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) ChangeDisputeAccess(ctx context.Context, session identity.Session, id, key string, in finance.DisputeAccessRequest) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(key) || in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 || (in.Decision != "suspend" && in.Decision != "release_suspension") || finance.ValidateRefundRequest(finance.RequestRefund{Reason: in.Reason}) != nil {
		return finance.Operation{}, checkout.ErrValidation
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.Operation{}, err
	}
	var orderID string
	if err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, e := s.reportActor(ctx, tx, session, true); e != nil {
			return e
		}
		d, _, e := loadDispute(ctx, tx, id, s.options.MerchantContext, false)
		if e != nil {
			return e
		}
		if d.OrderID == nil {
			return checkout.ErrConflict
		}
		orderID = *d.OrderID
		return nil
	}); err != nil {
		return finance.Operation{}, err
	}
	check := func(ctx context.Context, tx pgx.Tx) (finance.Dispute, checkout.StoredOrder, error) {
		if e := checkReportFence(ctx, tx, fence); e != nil {
			return finance.Dispute{}, checkout.StoredOrder{}, e
		}
		if _, e := s.reportActor(ctx, tx, session, true); e != nil {
			return finance.Dispute{}, checkout.StoredOrder{}, e
		}
		o, e := loadOrder(ctx, tx, orderID, true)
		if e != nil {
			return finance.Dispute{}, o, e
		}
		d, _, e := loadDispute(ctx, tx, id, s.options.MerchantContext, true)
		if e != nil {
			return d, o, e
		}
		if d.OrderID == nil || *d.OrderID != orderID || d.Revision != in.ExpectedRevision || !o.Confirmed || !o.State.Financial.Captured || d.ProviderPaymentID != o.State.Financial.CapturedPaymentID {
			return d, o, checkout.ErrConflict
		}
		var last, change string
		if e = tx.QueryRow(ctx, "SELECT last_operation_id,change_operation_id FROM app.finance_disputes WHERE id=$1", id).Scan(&last, &change); e != nil {
			return d, o, e
		}
		if _, e = confirmedReportOperation(ctx, tx, change); e != nil {
			return d, o, e
		}
		if last != key {
			if _, e = confirmedReportOperation(ctx, tx, last); e != nil {
				return d, o, e
			}
		}
		var enrolled bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.purchase_enrollments e JOIN app.financial_operations f ON f.id=e.change_operation_id WHERE e.order_id=$1 AND e.payment_id=$2 AND f.state='confirmed')`, orderID, o.State.Financial.CapturedPaymentID).Scan(&enrolled); e != nil {
			return d, o, e
		}
		if !enrolled || d.AccessSuspended == (in.Decision == "suspend") {
			return d, o, checkout.ErrConflict
		}
		_, e = s.reportActor(ctx, tx, session, true)
		return d, o, e
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if _, _, e := check(ctx, tx); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'dispute',$2)`, key, id); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, "UPDATE app.finance_disputes SET last_operation_id=$2 WHERE id=$1", id, key)
		return e
	}
	_, opErr := s.critical(ctx, key, "dispute_access", session.Account.ID, orderID, struct {
		ID      string
		Request finance.DisputeAccessRequest
	}{id, in}, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		d, o, e := check(ctx, tx)
		if e != nil {
			return nil, e
		}
		if _, e = tx.Exec(ctx, "UPDATE app.finance_disputes SET access_suspended=$2,revision=revision+1,change_operation_id=$3 WHERE id=$1", id, in.Decision == "suspend", key); e != nil {
			return nil, e
		}
		var held bool
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.finance_disputes WHERE order_id=$1 AND access_suspended),clock_timestamp()", orderID).Scan(&held, &now); e != nil {
			return nil, e
		}
		state, e := finance.DisputeAccess(o.State, held, now.UTC())
		if e != nil {
			return nil, e
		}
		body, e := json.Marshal(state)
		if e != nil {
			return nil, e
		}
		reasons := []string{}
		for _, reason := range o.Order.ReviewReasons {
			if reason != "dispute_suspended" && (reason != "suspended" || state.Access.EnrollmentState == entitlements.Suspended) {
				reasons = append(reasons, reason)
			}
		}
		if held {
			reasons = append(reasons, "dispute_suspended")
		}
		projection := "complete"
		if len(reasons) > 0 {
			projection = "review_required"
		}
		reasonBody, _ := json.Marshal(reasons)
		if _, e = tx.Exec(ctx, `UPDATE app.checkout_orders SET purchase_state=$2,review_reasons=$3::jsonb,reconciliation_state=$4,change_operation_id=$5,revision=revision+1,updated_at=$6 WHERE id=$1`, orderID, body, string(reasonBody), projection, key, now); e != nil {
			return nil, e
		}
		if _, e = tx.Exec(ctx, `UPDATE app.purchase_enrollments SET state=$2,change_operation_id=$3 WHERE order_id=$1`, orderID, state.Access.EnrollmentState, key); e != nil {
			return nil, e
		}
		if _, e = tx.Exec(ctx, `INSERT INTO app.finance_dispute_access(id,dispute_id,order_id,actor_id,decision,reason,revision,resulting_state,decided_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, key, id, orderID, session.Account.ID, in.Decision, in.Reason, d.Revision+1, body, now); e != nil {
			return nil, e
		}
		audit, e := reportAudit(ctx, tx, session.Account.ID, id, key, "dispute_access", d.Revision+1, in.Reason)
		if e != nil {
			return nil, e
		}
		if _, e = s.reportActor(ctx, tx, session, true); e != nil {
			return nil, e
		}
		return map[string]any{"dispute_id": id, "order_id": orderID, "decision": in.Decision, "reason": in.Reason, "revision": d.Revision + 1, "state": state, "remaining_dispute_hold": held, "decision_at": now.UTC(), "audit_id": audit}, nil
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	out, err := s.reportOperation(ctx, session, key)
	if err != nil {
		return finance.Operation{}, err
	}
	return out, opErr
}
