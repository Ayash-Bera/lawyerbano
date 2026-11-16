package checkout

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func (s *Service) View(ctx context.Context, session identity.Session, id string) (Order, error) {
	v, err := s.repository.Order(ctx, session, id)
	if err != nil {
		return Order{}, err
	}
	if err = s.repository.CheckHistory(ctx); err != nil {
		return s.pendingOwnedView(ctx, session, id)
	}
	parameters, err := s.repository.AuthorizeCheckout(ctx, session, id)
	switch {
	case err == nil:
		v.Order.AllowedActions.OpenCheckout = true
		v.Order.Checkout = &parameters
	case errors.Is(err, ErrRecovery), errors.Is(err, ErrPending), errors.Is(err, identity.ErrRecoveryUnavailable):
		return s.pendingOwnedView(ctx, session, id)
	case errors.Is(err, ErrQuoteExpired), errors.Is(err, ErrConflict), errors.Is(err, ErrOfferChanged), errors.Is(err, identity.ErrForbidden):
		// Purchase eligibility does not establish current permission to read history.
		v, err = s.repository.Order(ctx, session, id)
		if err != nil {
			return Order{}, err
		}
		if err = s.repository.CheckHistory(ctx); err != nil {
			return s.pendingOwnedView(ctx, session, id)
		}
	default:
		return Order{}, err
	}
	v.Order.AllowedActions.Reconcile = v.Confirmed && v.DispatchState != "rejected"
	v.Order.AllowedActions.Verify = v.Confirmed && v.Order.ProviderOrderID != nil
	return v.Order, nil
}

func (s *Service) pendingOwnedView(ctx context.Context, session identity.Session, id string) (Order, error) {
	v, err := s.repository.Order(ctx, session, id)
	if err != nil {
		return Order{}, err
	}
	v.Order.EnrollmentState = nil
	v.Order.ReconciliationState = "pending"
	v.Order.AllowedActions = AllowedActions{}
	v.Order.Checkout = nil
	return v.Order, nil
}

func (s *Service) List(ctx context.Context, session identity.Session, limit int, cursor string) (OrderPage, error) {
	page, err := s.repository.Orders(ctx, session, limit, cursor)
	if err != nil {
		return page, err
	}
	for i := range page.Orders {
		page.Orders[i], err = s.View(ctx, session, page.Orders[i].ID)
		if err != nil {
			return OrderPage{}, err
		}
	}
	return page, nil
}
