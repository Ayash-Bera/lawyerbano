package db

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func staffFinance(a models.Account) bool {
	return a.EmailVerified && a.ProfileComplete && (a.Role == "super_admin" || a.Role == "admin")
}

func (s *PaymentStore) refundOrder(ctx context.Context, tx pgx.Tx, session identity.Session, id string, lock bool) (checkout.StoredOrder, models.Account, error) {
	v, err := loadOrder(ctx, tx, id, lock)
	if err != nil {
		return v, models.Account{}, err
	}
	a, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return v, a, err
	}
	if a.ID != v.Order.Quote.StudentID && !staffFinance(a) {
		return checkout.StoredOrder{}, a, checkout.ErrNotFound
	}
	return v, a, nil
}

func currentRefundRequest(ctx context.Context, tx pgx.Tx, order string) (*string, error) {
	var id string
	var state string
	var result []byte
	var refund, approval, execution *string
	err := tx.QueryRow(ctx, `SELECT o.id,o.state,o.result_body,c.refund_id,r.approval_status,r.execution_status FROM app.refund_current_requests c JOIN app.financial_operations o ON o.id=c.operation_id LEFT JOIN app.refund_cases r ON r.id=c.refund_id WHERE c.order_id=$1`, order).Scan(&id, &state, &result, &refund, &approval, &execution)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if state != "confirmed" {
		return &id, nil
	}
	var r financialResult
	if json.Unmarshal(result, &r) != nil {
		return nil, checkout.ErrRecovery
	}
	if r.Error != "" {
		return nil, nil
	}
	if refund == nil || approval == nil || execution == nil {
		return nil, checkout.ErrRecovery
	}
	if *approval == "rejected" || *approval == "canceled" || *execution == "processed" || *execution == "failed" || *execution == "canceled" {
		return nil, nil
	}
	return refund, nil
}

func (s *PaymentStore) checkRefundRequest(ctx context.Context, tx pgx.Tx, session identity.Session, order, id string) (checkout.StoredOrder, error) {
	v, a, err := s.refundOrder(ctx, tx, session, order, true)
	if err != nil {
		return v, err
	}
	if a.ID != v.Order.Quote.StudentID || a.Role != "student" || !a.EmailVerified || !a.ProfileComplete {
		return v, identity.ErrForbidden
	}
	if !v.Confirmed {
		return v, checkout.ErrRecovery
	}
	if !v.State.Financial.Captured || v.State.Financial.CapturedTotal.AmountPaise-v.State.Financial.ProcessedRefundPaise < 100 {
		return v, finance.ErrRefundState
	}
	current, err := currentRefundRequest(ctx, tx, order)
	if err != nil {
		return v, err
	}
	if current != nil && *current != id {
		return v, finance.ErrRefundState
	}
	return v, nil
}

func (s *PaymentStore) RequestRefund(ctx context.Context, session identity.Session, order, id string, in finance.RequestRefund) (finance.Operation, error) {
	if !canonicalID(order) || !canonicalID(id) || finance.ValidateRefundRequest(in) != nil {
		return finance.Operation{}, checkout.ErrValidation
	}
	if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return err
		}
		_, _, err := s.refundOrder(ctx, tx, session, order, false)
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.financial_operations WHERE id=$1)", id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			_, err = s.checkRefundRequest(ctx, tx, session, order, id)
		}
		return err
	}); err != nil {
		return finance.Operation{}, err
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return err
		}
		if _, err := s.checkRefundRequest(ctx, tx, session, order, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'refund',$1)`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO app.refund_current_requests(order_id,operation_id) VALUES($1,$2) ON CONFLICT(order_id) DO UPDATE SET operation_id=excluded.operation_id,refund_id=NULL,created_at=clock_timestamp()`, order, id)
		return err
	}
	_, opErr := s.critical(ctx, id, "refund_request", session.Account.ID, order, in, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, err := s.checkRefundRequest(ctx, tx, session, order, id)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.refund_cases(id,order_id,requester_id,policy_version_id,reason,change_operation_id,last_operation_id) VALUES($1,$2,$3,$4,$5,$1,$1)`, id, order, session.Account.ID, v.Order.Quote.PolicyVersionID, in.Reason); err != nil {
			return nil, err
		}
		tag, err := tx.Exec(ctx, "UPDATE app.refund_current_requests SET refund_id=$2 WHERE order_id=$1 AND operation_id=$2", order, id)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() != 1 {
			return nil, checkout.ErrConflict
		}
		r, _, err := loadRefund(ctx, tx, id, false)
		if err != nil {
			return nil, err
		}
		audit := uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$4,'refund_request',$2,1,$2,$3)`, audit, id, in.Reason, session.Account.ID); err != nil {
			return nil, err
		}
		return map[string]any{"refund": r, "student_id": v.Order.Quote.StudentID, "policy": finance.RefundPolicy{VersionID: v.Order.Quote.PolicyVersionID, Terms: v.Order.Quote.RefundTerms}, "snapshot_hash": v.SnapshotHash, "audit_id": audit}, nil
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	op, err := s.FinanceOperation(ctx, session, id)
	if err != nil {
		return finance.Operation{}, err
	}
	return op, opErr
}
