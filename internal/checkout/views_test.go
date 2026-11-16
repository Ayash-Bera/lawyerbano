package checkout

import (
	"context"
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type viewRepository struct {
	Repository
	order                          StoredOrder
	authorizeError, finalReadError error
	reads                          int
}

func (r *viewRepository) Order(context.Context, identity.Session, string) (StoredOrder, error) {
	r.reads++
	if r.reads > 1 && r.finalReadError != nil {
		return StoredOrder{}, r.finalReadError
	}
	return r.order, nil
}
func (r *viewRepository) CheckHistory(context.Context) error { return nil }
func (r *viewRepository) AuthorizeCheckout(context.Context, identity.Session, string) (CheckoutParameters, error) {
	return CheckoutParameters{ProviderOrderID: "order_current"}, r.authorizeError
}

func TestViewHonorsFinalCheckoutDecision(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		authorize, finalRead, wantError error
		pending, open                   bool
	}{
		{name: "recovery hold", authorize: ErrRecovery, pending: true},
		{name: "stale session", authorize: identity.ErrSessionStale, wantError: identity.ErrSessionStale},
		{name: "expired quote", authorize: ErrQuoteExpired},
		{name: "captured purchase", authorize: ErrConflict},
		{name: "changed offer", authorize: ErrOfferChanged},
		{name: "owner changed role", authorize: identity.ErrForbidden},
		{name: "blocked owner", authorize: identity.ErrForbidden, finalRead: identity.ErrForbidden, wantError: identity.ErrForbidden},
		{name: "hold then expired session", authorize: ErrRecovery, finalRead: identity.ErrUnauthenticated, wantError: identity.ErrUnauthenticated},
		{name: "unavailable decision", authorize: ErrUnavailable, wantError: ErrUnavailable},
		{name: "eligible", open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			active, provider := "active", "order_current"
			r := &viewRepository{order: StoredOrder{Order: Order{ID: "local", ProviderOrderID: &provider, EnrollmentState: &active, ReconciliationState: "complete"}, Confirmed: true, DispatchState: "associated"}, authorizeError: tc.authorize, finalReadError: tc.finalRead}
			got, err := NewService(r, nil).View(context.Background(), identity.Session{}, "local")
			if tc.wantError != nil {
				if !errors.Is(err, tc.wantError) || got.ID != "" {
					t.Fatalf("denied read returned order: %+v, %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.pending {
				if got.EnrollmentState != nil || got.Checkout != nil || got.AllowedActions != (AllowedActions{}) || got.ReconciliationState != "pending" {
					t.Fatalf("held decision exposed old authority: %+v", got)
				}
			} else if got.EnrollmentState == nil || *got.EnrollmentState != "active" || got.AllowedActions.OpenCheckout != tc.open {
				t.Fatalf("owned history or checkout eligibility lost: %+v", got)
			}
		})
	}
}
