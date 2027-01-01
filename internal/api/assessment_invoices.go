package api

import (
	"crypto/sha256"
	"encoding/hex"
	"mime"
	"net/http"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/go-chi/chi/v5"
)

func (o *AssessmentOptions) mountAssessmentInvoices(r chi.Router, origin, mutation func(http.Handler) http.Handler) {
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if nilLiveDependency(o.Invoices) {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/v1/assessment-orders/{id}/invoices", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Invoices.Invoices(r.Context(), productSession(r), chi.URLParam(r, "id"))
			assessmentResult(w, r, "invoices", v, e)
		})
		r.Get("/v1/assessment-invoices/{id}/download", o.invoiceDownload)
		r.Group(func(r chi.Router) {
			r.Use(origin, mutation, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !o.InvoicesEnabled {
						assessmentError(w, r, assessments.ErrUnavailable)
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			r.Post("/v1/staff/assessment-orders/{id}/billing", func(w http.ResponseWriter, r *http.Request) {
				key, ok := purchaseKey(w, r)
				if !ok {
					return
				}
				var in assessments.BillingApproval
				if !decodeAssessmentDraft(w, r, &in) {
					return
				}
				e := o.Invoices.ApproveBilling(r.Context(), productSession(r), chi.URLParam(r, "id"), key, in)
				assessmentResult(w, r, "approved", true, e)
			})
			r.Post("/v1/assessment-invoices/{id}/delivery", func(w http.ResponseWriter, r *http.Request) {
				key, ok := purchaseKey(w, r)
				if !ok {
					return
				}
				var in struct{}
				if !decodeIdentityBody(w, r, &in) {
					return
				}
				v, e := o.Invoices.RequestInvoiceDelivery(r.Context(), productSession(r), chi.URLParam(r, "id"), key)
				assessmentResult(w, r, "invoice", v, e)
			})
		})
	})
}
func (o *AssessmentOptions) invoiceDownload(w http.ResponseWriter, r *http.Request) {
	if !o.InvoicesEnabled || nilLiveDependency(o.InvoiceObjects) {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	id := chi.URLParam(r, "id")
	session := productSession(r)
	file, e := o.Invoices.InvoiceFile(r.Context(), session, id)
	if e != nil {
		assessmentError(w, r, e)
		return
	}
	if file.Artifact.Size < 1 || file.Artifact.Size > 10<<20 {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	body, e := o.InvoiceObjects.Get(r.Context(), file.Artifact)
	if e != nil {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	hash := sha256.Sum256(body)
	if int64(len(body)) != file.Artifact.Size || hex.EncodeToString(hash[:]) != file.Artifact.SHA256 {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	current, e := o.Invoices.InvoiceFile(r.Context(), session, id)
	if e != nil {
		assessmentError(w, r, e)
		return
	}
	if current != file {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	certificateHeaders(w)
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.Invoice.Kind + "-" + id + ".pdf"}))
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}
