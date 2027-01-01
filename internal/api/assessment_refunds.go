package api

import (
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/go-chi/chi/v5"
	"net/http"
)

func (o *AssessmentOptions) mountAssessmentRefunds(r chi.Router, origin, mutation func(http.Handler) http.Handler) {
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if nilLiveDependency(o.Refunds) {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/v1/assessment-orders/{id}/refund", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Refunds.Refund(r.Context(), productSession(r), chi.URLParam(r, "id"))
			assessmentResult(w, r, "refund", v, e)
		})
		r.Group(func(r chi.Router) {
			r.Use(origin, mutation, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !o.RefundsEnabled || o.Service == nil {
						assessmentError(w, r, assessments.ErrUnavailable)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			r.Post("/v1/assessment-orders/{id}/refund", func(w http.ResponseWriter, r *http.Request) {
				key, ok := purchaseKey(w, r)
				if !ok {
					return
				}
				var in assessments.RefundInput
				if !decodeIdentityBody(w, r, &in) {
					return
				}
				v, e := o.Service.RequestRefund(r.Context(), productSession(r), chi.URLParam(r, "id"), key, in)
				assessmentResult(w, r, "refund", v, e)
			})
			r.Post("/v1/assessment-orders/{id}/refund/reconcile", func(w http.ResponseWriter, r *http.Request) {
				var in struct{}
				if !decodeIdentityBody(w, r, &in) {
					return
				}
				v, e := o.Service.ReconcileRefund(r.Context(), productSession(r), chi.URLParam(r, "id"))
				assessmentResult(w, r, "refund", v, e)
			})
			r.Post("/v1/staff/assessment-orders/{id}/refund-decision", func(w http.ResponseWriter, r *http.Request) {
				key, ok := purchaseKey(w, r)
				if !ok {
					return
				}
				var in assessments.RefundDecision
				if !decodeIdentityBody(w, r, &in) {
					return
				}
				v, e := o.Refunds.DecideRefund(r.Context(), productSession(r), chi.URLParam(r, "id"), key, in)
				assessmentResult(w, r, "refund", v, e)
			})
		})
	})
}
