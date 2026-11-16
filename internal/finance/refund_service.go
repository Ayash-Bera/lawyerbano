package finance

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type RefundRepository interface {
	ClaimRefundDispatch(context.Context, identity.Session, string, string, RevisionRequest) (Operation, error)
	AuthorizeRefundDispatch(context.Context, identity.Session, string, string) (RefundDispatch, error)
	RecordRefundSubmission(context.Context, string, string, payments.RefundDetails) error
	FinanceOperation(context.Context, identity.Session, string) (Operation, error)
}

type RefundReconciler interface {
	Reconcile(context.Context, string) error
}

type RefundService struct {
	repository RefundRepository
	provider   payments.RefundProvider
	reconciler RefundReconciler
}

func NewRefundService(repository RefundRepository, provider payments.RefundProvider, reconciler RefundReconciler) *RefundService {
	return &RefundService{repository, provider, reconciler}
}

func (s *RefundService) Execute(ctx context.Context, session identity.Session, id, key string, in RevisionRequest) (Operation, error) {
	op, err := s.repository.ClaimRefundDispatch(ctx, session, id, key, in)
	if err != nil || op.Status != "confirmed" {
		return op, err
	}
	dispatch, err := s.repository.AuthorizeRefundDispatch(ctx, session, id, key)
	if errors.Is(err, ErrRefundState) {
		// The original claim stays recoverable after consumption or expiry.
		return s.current(ctx, session, key, checkout.ErrPending)
	}
	if err != nil {
		return Operation{}, err
	}
	body, err := payments.RefundPayload(dispatch.Request)
	if err != nil || !bytes.Equal(body, dispatch.Payload) || dispatch.RefundID != id || dispatch.ClaimToken != key || dispatch.OrderID == "" || !time.Now().Before(dispatch.ExpiresAt) {
		return s.current(ctx, session, key, checkout.ErrRecovery)
	}
	callCtx, cancel := context.WithDeadline(ctx, dispatch.ExpiresAt)
	result, callErr := s.provider.CreateRefund(callCtx, dispatch.Request)
	cancel()
	if callErr == nil {
		if result.MerchantContext != dispatch.MerchantContext || result.Receipt != dispatch.Request.Receipt || result.Refund.PaymentID != dispatch.Request.PaymentID || result.Refund.Total != dispatch.Request.Total || result.Refund.ID == "" {
			callErr = checkout.ErrConflict
		} else {
			callErr = s.repository.RecordRefundSubmission(ctx, id, key, result)
		}
	}
	readErr := s.reconciler.Reconcile(ctx, dispatch.OrderID)
	if callErr != nil || readErr != nil {
		return s.current(ctx, session, key, errors.Join(checkout.ErrPending, callErr, readErr))
	}
	return s.current(ctx, session, key, nil)
}

func (s *RefundService) current(ctx context.Context, session identity.Session, key string, cause error) (Operation, error) {
	op, err := s.repository.FinanceOperation(ctx, session, key)
	if err != nil {
		return Operation{}, err
	}
	return op, cause
}
