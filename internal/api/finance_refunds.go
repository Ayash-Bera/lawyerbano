package api

import (
	"math"
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/go-chi/chi/v5"
)

func financeResource(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := chi.URLParam(r, "id")
	if !purchaseID(id) {
		financeError(w, r, checkout.ErrValidation)
		return "", false
	}
	return id, true
}

func financeWriteIDs(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	id, ok := financeResource(w, r)
	if !ok {
		return "", "", false
	}
	key, ok := purchaseKey(w, r)
	return id, key, ok
}

func (o *FinanceOptions) refundActions(r *http.Request, v finance.Refund, ready bool) finance.Refund {
	a := r.Context().Value(authContextKey{}).(identityContext).Account
	if !ready || a.Role != "super_admin" || !a.ProfileComplete || !a.EmailVerified {
		v.AllowedActions = finance.RefundActions{}
	}
	if o.Service == nil {
		v.AllowedActions.Execute = false
	}
	return v
}

func (o *FinanceOptions) orderRefunds(w http.ResponseWriter, r *http.Request) {
	id, ok := financeResource(w, r)
	if !ok {
		return
	}
	limit, after, ok := financePage(w, r)
	if !ok {
		return
	}
	auth := r.Context().Value(authContextKey{}).(identityContext)
	v, err := o.Repository.OrderRefunds(r.Context(), auth.Session, id, limit, after)
	if err != nil {
		financeError(w, r, err)
		return
	}
	ready := o.Enabled && o.Repository.CheckHistory(r.Context()) == nil
	if !ready || auth.Account.Role != "student" || !auth.Account.ProfileComplete || !auth.Account.EmailVerified {
		v.AllowedActions.Request = false
	}
	for i := range v.Refunds {
		v.Refunds[i] = o.refundActions(r, v.Refunds[i], ready)
	}
	respond(w, r, 200, v)
}

func (o *FinanceOptions) refund(w http.ResponseWriter, r *http.Request) {
	id, ok := financeResource(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	v, err := o.Repository.Refund(r.Context(), session, id)
	if err != nil {
		financeError(w, r, err)
		return
	}
	ready := o.Enabled && o.Repository.CheckHistory(r.Context()) == nil
	respond(w, r, 200, map[string]any{"refund": o.refundActions(r, v, ready)})
}

func (o *FinanceOptions) staffRefunds(w http.ResponseWriter, r *http.Request) {
	limit, after, ok := financePage(w, r)
	if !ok {
		return
	}
	approval := r.URL.Query().Get("approval_status")
	switch approval {
	case "", "requested", "approved", "rejected", "canceled":
	default:
		financeError(w, r, checkout.ErrValidation)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	v, err := o.Repository.StaffRefunds(r.Context(), session, limit, after, approval)
	if err != nil {
		financeError(w, r, err)
		return
	}
	ready := o.Enabled && o.Repository.CheckHistory(r.Context()) == nil
	for i := range v.Refunds {
		v.Refunds[i] = o.refundActions(r, v.Refunds[i], ready)
	}
	respond(w, r, 200, v)
}

func (o *FinanceOptions) requestRefund(w http.ResponseWriter, r *http.Request) {
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.RequestRefund
	if !decodeIdentityBody(w, r, &in) {
		return
	}
	if err := finance.ValidateRefundRequest(in); err != nil {
		financeError(w, r, err)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.RequestRefund(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, key, 201, err)
}

func (o *FinanceOptions) decideRefund(w http.ResponseWriter, r *http.Request) {
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.DecideRefund
	if !decodeIdentityBody(w, r, &in) {
		return
	}
	if err := finance.ValidateRefundDecision(in); err != nil {
		financeError(w, r, err)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.DecideRefund(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, id, 200, err)
}

func financeRevision(w http.ResponseWriter, r *http.Request, revision uint64) bool {
	if revision == 0 || revision > math.MaxInt64 {
		financeError(w, r, checkout.ErrValidation)
		return false
	}
	return true
}

func (o *FinanceOptions) cancelRefund(w http.ResponseWriter, r *http.Request) {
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
	_, err := o.Repository.CancelRefund(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, id, 200, err)
}

func (o *FinanceOptions) executeRefund(w http.ResponseWriter, r *http.Request) {
	if o.Service == nil {
		financeError(w, r, checkout.ErrUnavailable)
		return
	}
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.RevisionRequest
	if !decodeIdentityBody(w, r, &in) || !financeRevision(w, r, in.ExpectedRevision) {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Service.Execute(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, id, 200, err)
}

func (o *FinanceOptions) reconcileRefund(w http.ResponseWriter, r *http.Request) {
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.RevisionRequest
	if !decodeIdentityBody(w, r, &in) || !financeRevision(w, r, in.ExpectedRevision) {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.QueueRefundReconciliation(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, id, 202, err)
}
