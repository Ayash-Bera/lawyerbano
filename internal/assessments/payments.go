package assessments

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type Service struct {
	repository Repository
	provider   checkout.Provider
	gateways   *payments.GatewayRegistry
}

func NewService(r Repository, p checkout.Provider) *Service {
	return &Service{repository: r, provider: p}
}
func NewGatewayService(r Repository, gateways *payments.GatewayRegistry) *Service {
	return &Service{repository: r, gateways: gateways}
}
func (s *Service) providerFor(w PaymentWork) (payments.Provider, error) {
	if s.gateways == nil {
		if w.Binding != nil || s.provider == nil {
			return nil, payments.ErrProviderDisabled
		}
		return s.provider, nil
	}
	var binding payments.GatewayBinding
	if w.Binding == nil {
		var err error
		binding, err = payments.LegacyRazorpayBinding(w.Merchant)
		if err != nil {
			return nil, err
		}
	} else {
		binding = *w.Binding
	}
	if binding.MerchantContext != w.Merchant {
		return nil, payments.ErrInvalidProviderConfig
	}
	return s.gateways.Resolve(binding)
}
func Matches(w PaymentWork, p payments.ProviderOrder) bool {
	if w.Binding != nil {
		if p.CheckoutIdentity == nil || w.Customer == nil {
			return false
		}
		identity := p.CheckoutIdentity
		if identity.LocalOrderID != w.Order.ID || identity.QuoteID != w.Order.Choice.ID || identity.CustomerID != w.Customer.ID || identity.CustomerPhone != w.Customer.Phone || !identity.ExpiresAt.Equal(w.Order.ExpiresAt.Truncate(time.Second)) {
			return false
		}
	}
	return payments.SameGateway(w.Binding, p.Binding) && p.ID != "" && p.Receipt == w.Receipt && p.MerchantContext == w.Merchant && !p.PartialPayment && p.Total.AmountPaise == w.Order.Choice.TotalPaise && p.Total.Currency == w.Order.Choice.Currency
}
func (s *Service) Create(ctx context.Context, session identity.Session, key string, in CreateOrder) (Order, error) {
	if !ID(key) || in.Validate() != nil {
		return Order{}, ErrValidation
	}
	o, e := s.repository.Prepare(ctx, session, key, in)
	if e != nil {
		return o, e
	}
	if o.Status != "pending" || !o.ServerNow.Before(o.ExpiresAt) {
		return o, nil
	}
	w, e := s.repository.Work(ctx, o.ID)
	if e != nil {
		return o, e
	}
	if w.ProviderOrderID != "" {
		return o, nil
	}
	provider, e := s.providerFor(w)
	if e != nil {
		return o, errors.Join(checkout.ErrPaymentUnavailable, e)
	}
	if w.Dispatch == "prepared" {
		var claimed bool
		w, claimed, e = s.repository.Claim(ctx, session, o.ID)
		if e != nil {
			return o, e
		}
		if claimed {
			w, e = s.repository.AuthorizePayment(ctx, session, o.ID)
			if e != nil {
				return o, e
			}
			p, err := provider.CreateOrder(ctx, payments.CreateOrderRequest{Total: payments.Money{AmountPaise: w.Order.Choice.TotalPaise, Currency: w.Order.Choice.Currency}, Receipt: w.Receipt, LocalOrderID: o.ID, QuoteID: w.Order.Choice.ID, Customer: w.Customer, ExpiresAt: w.Order.ExpiresAt, IdempotencyKey: o.ID})
			if err == nil {
				if !Matches(w, p) {
					return o, checkout.ErrPending
				}
				if e = s.repository.Associate(ctx, o.ID, p); e != nil {
					return o, e
				}
				return s.repository.Order(ctx, session, o.ID)
			}
			var providerErr *payments.ProviderError
			if errors.As(err, &providerErr) && providerErr.Kind == payments.Unsent {
				if e = s.repository.ReleaseUnsent(ctx, o.ID); e != nil {
					return o, e
				}
				return o, checkout.ErrPaymentUnavailable
			}
		}
	}
	if e = s.recover(ctx, w); e != nil {
		return o, e
	}
	return s.repository.Order(ctx, session, o.ID)
}
func (s *Service) recover(ctx context.Context, w PaymentWork) error {
	provider, err := s.providerFor(w)
	if err != nil {
		return errors.Join(checkout.ErrPaymentUnavailable, err)
	}
	var found *payments.ProviderOrder
	skip := 0
	for n := 0; n < 20; n++ {
		// Refresh authority before each provider read, including receipt recovery.
		current, e := s.repository.Work(ctx, w.Order.ID)
		if e != nil {
			return e
		}
		if current.ProviderOrderID != "" {
			return nil
		}
		p, e := provider.FindOrdersByReceipt(ctx, payments.ReceiptQuery{Receipt: w.Receipt, Page: payments.PageQuery{Count: 100, Skip: skip}})
		if e != nil {
			return errors.Join(checkout.ErrPaymentUnavailable, e)
		}
		if p.Complete == p.HasMore {
			return checkout.ErrPending
		}
		for _, v := range p.Items {
			if v.Receipt != w.Receipt {
				continue
			}
			if found != nil || !Matches(w, v) {
				return checkout.ErrPending
			}
			item := v
			found = &item
		}
		if p.Complete {
			if found == nil {
				return checkout.ErrPending
			}
			return s.repository.Associate(ctx, w.Order.ID, *found)
		}
		if len(p.Items) == 0 || p.NextSkip != skip+len(p.Items) {
			return checkout.ErrPending
		}
		skip = p.NextSkip
	}
	return checkout.ErrPending
}
func (s *Service) Verify(ctx context.Context, session identity.Session, id string, in checkout.Verification) (Order, error) {
	o, e := s.repository.Order(ctx, session, id)
	if e != nil {
		return o, e
	}
	w, e := s.repository.Work(ctx, id)
	if e != nil {
		return o, e
	}
	if w.Binding != nil {
		return o, ErrValidation
	}
	provider, e := s.providerFor(w)
	if e != nil {
		return o, errors.Join(checkout.ErrPaymentUnavailable, e)
	}
	verifier, ok := provider.(interface {
		VerifyCheckout(string, string, string) error
	})
	if !ok || w.ProviderOrderID == "" || in.OrderID != w.ProviderOrderID || in.PaymentID == "" || verifier.VerifyCheckout(in.OrderID, in.PaymentID, in.Signature) != nil {
		return o, ErrValidation
	}
	p, e := provider.FetchOrder(ctx, w.ProviderOrderID)
	if e != nil {
		return o, errors.Join(checkout.ErrPaymentUnavailable, e)
	}
	if !Matches(w, p) {
		return o, ErrConflict
	}
	payment, e := provider.FetchPayment(ctx, in.PaymentID)
	if e != nil {
		return o, errors.Join(checkout.ErrPaymentUnavailable, e)
	}
	e = s.observe(ctx, w, p, payment)
	if e != nil {
		return o, e
	}
	return s.repository.Order(ctx, session, id)
}
func (s *Service) observe(ctx context.Context, w PaymentWork, o payments.ProviderOrder, p payments.ProviderPayment) error {
	provider, err := s.providerFor(w)
	if err != nil {
		return errors.Join(checkout.ErrPaymentUnavailable, err)
	}
	if !payments.SameGateway(w.Binding, p.Binding) {
		return ErrConflict
	}
	v := payments.VerifiedObservation{Order: o, Payment: p, Refunds: []payments.ProviderRefund{}, RefundsObservedAt: time.Now().UTC()}
	if p.Captured && (p.Status == "captured" || p.Status == "refunded") {
		v.CaptureTiming = payments.CaptureEvidence{Kind: payments.ServerObserved, CapturedBy: time.Now().UTC(), Reference: "provider payment response:" + p.ID}
	}
	var readErr error
	if p.Captured {
		readErr = func() error {
			skip := 0
			seen := map[string]bool{}
			for n := 0; n < 20; n++ {
				if _, e := s.repository.Work(ctx, w.Order.ID); e != nil {
					return e
				}
				var page payments.RefundPage
				var e error
				if reader, ok := provider.(payments.OrderPaymentRefundReader); ok {
					page, e = reader.ListOrderPaymentRefunds(ctx, o.ID, p.ID, payments.PageQuery{Count: 100, Skip: skip})
				} else {
					page, e = provider.ListPaymentRefunds(ctx, p.ID, payments.PageQuery{Count: 100, Skip: skip})
				}
				if e != nil {
					return e
				}
				if page.Complete == page.HasMore {
					return checkout.ErrPaymentUnavailable
				}
				for _, r := range page.Items {
					if !payments.SameGateway(w.Binding, r.Binding) || r.ID == "" || seen[r.ID] || r.PaymentID != p.ID || r.Total.Currency != p.Total.Currency || r.Total.AmountPaise <= 0 || r.Total.AmountPaise > p.Total.AmountPaise-v.ProcessedRefundPaise {
						return ErrConflict
					}
					seen[r.ID] = true
					if r.Status == "processed" {
						v.ProcessedRefundPaise += r.Total.AmountPaise
					}
					v.Refunds = append(v.Refunds, r)
				}
				if page.Complete {
					v.RefundsComplete = true
					return nil
				}
				if len(page.Items) == 0 || page.NextSkip != skip+len(page.Items) {
					return checkout.ErrPaymentUnavailable
				}
				skip = page.NextSkip
			}
			return checkout.ErrPaymentUnavailable
		}()
	}
	v.RefundsObservedAt = time.Now().UTC()
	if w.Binding != nil && v.RefundsComplete {
		v.Payment.AmountRefundedPaise = v.ProcessedRefundPaise
	}
	if err := s.repository.Observe(ctx, w.Order.ID, v); err != nil {
		return err
	}
	if readErr != nil {
		return errors.Join(checkout.ErrPaymentUnavailable, readErr)
	}
	return nil
}
func (s *Service) Reconcile(ctx context.Context, id string) error {
	w, e := s.repository.Work(ctx, id)
	if e != nil {
		return e
	}
	if w.Dispatch == "prepared" {
		return nil
	}
	provider, e := s.providerFor(w)
	if e != nil {
		return errors.Join(checkout.ErrPaymentUnavailable, e)
	}
	if w.ProviderOrderID == "" {
		if e = s.recover(ctx, w); e != nil {
			return e
		}
		w, e = s.repository.Work(ctx, id)
		if e != nil {
			return e
		}
	}
	o, e := provider.FetchOrder(ctx, w.ProviderOrderID)
	if e != nil {
		return errors.Join(checkout.ErrPaymentUnavailable, e)
	}
	if !Matches(w, o) {
		return ErrConflict
	}
	skip := 0
	seen := map[string]bool{}
	all := []payments.ProviderPayment{}
	for n := 0; n < 20; n++ {
		if _, e = s.repository.Work(ctx, id); e != nil {
			return e
		}
		var page payments.PaymentPage
		if w.Binding != nil {
			reader, ok := provider.(payments.OrderPaymentStateReader)
			if !ok {
				return checkout.ErrPaymentUnavailable
			}
			page, e = reader.ListOrderPaymentStates(ctx, o.ID, payments.PageQuery{Count: 100, Skip: skip})
		} else {
			page, e = provider.ListOrderPayments(ctx, o.ID, payments.PageQuery{Count: 100, Skip: skip})
		}
		if e != nil {
			return errors.Join(checkout.ErrPaymentUnavailable, e)
		}
		if page.Complete == page.HasMore {
			return checkout.ErrPending
		}
		for _, p := range page.Items {
			if !payments.SameGateway(w.Binding, p.Binding) || p.ID == "" || seen[p.ID] || p.OrderID != o.ID || p.MerchantContext != w.Merchant {
				return ErrConflict
			}
			seen[p.ID] = true
			all = append(all, p)
		}
		if page.Complete {
			for _, p := range all {
				if e = s.observe(ctx, w, o, p); e != nil {
					return e
				}
			}
			return nil
		}
		if len(page.Items) == 0 || page.NextSkip != skip+len(page.Items) {
			return checkout.ErrPending
		}
		skip = page.NextSkip
	}
	return checkout.ErrPending
}
func (s *Service) ReconcileAccount(ctx context.Context, session identity.Session, id string) (Order, error) {
	o, e := s.repository.Order(ctx, session, id)
	if e != nil {
		return o, e
	}
	if e = s.Reconcile(ctx, id); e != nil {
		return o, e
	}
	return s.repository.Order(ctx, session, id)
}
