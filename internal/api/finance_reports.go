package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type FinanceReportRepository interface {
	CheckHistory(context.Context) error
	FinanceOperation(context.Context, identity.Session, string) (finance.Operation, error)
	Reconciliation(context.Context, identity.Session, string) (finance.Reconciliation, error)
	RequestReconciliation(context.Context, identity.Session, string, finance.ReconciliationRequest) (finance.Operation, error)
	Settlements(context.Context, identity.Session, int, string) (finance.SettlementPage, error)
	Disputes(context.Context, identity.Session, int, string) (finance.DisputePage, error)
	Dispute(context.Context, identity.Session, string) (finance.Dispute, error)
	ReviewDispute(context.Context, identity.Session, string, string, finance.ReasonRequest) (finance.Operation, error)
	ChangeDisputeAccess(context.Context, identity.Session, string, string, finance.DisputeAccessRequest) (finance.Operation, error)
	QueueDisputeReconciliation(context.Context, identity.Session, string, string, finance.RevisionRequest) (finance.Operation, error)
}

type FinanceReportOptions struct {
	Enabled    bool
	Repository FinanceReportRepository
}

func (o *FinanceReportOptions) mount(router chi.Router, account *IdentityOptions) {
	if o == nil || o.Repository == nil || account == nil || account.Service == nil || account.Accounts == nil {
		return
	}
	router.Group(func(r chi.Router) {
		r.Use(purchaseBudget, account.authenticate, staffOnly(false))
		r.Get("/v1/staff/finance/reconciliation", o.reconciliation)
		r.Get("/v1/staff/finance/settlements", o.settlements)
		r.Get("/v1/staff/disputes", o.disputes)
		r.Get("/v1/staff/disputes/{id}", o.dispute)
		r.Group(func(writes chi.Router) {
			writes.Use(account.mutation, staffOnly(true), o.writable)
			writes.Post("/v1/staff/finance/reconciliation", o.requestReconciliation)
			writes.Post("/v1/staff/disputes/{id}/review", o.reviewDispute)
			writes.Post("/v1/staff/disputes/{id}/access", o.changeDisputeAccess)
			writes.Post("/v1/staff/disputes/{id}/reconcile", o.reconcileDispute)
		})
	})
}

func (o *FinanceReportOptions) writable(next http.Handler) http.Handler {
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

func (o *FinanceReportOptions) actionsReady(r *http.Request) bool {
	a := r.Context().Value(authContextKey{}).(identityContext).Account
	return o.Enabled && a.Role == "super_admin" && a.EmailVerified && a.ProfileComplete && o.Repository.CheckHistory(r.Context()) == nil
}

func (o *FinanceReportOptions) reconciliation(w http.ResponseWriter, r *http.Request) {
	date := r.URL.Query().Get("date")
	if _, _, err := finance.ReportBounds(date); err != nil {
		financeError(w, r, err)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.actionsReady(r)
	v, err := o.Repository.Reconciliation(r.Context(), session, date)
	if err != nil {
		financeError(w, r, err)
		return
	}
	if !ready || v.OperationStatus != "confirmed" {
		v.AllowedActions = finance.ReportActions{}
	}
	if v.Exceptions == nil {
		v.Exceptions = []finance.ReportException{}
	}
	respond(w, r, http.StatusOK, v)
}

func (o *FinanceReportOptions) settlements(w http.ResponseWriter, r *http.Request) {
	limit, cursor, ok := financePage(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	v, err := o.Repository.Settlements(r.Context(), session, limit, cursor)
	if err != nil {
		financeError(w, r, err)
		return
	}
	if v.Settlements == nil {
		v.Settlements = []finance.Settlement{}
	}
	respond(w, r, http.StatusOK, v)
}

func reportDisputeActions(v finance.Dispute, ready bool) finance.Dispute {
	if !ready || v.OperationStatus != "confirmed" {
		v.AllowedActions = finance.DisputeActions{}
	}
	return v
}

func (o *FinanceReportOptions) disputes(w http.ResponseWriter, r *http.Request) {
	limit, cursor, ok := financePage(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.actionsReady(r)
	v, err := o.Repository.Disputes(r.Context(), session, limit, cursor)
	if err != nil {
		financeError(w, r, err)
		return
	}
	if v.Disputes == nil {
		v.Disputes = []finance.Dispute{}
	}
	for i := range v.Disputes {
		v.Disputes[i] = reportDisputeActions(v.Disputes[i], ready)
	}
	respond(w, r, http.StatusOK, v)
}

func (o *FinanceReportOptions) dispute(w http.ResponseWriter, r *http.Request) {
	id, ok := financeResource(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.actionsReady(r)
	v, err := o.Repository.Dispute(r.Context(), session, id)
	if err != nil {
		financeError(w, r, err)
		return
	}
	respond(w, r, http.StatusOK, map[string]any{"dispute": reportDisputeActions(v, ready)})
}

func (o *FinanceReportOptions) operationResponse(w http.ResponseWriter, r *http.Request, key, kind, resource string, mutationErr error) {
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
	if !validFinanceOperation(v, key) || v.ResourceKind != kind || (v.ResourceID != nil && *v.ResourceID != resource) || (v.Status == "confirmed" && v.ResourceID == nil) {
		financeError(w, r, checkout.ErrRecovery)
		return
	}
	status := http.StatusOK
	if v.Status == "pending" || uncertain {
		status = http.StatusAccepted
	}
	if v.Status == "rejected" {
		status = http.StatusOK
	}
	respond(w, r, status, v)
}

func (o *FinanceReportOptions) requestReconciliation(w http.ResponseWriter, r *http.Request) {
	key, ok := purchaseKey(w, r)
	if !ok {
		return
	}
	var in finance.ReconciliationRequest
	if !decodeIdentityBody(w, r, &in) {
		return
	}
	if _, _, err := finance.ReportBounds(in.Date); err != nil {
		financeError(w, r, err)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.RequestReconciliation(r.Context(), session, key, in)
	o.operationResponse(w, r, key, "reconciliation", key, err)
}

func (o *FinanceReportOptions) reviewDispute(w http.ResponseWriter, r *http.Request) {
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.ReasonRequest
	if !decodeIdentityBody(w, r, &in) || !financeRevision(w, r, in.ExpectedRevision) {
		return
	}
	if err := finance.ValidateRefundRequest(finance.RequestRefund{Reason: in.Reason}); err != nil {
		financeError(w, r, err)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.ReviewDispute(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, "dispute", id, err)
}

func (o *FinanceReportOptions) changeDisputeAccess(w http.ResponseWriter, r *http.Request) {
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.DisputeAccessRequest
	if !decodeIdentityBody(w, r, &in) || !financeRevision(w, r, in.ExpectedRevision) {
		return
	}
	if (in.Decision != "suspend" && in.Decision != "release_suspension") || finance.ValidateRefundRequest(finance.RequestRefund{Reason: in.Reason}) != nil {
		financeError(w, r, finance.ErrValidation)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.ChangeDisputeAccess(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, "dispute", id, err)
}

func (o *FinanceReportOptions) reconcileDispute(w http.ResponseWriter, r *http.Request) {
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.RevisionRequest
	if !decodeIdentityBody(w, r, &in) || !financeRevision(w, r, in.ExpectedRevision) {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.QueueDisputeReconciliation(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, "dispute", id, err)
}
