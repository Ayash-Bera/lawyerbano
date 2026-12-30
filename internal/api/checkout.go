package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type PaymentService interface {
	Create(context.Context, identity.Session, string, checkout.CreateRequest) (checkout.Order, error)
	Verify(context.Context, identity.Session, string, checkout.Verification) (checkout.Order, error)
	View(context.Context, identity.Session, string) (checkout.Order, error)
	List(context.Context, identity.Session, int, string) (checkout.OrderPage, error)
}
type PaymentOptions struct {
	Enabled          bool
	Service          PaymentService
	Repository       checkout.Repository
	Provider         checkout.Provider
	ready            atomic.Bool
	CashfreeEnabled  bool
	CashfreeVerifier payments.CashfreeWebhookVerifier
}

func (o *PaymentOptions) SetReady(value bool) { o.ready.Store(value) }

func purchaseError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, checkout.ErrValidation):
		failure(w, r, 422, "validation", "Use valid purchase identifiers and supported fields.", nil)
	case errors.Is(err, checkout.ErrNotFound):
		failure(w, r, 404, "not_found", "Purchase resource not found.", nil)
	case errors.Is(err, checkout.ErrConflict):
		failure(w, r, 409, "operation_conflict", "Check the original operation. A consumed quote requires a fresh reviewed quote before another attempt.", nil)
	case errors.Is(err, checkout.ErrQuoteExpired):
		failure(w, r, 409, "quote_expired", "This quote expired. Check the current purchase attempt before continuing.", nil)
	case errors.Is(err, checkout.ErrOfferChanged):
		failure(w, r, 409, "offer_changed", "The offered schedule or availability changed. Review the current offer.", nil)
	case errors.Is(err, checkout.ErrPurchaseExists):
		failure(w, r, 409, "purchase_exists", "Recover the existing purchase attempt before starting another.", nil)
	case errors.Is(err, checkout.ErrRecovery), errors.Is(err, checkout.ErrPending):
		failure(w, r, 503, "recovery_unavailable", "Purchase changes are held for recovery verification. Keep the original operation identifier.", nil)
	case errors.Is(err, checkout.ErrUnavailable), errors.Is(err, payments.ErrProviderDisabled):
		failure(w, r, 503, "checkout_unavailable", "Checkout is unavailable.", nil)
	case errors.Is(err, identity.ErrForbidden), errors.Is(err, identity.ErrUnauthenticated), errors.Is(err, identity.ErrSessionStale), errors.Is(err, identity.ErrRecoveryUnavailable):
		identityError(w, r, err)
	default:
		failure(w, r, 503, "payment_unavailable", "Payment reconciliation is unavailable. Recover the original attempt before continuing.", nil)
	}
}
func purchaseID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}
func purchaseKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.Header.Get("Idempotency-Key")
	if !purchaseID(id) {
		purchaseError(w, r, checkout.ErrValidation)
		return "", false
	}
	return id, true
}
func purchaseBudget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
func (o *PaymentOptions) newPurchase(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !o.Enabled {
			purchaseError(w, r, checkout.ErrUnavailable)
			return
		}
		v := r.Context().Value(authContextKey{}).(identityContext)
		if v.Account.Role != "student" || !v.Account.EmailVerified || !v.Account.ProfileComplete {
			identityError(w, r, identity.ErrForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (o *PaymentOptions) visibleOrder(v checkout.Order) checkout.Order {
	if !o.Enabled {
		v.Checkout = nil
		v.AllowedActions = checkout.AllowedActions{}
	}
	return v
}
func (o *PaymentOptions) orderResponse(w http.ResponseWriter, r *http.Request, status int, v checkout.Order, err error) {
	if err != nil && !errors.Is(err, checkout.ErrPending) && !errors.Is(err, checkout.ErrPaymentUnavailable) {
		purchaseError(w, r, err)
		return
	}
	if v.ID == "" {
		purchaseError(w, r, checkout.ErrRecovery)
		return
	}
	if err != nil {
		status = http.StatusAccepted
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	current, viewErr := o.Service.View(r.Context(), session, v.ID)
	if viewErr != nil {
		purchaseError(w, r, viewErr)
		return
	}
	v = current
	respond(w, r, status, map[string]any{"order": o.visibleOrder(v)})
}
func (o *PaymentOptions) mount(router chi.Router, account *IdentityOptions) {
	if o.Provider != nil && o.Repository != nil {
		router.Post("/webhooks/razorpay", o.webhook)
	}
	if !nilLiveDependency(o.CashfreeVerifier) && !nilLiveDependency(o.Repository) {
		router.Post("/webhooks/cashfree", o.cashfreeWebhook)
	}
	if account == nil || o.Repository == nil || o.Service == nil {
		return
	}
	router.Group(func(r chi.Router) {
		r.Use(purchaseBudget, account.authenticate)
		r.With(account.mutation, o.newPurchase).Post("/v1/checkout-quotes", func(w http.ResponseWriter, r *http.Request) {
			key, ok := purchaseKey(w, r)
			if !ok {
				return
			}
			var in checkout.QuoteRequest
			if !decodeIdentityBody(w, r, &in) {
				return
			}
			v, err := o.Repository.CreateQuote(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, key, in)
			if err != nil {
				purchaseError(w, r, err)
				return
			}
			respond(w, r, 201, map[string]any{"quote": v})
		})
		r.Get("/v1/checkout-quotes/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			if !purchaseID(id) {
				purchaseError(w, r, checkout.ErrValidation)
				return
			}
			v, err := o.Repository.Quote(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, id)
			if err != nil {
				purchaseError(w, r, err)
				return
			}
			respond(w, r, 200, map[string]any{"quote": v})
		})
		r.With(account.mutation, o.newPurchase).Post("/v1/checkouts", func(w http.ResponseWriter, r *http.Request) {
			key, ok := purchaseKey(w, r)
			if !ok {
				return
			}
			var in checkout.CreateRequest
			if !decodeIdentityBody(w, r, &in) {
				return
			}
			v, err := o.Service.Create(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, key, in)
			o.orderResponse(w, r, 201, v, err)
		})
		r.Get("/v1/checkouts/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			if !purchaseID(id) {
				purchaseError(w, r, checkout.ErrValidation)
				return
			}
			v, err := o.Repository.Operation(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, id)
			if err != nil {
				purchaseError(w, r, err)
				return
			}
			respond(w, r, 200, v)
		})
		r.Get("/v1/me/purchase-attempts/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			if !purchaseID(id) {
				purchaseError(w, r, checkout.ErrValidation)
				return
			}
			v, err := o.Repository.CurrentAttempt(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, id)
			if err != nil {
				purchaseError(w, r, err)
				return
			}
			if !o.Enabled {
				v.AllowedActions.CreateNew = false
			}
			if v.AllowedActions.CreateNew && o.Repository.CheckHistory(r.Context()) != nil {
				v.AllowedActions.CreateNew = false
				v.ReviewReasons = append(v.ReviewReasons, "recovery_unavailable")
			}
			respond(w, r, 200, v)
		})
		r.Get("/v1/me/orders", func(w http.ResponseWriter, r *http.Request) {
			limit := 20
			var err error
			if value := r.URL.Query().Get("limit"); value != "" {
				limit, err = strconv.Atoi(value)
			}
			cursor := r.URL.Query().Get("cursor")
			if err != nil || limit < 1 || limit > 100 || (cursor != "" && !purchaseID(cursor)) {
				purchaseError(w, r, checkout.ErrValidation)
				return
			}
			v, err := o.Service.List(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, limit, cursor)
			if err != nil {
				purchaseError(w, r, err)
				return
			}
			for i := range v.Orders {
				v.Orders[i] = o.visibleOrder(v.Orders[i])
			}
			respond(w, r, 200, v)
		})
		r.Get("/v1/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			if !purchaseID(id) {
				purchaseError(w, r, checkout.ErrValidation)
				return
			}
			v, err := o.Service.View(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, id)
			if err != nil {
				purchaseError(w, r, err)
				return
			}
			respond(w, r, 200, map[string]any{"order": o.visibleOrder(v)})
		})
		r.With(account.mutation).Post("/v1/orders/{id}/verify", func(w http.ResponseWriter, r *http.Request) {
			if !o.Enabled {
				purchaseError(w, r, checkout.ErrUnavailable)
				return
			}
			id := chi.URLParam(r, "id")
			if !purchaseID(id) {
				purchaseError(w, r, checkout.ErrValidation)
				return
			}
			if _, ok := purchaseKey(w, r); !ok {
				return
			}
			var in checkout.Verification
			if !decodeIdentityBody(w, r, &in) {
				return
			}
			v, err := o.Service.Verify(r.Context(), r.Context().Value(authContextKey{}).(identityContext).Session, id, in)
			o.orderResponse(w, r, 200, v, err)
		})
		r.With(account.mutation).Post("/v1/orders/{id}/reconcile", func(w http.ResponseWriter, r *http.Request) {
			if !o.Enabled {
				purchaseError(w, r, checkout.ErrUnavailable)
				return
			}
			id := chi.URLParam(r, "id")
			if !purchaseID(id) {
				purchaseError(w, r, checkout.ErrValidation)
				return
			}
			key, ok := purchaseKey(w, r)
			if !ok {
				return
			}
			var in struct{}
			if !decodeIdentityBody(w, r, &in) {
				return
			}
			session := r.Context().Value(authContextKey{}).(identityContext).Session
			if err := o.Repository.QueueReconciliation(r.Context(), session, id, key); err != nil {
				purchaseError(w, r, err)
				return
			}
			v, err := o.Service.View(r.Context(), session, id)
			if err != nil {
				purchaseError(w, r, err)
				return
			}
			v.ReconciliationState = "pending"
			respond(w, r, 202, map[string]any{"order": o.visibleOrder(v)})
		})
	})
}
func (o *PaymentOptions) webhook(w http.ResponseWriter, r *http.Request) {
	if !o.Enabled {
		purchaseError(w, r, checkout.ErrUnavailable)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		failure(w, r, 413, "body_too_large", "Webhook exceeds the supported body limit.", nil)
		return
	}
	event, err := o.Provider.VerifyWebhook(body, r.Header.Get("X-Razorpay-Signature"))
	if err != nil {
		failure(w, r, 401, "invalid_signature", "Webhook authentication failed.", nil)
		return
	}
	duplicate, err := o.Repository.Intake(r.Context(), r.Header.Get("X-Razorpay-Event-Id"), event)
	if err != nil {
		purchaseError(w, r, err)
		return
	}
	respond(w, r, 200, map[string]bool{"received": true, "duplicate": duplicate})
}

func (o *PaymentOptions) cashfreeWebhook(w http.ResponseWriter, r *http.Request) {
	if !o.CashfreeEnabled {
		purchaseError(w, r, checkout.ErrUnavailable)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		failure(w, r, 413, "body_too_large", "Webhook exceeds the supported body limit.", nil)
		return
	}
	event, err := o.CashfreeVerifier.VerifyCashfreeWebhook(body, r.Header.Get("x-webhook-signature"), r.Header.Get("x-webhook-timestamp"))
	if err != nil || event.Binding == nil || event.Binding.Provider != "cashfree" || event.EventID == "" || event.BodySHA256 != sha256.Sum256(body) {
		failure(w, r, 401, "invalid_signature", "Webhook authentication failed.", nil)
		return
	}
	duplicate, err := o.Repository.Intake(r.Context(), event.EventID, event)
	if err != nil {
		purchaseError(w, r, err)
		return
	}
	respond(w, r, 200, map[string]bool{"received": true, "duplicate": duplicate})
}
