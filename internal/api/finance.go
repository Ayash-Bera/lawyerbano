package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type FinanceRepository interface {
	CheckHistory(context.Context) error
	FinanceOperation(context.Context, identity.Session, string) (finance.Operation, error)
	RequestRefund(context.Context, identity.Session, string, string, finance.RequestRefund) (finance.Operation, error)
	OrderRefunds(context.Context, identity.Session, string, int, string) (finance.RefundPage, error)
	Refund(context.Context, identity.Session, string) (finance.Refund, error)
	StaffRefunds(context.Context, identity.Session, int, string, string) (finance.StaffRefundPage, error)
	DecideRefund(context.Context, identity.Session, string, string, finance.DecideRefund) (finance.Operation, error)
	CancelRefund(context.Context, identity.Session, string, string, finance.ReasonRequest) (finance.Operation, error)
	QueueRefundReconciliation(context.Context, identity.Session, string, string, finance.RevisionRequest) (finance.Operation, error)
}

type RefundExecutor interface {
	Execute(context.Context, identity.Session, string, string, finance.RevisionRequest) (finance.Operation, error)
}

type FinanceOptions struct {
	Enabled    bool
	Repository FinanceRepository
	Service    RefundExecutor
}

func financeIdentityError(err error) bool {
	return errors.Is(err, identity.ErrUnauthenticated) || errors.Is(err, identity.ErrInvalidToken) || errors.Is(err, identity.ErrSessionStale) || errors.Is(err, identity.ErrReauthenticationRequired) || errors.Is(err, identity.ErrForbidden) || errors.Is(err, identity.ErrRecoveryUnavailable) || errors.Is(err, identity.ErrProviderUnavailable) || errors.Is(err, identity.ErrSecurityUnavailable)
}

func financeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case financeIdentityError(err):
		identityError(w, r, err)
	case errors.Is(err, checkout.ErrNotFound):
		failure(w, r, 404, "not_found", "Financial resource not found.", nil)
	case errors.Is(err, finance.ErrValidation):
		failure(w, r, 422, "validation", "Use valid identifiers and supported refund fields.", nil)
	case errors.Is(err, checkout.ErrPending), errors.Is(err, checkout.ErrRecovery):
		failure(w, r, 503, "recovery_unavailable", "Keep the original request identifier and check its status before continuing.", nil)
	case errors.Is(err, checkout.ErrConflict):
		failure(w, r, 409, "operation_conflict", "Recover the original request and reload the current resource before continuing.", nil)
	case errors.Is(err, finance.ErrRefundState):
		failure(w, r, 409, "refund_state_conflict", "Reload the refund before continuing.", nil)
	case errors.Is(err, finance.ErrRefundBalance):
		failure(w, r, 409, "insufficient_refund_balance", "Reload the current refundable balance.", nil)
	case errors.Is(err, finance.ErrRefundEvidence):
		failure(w, r, 503, "refund_evidence_unavailable", "Verified refund evidence is unavailable.", nil)
	default:
		failure(w, r, 503, "finance_unavailable", "Financial changes are unavailable.", nil)
	}
}

func validFinanceOperation(v finance.Operation, key string) bool {
	if !purchaseID(key) || v.OperationID != key || (v.ResourceID != nil && !purchaseID(*v.ResourceID)) {
		return false
	}
	switch v.ResourceKind {
	case "refund", "dispute", "export", "document", "reconciliation":
	default:
		return false
	}
	switch v.Status {
	case "confirmed", "pending":
		return v.ErrorCode == nil
	case "rejected":
		if v.ErrorCode == nil || len(*v.ErrorCode) == 0 || len(*v.ErrorCode) > 120 {
			return false
		}
		for _, c := range *v.ErrorCode {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (o *FinanceOptions) operationResponse(w http.ResponseWriter, r *http.Request, key, resource string, status int, mutationErr error) {
	uncertain := errors.Is(mutationErr, checkout.ErrPending) || errors.Is(mutationErr, checkout.ErrRecovery)
	if mutationErr != nil && (!uncertain || financeIdentityError(mutationErr) || errors.Is(mutationErr, checkout.ErrNotFound)) {
		financeError(w, r, mutationErr)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	v, err := o.Repository.FinanceOperation(r.Context(), session, key)
	if err != nil {
		financeError(w, r, err)
		return
	}
	if !validFinanceOperation(v, key) || v.ResourceKind != "refund" || (v.ResourceID != nil && *v.ResourceID != resource) {
		financeError(w, r, checkout.ErrRecovery)
		return
	}
	if v.Status == "pending" || uncertain {
		status = http.StatusAccepted
	}
	if v.Status == "rejected" {
		status = http.StatusOK
	}
	respond(w, r, status, v)
}

func (o *FinanceOptions) operation(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	if !purchaseID(key) {
		financeError(w, r, checkout.ErrValidation)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	v, err := o.Repository.FinanceOperation(r.Context(), session, key)
	if err != nil {
		financeError(w, r, err)
		return
	}
	if !validFinanceOperation(v, key) {
		financeError(w, r, checkout.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}

func (o *FinanceOptions) writable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !o.Enabled {
			financeError(w, r, checkout.ErrUnavailable)
			return
		}
		if err := o.Repository.CheckHistory(r.Context()); err != nil {
			financeError(w, r, errors.Join(checkout.ErrRecovery, err))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func financeStudent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := r.Context().Value(authContextKey{}).(identityContext).Account
		if a.Role != "student" || !a.ProfileComplete || !a.EmailVerified {
			identityError(w, r, identity.ErrForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func financePage(w http.ResponseWriter, r *http.Request) (int, string, bool) {
	limit := 20
	var err error
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
	}
	after := r.URL.Query().Get("cursor")
	if err != nil || limit < 1 || limit > 100 || (after != "" && !purchaseID(after)) {
		financeError(w, r, checkout.ErrValidation)
		return 0, "", false
	}
	return limit, after, true
}

func (o *FinanceOptions) mount(router chi.Router, account *IdentityOptions) {
	if o == nil || o.Repository == nil || account == nil || account.Service == nil || account.Accounts == nil {
		return
	}
	router.Group(func(r chi.Router) {
		r.Use(purchaseBudget, account.authenticate)
		r.Get("/v1/finance/operations/{key}", o.operation)
		r.Get("/v1/orders/{id}/refunds", o.orderRefunds)
		r.Get("/v1/refunds/{id}", o.refund)
		r.With(staffOnly(false)).Get("/v1/staff/refunds", o.staffRefunds)
		r.With(account.mutation, financeStudent, o.writable).Post("/v1/orders/{id}/refunds", o.requestRefund)
		r.Group(func(staff chi.Router) {
			staff.Use(account.mutation, staffOnly(true), o.writable)
			staff.Post("/v1/staff/refunds/{id}/decision", o.decideRefund)
			staff.Post("/v1/staff/refunds/{id}/cancel", o.cancelRefund)
			staff.Post("/v1/staff/refunds/{id}/execute", o.executeRefund)
			staff.Post("/v1/staff/refunds/{id}/reconcile", o.reconcileRefund)
		})
	})
}
