package assessments

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type RefundWork struct {
	Refund           Refund
	Payment          PaymentWork
	Request          payments.RefundRequest
	ProviderRefundID string
}
type RefundRepository interface {
	Refund(context.Context, identity.Session, string) (Refund, error)
	RequestRefund(context.Context, identity.Session, string, string, RefundInput) (Refund, error)
	DecideRefund(context.Context, identity.Session, string, string, RefundDecision) (Refund, error)
	ClaimAssessmentRefund(context.Context, identity.Session, string) (RefundWork, bool, error)
	AuthorizeAssessmentRefund(context.Context, identity.Session, string) (RefundWork, error)
	RecordAssessmentRefund(context.Context, identity.Session, string, payments.RefundDetails) error
}

func (s *Service) RequestRefund(ctx context.Context, session identity.Session, order, key string, in RefundInput) (Refund, error) {
	r, ok := s.repository.(RefundRepository)
	if !ok {
		return Refund{}, ErrUnavailable
	}
	v, err := r.RequestRefund(ctx, session, order, key, in)
	if err != nil || v.State != "approved" {
		return v, err
	}
	return s.ReconcileRefund(ctx, session, order)
}

func (s *Service) ReconcileRefund(ctx context.Context, session identity.Session, order string) (Refund, error) {
	r, ok := s.repository.(RefundRepository)
	if !ok {
		return Refund{}, ErrUnavailable
	}
	current, err := r.Refund(ctx, session, order)
	if err != nil {
		return current, err
	}
	if current.State != "approved" && current.State != "pending" && current.State != "failed" {
		return current, nil
	}
	w, claimed, err := r.ClaimAssessmentRefund(ctx, session, order)
	if err != nil {
		return current, err
	}
	provider, err := s.providerFor(w.Payment)
	if err != nil {
		return current, err
	}
	var refunds payments.RefundProvider
	if cashfree, ok := provider.(*payments.Cashfree); ok {
		refunds = cashfree.RefundsForOrder(w.Payment.ProviderOrderID)
	} else {
		refunds, _ = provider.(payments.RefundProvider)
	}
	if refunds == nil {
		return current, ErrUnavailable
	}
	// Read the retained provider receipt before repeating any uncertain dispatch.
	var found *payments.RefundDetails
	skip := 0
	complete := false
	for n := 0; n < 20; n++ {
		if _, err = r.AuthorizeAssessmentRefund(ctx, session, order); err != nil {
			return current, err
		}
		page, e := refunds.ListRefunds(ctx, w.Request.PaymentID, payments.PageQuery{Count: 100, Skip: skip})
		if e != nil {
			return r.Refund(ctx, session, order)
		}
		if page.Complete == page.HasMore {
			return current, checkout.ErrPending
		}
		for _, item := range page.Items {
			if item.Receipt == w.Request.Receipt {
				if found != nil {
					return current, ErrConflict
				}
				copy := item
				found = &copy
			} else if item.Refund.Status != "failed" && item.Refund.Status != "cancelled" {
				// A different refund may already reserve the full captured amount.
				return current, ErrConflict
			}
		}
		if page.Complete {
			complete = true
			break
		}
		if len(page.Items) == 0 || page.NextSkip != skip+len(page.Items) {
			return current, checkout.ErrPending
		}
		skip = page.NextSkip
	}
	if !complete {
		return current, checkout.ErrPending
	}
	if found == nil {
		if !claimed && (w.Payment.Binding == nil || w.Payment.Binding.Provider != "cashfree") {
			return r.Refund(ctx, session, order)
		}
		w, err = r.AuthorizeAssessmentRefund(ctx, session, order)
		if err != nil {
			return current, err
		}
		result, e := refunds.CreateRefund(ctx, w.Request)
		if e != nil {
			return r.Refund(ctx, session, order)
		}
		found = &result
	}
	if err = r.RecordAssessmentRefund(ctx, session, order, *found); err != nil {
		return current, err
	}
	if found.Refund.Status == "processed" {
		if err = s.Reconcile(ctx, order); err != nil && !errors.Is(err, checkout.ErrPending) {
			return current, err
		}
	}
	return r.Refund(ctx, session, order)
}
