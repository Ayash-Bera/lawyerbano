package checkout

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type Service struct {
	repository Repository
	provider   Provider
	now        func() time.Time
}

func NewService(repository Repository, provider Provider) *Service {
	return &Service{repository: repository, provider: provider, now: time.Now}
}

func (s *Service) Create(ctx context.Context, session identity.Session, id string, in CreateRequest) (Order, error) {
	stored, _, err := s.repository.PrepareOrder(ctx, session, id, in)
	if err != nil {
		return stored.Order, err
	}
	if stored.Order.ProviderOrderID != nil {
		return stored.Order, nil
	}
	claimed, err := s.repository.ClaimDispatch(ctx, session, id)
	if err != nil {
		return stored.Order, err
	}
	if claimed {
		stored, err = s.repository.AuthorizeDispatch(ctx, session, id)
		if err != nil {
			return stored.Order, err
		}
		order, dispatchErr := s.provider.CreateOrder(ctx, payments.CreateOrderRequest{
			Total:   payments.Money{AmountPaise: stored.Order.Quote.TotalPaise, Currency: stored.Order.Quote.Currency},
			Receipt: stored.Receipt, LocalOrderID: id, QuoteID: stored.Order.Quote.ID,
		})
		if dispatchErr == nil {
			if !matchesOrder(stored, order) {
				return stored.Order, ErrPending
			}
			if err = s.repository.Associate(ctx, id, order); err != nil {
				return stored.Order, err
			}
		} else {
			var providerErr *payments.ProviderError
			if errors.As(dispatchErr, &providerErr) && providerErr.Kind == payments.Unsent {
				if err = s.repository.RecordDispatchFailure(ctx, id, true); err != nil {
					return stored.Order, err
				}
				return stored.Order, ErrPaymentUnavailable
			}
			// Rejected can mean that an earlier request already created this receipt.
			if err = s.associateReceipt(ctx, stored); err != nil {
				return stored.Order, ErrPending
			}
		}
	} else if stored.DispatchState != "rejected" {
		if err = s.associateReceipt(ctx, stored); err != nil {
			return stored.Order, ErrPending
		}
	}
	current, err := s.repository.Order(ctx, session, id)
	return current.Order, err
}

func matchesOrder(stored StoredOrder, order payments.ProviderOrder) bool {
	return order.ID != "" && order.Receipt == stored.Receipt && order.MerchantContext == stored.Snapshot.MerchantContext && !order.PartialPayment && order.Total.AmountPaise == stored.Order.Quote.TotalPaise && order.Total.Currency == stored.Order.Quote.Currency
}

func (s *Service) associateReceipt(ctx context.Context, stored StoredOrder) error {
	if err := s.repository.CheckHistory(ctx); err != nil {
		return err
	}
	var found *payments.ProviderOrder
	skip := 0
	for pageIndex := 0; pageIndex < 20; pageIndex++ {
		page, err := s.provider.FindOrdersByReceipt(ctx, payments.ReceiptQuery{Receipt: stored.Receipt, Page: payments.PageQuery{Count: 100, Skip: skip}})
		if err != nil {
			return fmt.Errorf("reconcile original receipt: %w", errors.Join(ErrPaymentUnavailable, err))
		}
		if page.Complete == page.HasMore {
			return ErrPending
		}
		for _, item := range page.Items {
			if item.Receipt != stored.Receipt {
				continue
			}
			if found != nil || !matchesOrder(stored, item) {
				return ErrPending
			}
			copy := item
			found = &copy
		}
		if page.Complete {
			if found == nil {
				return ErrPending
			}
			return s.repository.Associate(ctx, stored.Order.ID, *found)
		}
		if len(page.Items) == 0 || page.NextSkip != skip+len(page.Items) {
			return ErrPending
		}
		skip = page.NextSkip
	}
	return ErrPending
}
