package checkout

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func (s *Service) View(ctx context.Context, session identity.Session, id string) (Order, error) {
	v, err := s.repository.Order(ctx, session, id)
	if err != nil {
		return Order{}, err
	}
	if err = s.repository.CheckHistory(ctx); err != nil {
		v.Order.EnrollmentState = nil
		v.Order.ReconciliationState = "pending"
		return v.Order, nil
	}
	v.Order.AllowedActions.Reconcile = v.Confirmed && v.DispatchState != "rejected"
	v.Order.AllowedActions.Verify = v.Confirmed && v.Order.ProviderOrderID != nil
	if parameters, err := s.repository.AuthorizeCheckout(ctx, session, id); err == nil {
		v.Order.AllowedActions.OpenCheckout = true
		v.Order.Checkout = &parameters
	}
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
