package db

import (
	"context"
	"errors"
	"math"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) refundActions(ctx context.Context, tx pgx.Tx, session identity.Session, r finance.Refund, o checkout.StoredOrder, h financialHistory, verified bool) (finance.Refund, error) {
	a, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return r, err
	}
	ready, err := financialReadCurrent(ctx, tx, h, verified)
	if err != nil {
		return r, err
	}
	if !ready || !o.Confirmed || r.OperationStatus != "confirmed" || a.Role != "super_admin" || !a.EmailVerified || !a.ProfileComplete {
		return r, nil
	}
	var claimed, live bool
	if err = tx.QueryRow(ctx, "SELECT claim_token IS NOT NULL,coalesce(claim_expires_at>clock_timestamp(),false) FROM app.refund_cases WHERE id=$1", r.ID).Scan(&claimed, &live); err != nil {
		return r, err
	}
	r.AllowedActions.Cancel = !claimed && r.ExecutionStatus == "not_submitted" && (r.ApprovalStatus == "requested" || r.ApprovalStatus == "approved")
	r.AllowedActions.Reject = r.ApprovalStatus == "requested" && r.ExecutionStatus == "not_submitted"
	r.AllowedActions.Reconcile = o.State.Financial.Captured && o.Order.ProviderOrderID != nil
	balance, complete, err := refundBalance(ctx, tx, o)
	if err != nil {
		return r, err
	}
	_, _, err = refundApprovalEvidence(ctx, tx, o)
	if err != nil && !errors.Is(err, finance.ErrRefundEvidence) {
		return r, err
	}
	if complete && err == nil {
		r.AllowedActions.Approve = r.AllowedActions.Reject && balance.AvailablePaise >= 100
		r.AllowedActions.Execute = r.ApprovalStatus == "approved" && r.ProviderRefundID == nil && !live && (r.ExecutionStatus == "not_submitted" || r.ExecutionStatus == "unknown")
	}
	_, err = s.accounts.currentActor(ctx, tx, session, false)
	return r, err
}

func (s *PaymentStore) StaffRefunds(ctx context.Context, session identity.Session, limit int, after, approval string) (finance.StaffRefundPage, error) {
	if limit < 1 || limit > 100 || (after != "" && !canonicalID(after)) || (approval != "" && approval != "requested" && approval != "approved" && approval != "rejected" && approval != "canceled") {
		return finance.StaffRefundPage{}, checkout.ErrValidation
	}
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.StaffRefundPage, error) {
		out := finance.StaffRefundPage{Refunds: []finance.Refund{}}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return out, err
		}
		if _, err := s.accounts.currentActor(ctx, tx, session, true); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, "SELECT id::text FROM app.refund_cases WHERE ($1='' OR approval_status=$1) AND ($2='' OR id>nullif($2,'')::uuid) ORDER BY id LIMIT $3", approval, after, limit+1)
		if err != nil {
			return out, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return out, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			cursor := ids[limit-1]
			out.NextCursor = &cursor
		}
		for _, id := range ids {
			r, _, err := loadRefund(ctx, tx, id, false)
			if err != nil {
				return out, err
			}
			o, err := loadOrder(ctx, tx, r.OrderID, false)
			if err != nil {
				return out, err
			}
			r, err = s.refundActions(ctx, tx, session, r, o, h, historyErr == nil)
			if err != nil {
				return out, err
			}
			out.Refunds = append(out.Refunds, r)
		}
		_, err = s.accounts.currentActor(ctx, tx, session, true)
		return out, err
	})
}

func (s *PaymentStore) QueueRefundReconciliation(ctx context.Context, session identity.Session, id, key string, in finance.RevisionRequest) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(key) || in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 {
		return finance.Operation{}, checkout.ErrValidation
	}
	return s.changeRefund(ctx, session, id, key, "refund_reconcile", in.ExpectedRevision, in, func(ctx context.Context, tx pgx.Tx, r finance.Refund, o checkout.StoredOrder) (any, error) {
		if !o.State.Financial.Captured || o.Order.ProviderOrderID == nil {
			return nil, finance.ErrRefundState
		}
		if _, err := tx.Exec(ctx, "SELECT app.enqueue_payment_job('payment_reconcile',$1)", r.OrderID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.refund_cases SET change_operation_id=$2,revision=revision+1,updated_at=clock_timestamp() WHERE id=$1", id, key); err != nil {
			return nil, err
		}
		audit, err := refundDispatchAudit(ctx, tx, r, key, session.Account.ID, "refund_reconcile")
		if err != nil {
			return nil, err
		}
		return map[string]any{"refund_id": id, "order_id": r.OrderID, "revision": r.Revision + 1, "queued": true, "audit_id": audit}, nil
	})
}
