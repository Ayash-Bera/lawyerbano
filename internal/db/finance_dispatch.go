package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) LoadForReconciliation(ctx context.Context, id string) (checkout.StoredOrder, error) {
	if !canonicalID(id) {
		return checkout.StoredOrder{}, checkout.ErrValidation
	}
	if err := s.CheckHistory(ctx); err != nil {
		return checkout.StoredOrder{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.StoredOrder, error) {
		return loadOrder(ctx, tx, id, false)
	})
}

func (s *PaymentStore) dispatchAuthority(ctx context.Context, tx pgx.Tx, session identity.Session, id string) (checkout.StoredOrder, error) {
	v, err := loadOrder(ctx, tx, id, true)
	if err != nil {
		return v, err
	}
	if v.Snapshot.Quote.StudentID != session.Account.ID {
		return checkout.StoredOrder{}, checkout.ErrNotFound
	}
	if !v.Confirmed {
		return v, checkout.ErrRecovery
	}
	offer, err := currentQuotedOffer(ctx, tx, v.Snapshot)
	if err != nil {
		return v, err
	}
	if err = s.student(ctx, tx, session, true); err != nil {
		return v, err
	}
	if !time.Now().Before(v.Order.Quote.ExpiresAt) {
		return v, checkout.ErrQuoteExpired
	}
	if !offer.CoursePublished || !offer.BatchPublished || offer.Canceled || offer.HasHeldClasses || offer.MateriallyChanged || !offer.QuotedVersionsValid {
		return v, checkout.ErrOfferChanged
	}
	return v, nil
}

func (s *PaymentStore) ClaimDispatch(ctx context.Context, session identity.Session, id string) (bool, error) {
	before, err := s.Order(ctx, session, id)
	if err != nil {
		return false, err
	}
	if before.DispatchState != "prepared" {
		return false, nil
	}
	op := uuid.NewString()
	request := payments.CreateOrderRequest{Total: payments.Money{AmountPaise: before.Order.Quote.TotalPaise, Currency: before.Order.Quote.Currency}, Receipt: before.Receipt, LocalOrderID: id, QuoteID: before.Order.Quote.ID}
	result, err := s.critical(ctx, op, "order_dispatch", session.Account.ID, id, request, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, err := s.dispatchAuthority(ctx, tx, session, id)
		if err != nil {
			return nil, err
		}
		if v.DispatchState != "prepared" {
			return map[string]bool{"claimed": false}, nil
		}
		// Unknown is durable before dispatch, so a crash never permits a second create.
		_, err = tx.Exec(ctx, `UPDATE app.checkout_orders SET dispatch_state='unknown',change_operation_id=$2,revision=revision+1,updated_at=clock_timestamp() WHERE id=$1`, id, op)
		return map[string]any{"claimed": true, "request": request, "snapshot_hash": v.SnapshotHash}, err
	})
	if err != nil {
		return false, err
	}
	var out struct {
		Claimed bool `json:"claimed"`
	}
	if json.Unmarshal(result, &out) != nil {
		return false, checkout.ErrRecovery
	}
	return out.Claimed, nil
}

func (s *PaymentStore) AuthorizeDispatch(ctx context.Context, session identity.Session, id string) (checkout.StoredOrder, error) {
	if err := s.accounts.CheckHistory(ctx); err != nil {
		return checkout.StoredOrder{}, checkout.ErrRecovery
	}
	h, err := s.verifiedHistory(ctx)
	if err != nil {
		return checkout.StoredOrder{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.StoredOrder, error) {
		epoch, revision, err := s.lock(ctx, tx)
		if err != nil {
			return checkout.StoredOrder{}, err
		}
		if epoch != h.Epoch || revision != h.Revision {
			return checkout.StoredOrder{}, checkout.ErrRecovery
		}
		if err = lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return checkout.StoredOrder{}, err
		}
		v, err := s.dispatchAuthority(ctx, tx, session, id)
		if err != nil {
			return v, err
		}
		if v.Epoch != epoch || v.DispatchState != "unknown" || v.Order.ProviderOrderID != nil {
			return v, checkout.ErrConflict
		}
		return v, nil
	})
}

func (s *PaymentStore) Associate(ctx context.Context, id string, provider payments.ProviderOrder) error {
	before, err := s.LoadForReconciliation(ctx, id)
	if err != nil {
		return err
	}
	if provider.ID == "" || provider.Receipt != before.Receipt || provider.MerchantContext != before.Snapshot.MerchantContext || provider.PartialPayment || provider.Total.AmountPaise != before.Order.Quote.TotalPaise || provider.Total.Currency != before.Order.Quote.Currency {
		return checkout.ErrConflict
	}
	op := uuid.NewString()
	_, err = s.critical(ctx, op, "order_associate", before.Snapshot.Quote.StudentID, id, provider, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, err := loadOrder(ctx, tx, id, true)
		if err != nil {
			return nil, err
		}
		if !v.Confirmed {
			return nil, checkout.ErrRecovery
		}
		if v.Order.ProviderOrderID != nil {
			if *v.Order.ProviderOrderID != provider.ID {
				return nil, checkout.ErrConflict
			}
			return map[string]any{"provider_order": provider, "existing": true}, nil
		}
		if v.DispatchState != "unknown" {
			return nil, checkout.ErrConflict
		}
		v.State.Financial.ProviderOrderID = provider.ID
		state, err := json.Marshal(v.State)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `UPDATE app.checkout_orders SET provider_order_id=$2,dispatch_state='associated',purchase_state=$3,change_operation_id=$4,revision=revision+1,updated_at=clock_timestamp(),reconciliation_state='complete' WHERE id=$1`, id, provider.ID, state, op)
		return map[string]any{"provider_order": provider, "state": v.State, "snapshot_hash": v.SnapshotHash}, err
	})
	return err
}

func (s *PaymentStore) RecordDispatchFailure(ctx context.Context, id string, unsent bool) error {
	if !unsent {
		return nil
	}
	before, err := s.LoadForReconciliation(ctx, id)
	if err != nil {
		return err
	}
	op := uuid.NewString()
	_, err = s.critical(ctx, op, "order_unsent", before.Snapshot.Quote.StudentID, id, map[string]bool{"unsent": true}, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, err := loadOrder(ctx, tx, id, true)
		if err != nil {
			return nil, err
		}
		if !v.Confirmed {
			return nil, checkout.ErrRecovery
		}
		if v.DispatchState != "unknown" || v.Order.ProviderOrderID != nil {
			return nil, checkout.ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app.checkout_orders SET dispatch_state='rejected',change_operation_id=$2,revision=revision+1,updated_at=clock_timestamp(),reconciliation_state='complete' WHERE id=$1`, id, op)
		return map[string]any{"order_id": id, "unsent": true, "receipt": v.Receipt}, err
	})
	return err
}

func (s *PaymentStore) AuthorizeCheckout(ctx context.Context, session identity.Session, id string) (checkout.CheckoutParameters, error) {
	if err := s.accounts.CheckHistory(ctx); err != nil {
		return checkout.CheckoutParameters{}, checkout.ErrRecovery
	}
	h, err := s.verifiedHistory(ctx)
	if err != nil {
		return checkout.CheckoutParameters{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.CheckoutParameters, error) {
		epoch, revision, err := s.lock(ctx, tx)
		if err != nil {
			return checkout.CheckoutParameters{}, err
		}
		if epoch != h.Epoch || revision != h.Revision {
			return checkout.CheckoutParameters{}, checkout.ErrRecovery
		}
		if err = lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return checkout.CheckoutParameters{}, err
		}
		v, err := s.dispatchAuthority(ctx, tx, session, id)
		if err != nil {
			return checkout.CheckoutParameters{}, err
		}
		if v.Epoch != epoch || v.DispatchState != "associated" || v.Order.ProviderOrderID == nil || v.State.Financial.Captured || v.State.Access.AdmissionHeld || v.State.Access.AuditedSuspension {
			return checkout.CheckoutParameters{}, checkout.ErrConflict
		}
		return checkout.CheckoutParameters{KeyID: s.options.KeyID, ProviderOrderID: *v.Order.ProviderOrderID, AmountPaise: v.Order.Quote.TotalPaise, Currency: v.Order.Quote.Currency, ExpiresAt: v.Order.Quote.ExpiresAt}, nil
	})
}
