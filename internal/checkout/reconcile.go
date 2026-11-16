package checkout

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

func (s *Service) Verify(ctx context.Context, session identity.Session, id string, in Verification) (Order, error) {
	stored, err := s.repository.Order(ctx, session, id)
	if err != nil {
		return Order{}, err
	}
	if stored.Order.ProviderOrderID == nil || in.OrderID != *stored.Order.ProviderOrderID || in.PaymentID == "" || in.Signature == "" {
		return stored.Order, ErrValidation
	}
	if err = s.repository.CheckHistory(ctx); err != nil {
		return stored.Order, err
	}
	if err = s.provider.VerifyCheckout(*stored.Order.ProviderOrderID, in.PaymentID, in.Signature); err != nil {
		return stored.Order, ErrValidation
	}
	order, err := s.provider.FetchOrder(ctx, *stored.Order.ProviderOrderID)
	if err != nil {
		return stored.Order, errors.Join(ErrPaymentUnavailable, err)
	}
	if !matchesOrder(stored, order) {
		return stored.Order, ErrConflict
	}
	payment, err := s.provider.FetchPayment(ctx, in.PaymentID)
	observedAt := s.now().UTC()
	if err != nil {
		return stored.Order, errors.Join(ErrPaymentUnavailable, err)
	}
	if err = s.observePayment(ctx, stored, order, payment, observedAt); err != nil {
		return stored.Order, err
	}
	current, err := s.repository.Order(ctx, session, id)
	return current.Order, err
}

func (s *Service) observePayment(ctx context.Context, stored StoredOrder, order payments.ProviderOrder, payment payments.ProviderPayment, observedAt time.Time) error {
	if payment.OrderID != order.ID || payment.MerchantContext != stored.Snapshot.MerchantContext {
		return ErrConflict
	}
	v := payments.VerifiedObservation{Order: order, Payment: payment, Refunds: []payments.ProviderRefund{}, RefundsObservedAt: observedAt}
	if payment.Captured && (payment.Status == "captured" || payment.Status == "refunded") {
		v.CaptureTiming = payments.CaptureEvidence{Kind: payments.ServerObserved, CapturedBy: observedAt, Reference: "provider payment response:" + payment.ID}
	}
	var readErr error
	var details []payments.RefundDetails
	observer, supportsDetails := s.repository.(refundObserver)
	if payment.Captured {
		if provider, ok := s.provider.(payments.RefundProvider); ok && supportsDetails {
			details, v.ProcessedRefundPaise, v.RefundsComplete, readErr = refundDetails(ctx, provider, payment)
			for _, detail := range details {
				v.Refunds = append(v.Refunds, detail.Refund)
			}
		} else {
			v.Refunds, v.ProcessedRefundPaise, v.RefundsComplete, readErr = s.refunds(ctx, payment)
		}
		v.RefundsObservedAt = s.now().UTC()
	}
	var observeErr error
	if details != nil && v.RefundsComplete {
		observeErr = observer.ObserveRefunds(ctx, stored.Order.ID, v, details)
	} else {
		observeErr = s.repository.Observe(ctx, stored.Order.ID, v)
	}
	if observeErr != nil {
		return observeErr
	}
	if readErr != nil {
		return errors.Join(ErrPaymentUnavailable, readErr)
	}
	return nil
}

func (s *Service) refunds(ctx context.Context, payment payments.ProviderPayment) ([]payments.ProviderRefund, int64, bool, error) {
	items := []payments.ProviderRefund{}
	seen := map[string]bool{}
	skip := 0
	var sum int64
	for i := 0; i < 20; i++ {
		page, err := s.provider.ListPaymentRefunds(ctx, payment.ID, payments.PageQuery{Count: 100, Skip: skip})
		if err != nil {
			return items, sum, false, err
		}
		if page.Complete == page.HasMore {
			return items, sum, false, ErrPaymentUnavailable
		}
		for _, r := range page.Items {
			if r.ID == "" || seen[r.ID] || r.PaymentID != payment.ID || r.Total.Currency != payment.Total.Currency || r.Total.AmountPaise <= 0 || r.Total.AmountPaise > payment.Total.AmountPaise {
				return items, sum, false, ErrPaymentUnavailable
			}
			seen[r.ID] = true
			if r.Status == "processed" {
				if r.Total.AmountPaise > payment.Total.AmountPaise-sum {
					return items, sum, false, ErrPaymentUnavailable
				}
				sum += r.Total.AmountPaise
			}
			items = append(items, r)
		}
		if page.Complete {
			return items, sum, true, nil
		}
		if len(page.Items) == 0 || page.NextSkip != skip+len(page.Items) {
			return items, sum, false, ErrPaymentUnavailable
		}
		skip = page.NextSkip
	}
	return items, sum, false, ErrPaymentUnavailable
}

func (s *Service) Reconcile(ctx context.Context, id string) error {
	stored, err := s.repository.LoadForReconciliation(ctx, id)
	if err != nil {
		return err
	}
	if stored.DispatchState == "prepared" || stored.DispatchState == "rejected" {
		return nil
	}
	if stored.Order.ProviderOrderID == nil {
		if err = s.associateReceipt(ctx, stored); err != nil {
			return err
		}
		stored, err = s.repository.LoadForReconciliation(ctx, id)
		if err != nil {
			return err
		}
	}
	if stored.Order.ProviderOrderID == nil {
		return ErrPending
	}
	order, err := s.provider.FetchOrder(ctx, *stored.Order.ProviderOrderID)
	if err != nil {
		return errors.Join(ErrPaymentUnavailable, err)
	}
	if !matchesOrder(stored, order) {
		return ErrConflict
	}
	type observed struct {
		payment payments.ProviderPayment
		at      time.Time
	}
	list := []observed{}
	seen := map[string]bool{}
	skip := 0
	complete := false
	for i := 0; i < 20; i++ {
		page, err := s.provider.ListOrderPayments(ctx, order.ID, payments.PageQuery{Count: 100, Skip: skip})
		at := s.now().UTC()
		if err != nil {
			return errors.Join(ErrPaymentUnavailable, err)
		}
		if page.Complete == page.HasMore {
			return ErrPaymentUnavailable
		}
		for _, p := range page.Items {
			if p.ID == "" || seen[p.ID] || p.OrderID != order.ID || p.MerchantContext != stored.Snapshot.MerchantContext {
				return ErrConflict
			}
			seen[p.ID] = true
			list = append(list, observed{p, at})
		}
		if page.Complete {
			complete = true
			break
		}
		if len(page.Items) == 0 || page.NextSkip != skip+len(page.Items) {
			return ErrPaymentUnavailable
		}
		skip = page.NextSkip
	}
	if !complete {
		return ErrPaymentUnavailable
	}
	for _, v := range list {
		if err = s.observePayment(ctx, stored, order, v.payment, v.at); err != nil {
			return fmt.Errorf("reconcile payment observation: %w", err)
		}
	}
	return nil
}
