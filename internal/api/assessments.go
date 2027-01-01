package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/go-chi/chi/v5"
)

type AssessmentOptions struct {
	Catalogue               assessments.Catalogue
	Repository              assessments.Repository
	Service                 *assessments.Service
	Resources               assessments.ResourceRepository
	ResourceFiles           *attachments.Service
	Refunds                 assessments.RefundRepository
	RefundsEnabled          bool
	Invoices                assessments.InvoiceRepository
	InvoiceObjects          finance.ArtifactStore
	InvoicesEnabled         bool
	Secure, PaymentsEnabled bool
	NewPurchasesDisabled    bool
	CheckoutAvailable       func(string) bool
	RateLimiter             AssessmentRateLimiter
}
type AssessmentRateLimiter interface {
	AllowAssessmentRequest(context.Context, string, string) error
}

func decodeAssessmentDraft(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 96<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		assessmentError(w, r, assessments.ErrValidation)
		return false
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		assessmentError(w, r, assessments.ErrValidation)
		return false
	}
	return true
}
func assessmentError(w http.ResponseWriter, r *http.Request, e error) {
	if errors.Is(e, assessments.ErrStartAborted) {
		failure(w, r, 409, "assessment_start_aborted", "The original start was safely aborted. Retry with a new request key.", nil)
		return
	}
	if errors.Is(e, assessments.ErrAccess) {
		failure(w, r, 403, "assessment_access_denied", "Confirmed paid access is required for this assessment.", nil)
		return
	}
	if errors.Is(e, assessments.ErrLegacy) {
		failure(w, r, 409, "assessment_legacy_attempt", "Start a new assessment using your account purchase.", nil)
		return
	}

	if errors.Is(e, assessments.ErrRateLimited) {
		w.Header().Set("Retry-After", "60")
		failure(w, r, 429, "rate_limited", "Try again later.", nil)
		return
	}
	if errors.Is(e, assessments.ErrLimit) {
		failure(w, r, 409, "attempt_limit", "This assessment's attempt limit or retake delay applies.", nil)
		return
	}
	purchaseError(w, r, e)
}
func assessmentResult(w http.ResponseWriter, r *http.Request, key string, v any, e error) {
	if e != nil {
		assessmentError(w, r, e)
		return
	}
	respond(w, r, 200, map[string]any{key: v})
}
func MountAssessments(router chi.Router, account *IdentityOptions, o *AssessmentOptions, origins []string) {
	if o == nil {
		o = &AssessmentOptions{}
	}
	available := func(repository any) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				certificateHeaders(w)
				if nilLiveDependency(repository) {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				if nilLiveDependency(o.RateLimiter) {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				address, _, err := net.SplitHostPort(r.RemoteAddr)
				if err != nil {
					assessmentError(w, r, assessments.ErrValidation)
					return
				}
				purpose := "read"
				if r.Method != "GET" {
					purpose = "write"
				}
				if r.Method == "POST" && r.URL.Path == "/v1/assessment-attempts" {
					purpose = "start"
				}
				if err = o.RateLimiter.AllowAssessmentRequest(r.Context(), purpose, address); err != nil {
					assessmentError(w, r, err)
					return
				}
				next.ServeHTTP(w, r)
			})
		}
	}
	origin := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !contains(origins, r.Header.Get("Origin")) {
				failure(w, r, 403, "origin_forbidden", "This origin is not allowed.", nil)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	payment := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !o.PaymentsEnabled || o.Service == nil {
				assessmentError(w, r, assessments.ErrUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	catalogue := o.Catalogue
	if nilLiveDependency(catalogue) {
		catalogue = o.Repository
	}
	router.With(purchaseBudget, available(catalogue)).Get("/v1/assessment-offers", func(w http.ResponseWriter, r *http.Request) {
		v, e := catalogue.Offers(r.Context())
		assessmentResult(w, r, "offers", v, e)
	})
	router.Group(func(r chi.Router) {
		r.Use(purchaseBudget, available(o.Repository))
		r.Get("/v1/assessment-offers/{id}", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Repository.Offer(r.Context(), chi.URLParam(r, "id"))
			assessmentResult(w, r, "offer", v, e)
		})
		r.Get("/v1/assessment-offers/{id}/choices", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Repository.Choices(r.Context(), chi.URLParam(r, "id"))
			assessmentResult(w, r, "choices", v, e)
		})
		r.Get("/v1/assessment-certificates/{id}/verification", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Repository.PublicCertificate(r.Context(), chi.URLParam(r, "id"))
			assessmentResult(w, r, "certificate", v, e)
		})
		r.Group(func(r chi.Router) {
			r.Use(productAuth(account, o.Repository))
			o.mountResources(r, origin, productMutation(account))
			o.mountAssessmentRefunds(r, origin, productMutation(account))
			o.mountAssessmentInvoices(r, origin, productMutation(account))
			r.Get("/v1/me/assessment-offers/{id}", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.PurchasedOffer(r.Context(), productSession(r), chi.URLParam(r, "id"))
				assessmentResult(w, r, "offer", v, e)
			})
			r.Get("/v1/assessment-attempts/{id}", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.Attempt(r.Context(), productSession(r), chi.URLParam(r, "id"))
				assessmentResult(w, r, "attempt", v, e)
			})

			r.Get("/v1/me/assessment-orders", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.Orders(r.Context(), productSession(r))
				for i := range v {
					if !o.checkoutAvailable(v[i].Checkout) {
						v[i].Checkout = nil
					}
				}
				assessmentResult(w, r, "orders", v, e)
			})

			r.Get("/v1/assessment-orders/{id}", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.Order(r.Context(), productSession(r), chi.URLParam(r, "id"))
				if !o.checkoutAvailable(v.Checkout) {
					v.Checkout = nil
				}
				assessmentResult(w, r, "order", v, e)
			})
			r.Get("/v1/me/assessment-entitlements", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.Entitlements(r.Context(), productSession(r))
				assessmentResult(w, r, "entitlements", v, e)
			})
			r.Get("/v1/me/assessment-certificates", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.Certificates(r.Context(), productSession(r))
				assessmentResult(w, r, "certificates", v, e)
			})
			r.Get("/v1/assessment-certificates/{id}/download", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.Certificate(r.Context(), productSession(r), chi.URLParam(r, "id"))
				if e != nil {
					assessmentError(w, r, e)
					return
				}
				if v.Status != "valid" {
					assessmentError(w, r, assessments.ErrConflict)
					return
				}
				var body bytes.Buffer
				if e = assessmentCertificateTemplate.Execute(&body, assessmentCertificateData(v)); e != nil {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Content-Disposition", `attachment; filename="training-certificate.html"`)
				w.Header().Set("Content-Security-Policy", assessmentCertificatePolicy+"; sandbox")
				_, _ = w.Write(body.Bytes())
			})
			r.Group(func(r chi.Router) {
				r.Use(origin, productMutation(account))
				r.Post("/v1/assessment-attempts", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok {
						return
					}
					var in assessments.Start
					if !decodeIdentityBody(w, r, &in) {
						return
					}
					v, e := o.Repository.Start(r.Context(), productSession(r), key, in)
					assessmentResult(w, r, "attempt", v, e)
				})
				r.Put("/v1/assessment-attempts/{id}/answers", func(w http.ResponseWriter, r *http.Request) {
					var in assessments.Save
					if !decodeAssessmentDraft(w, r, &in) {
						return
					}
					v, e := o.Repository.Save(r.Context(), productSession(r), chi.URLParam(r, "id"), in)
					assessmentResult(w, r, "attempt", v, e)
				})
				r.Post("/v1/assessment-attempts/{id}/submit", func(w http.ResponseWriter, r *http.Request) {
					var in assessments.Submit
					if !decodeIdentityBody(w, r, &in) {
						return
					}
					v, e := o.Repository.Submit(r.Context(), productSession(r), chi.URLParam(r, "id"), in)
					assessmentResult(w, r, "attempt", v, e)
				})

				empty := func(w http.ResponseWriter, r *http.Request) bool {
					var in struct{}
					return decodeIdentityBody(w, r, &in)
				}
				r.Post("/v1/assessment-attempts/{id}/bind", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok || !empty(w, r) {
						return
					}
					v, e := o.Repository.Bind(r.Context(), productSession(r), chi.URLParam(r, "id"), key)
					assessmentResult(w, r, "attempt", v, e)
				})
				orderResult := func(w http.ResponseWriter, r *http.Request, v assessments.Order, e error) {
					if !o.checkoutAvailable(v.Checkout) {
						v.Checkout = nil
					}
					if v.ID != "" && (errors.Is(e, checkout.ErrPending) || errors.Is(e, checkout.ErrPaymentUnavailable)) {
						current, err := o.Repository.Order(r.Context(), productSession(r), v.ID)
						if err != nil {
							assessmentError(w, r, err)
							return
						}
						v = current
						if !o.checkoutAvailable(v.Checkout) {
							v.Checkout = nil
						}
						respond(w, r, 202, map[string]any{"order": v})
						return
					}
					assessmentResult(w, r, "order", v, e)
				}
				r.With(payment).Post("/v1/assessment-orders", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok {
						return
					}
					var in assessments.CreateOrder
					if !decodeIdentityBody(w, r, &in) {
						return
					}
					v, e := o.Service.Create(r.Context(), productSession(r), key, in)
					orderResult(w, r, v, e)
				})
				r.With(payment).Post("/v1/assessment-orders/{id}/verify", func(w http.ResponseWriter, r *http.Request) {
					var in checkout.Verification
					if !decodeIdentityBody(w, r, &in) {
						return
					}
					v, e := o.Service.Verify(r.Context(), productSession(r), chi.URLParam(r, "id"), in)
					orderResult(w, r, v, e)
				})
				r.With(payment).Post("/v1/assessment-orders/{id}/reconcile", func(w http.ResponseWriter, r *http.Request) {
					if !empty(w, r) {
						return
					}
					v, e := o.Service.ReconcileAccount(r.Context(), productSession(r), chi.URLParam(r, "id"))
					orderResult(w, r, v, e)
				})
				r.Post("/v1/assessment-offers/{id}/certificate", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok || !empty(w, r) {
						return
					}
					v, e := o.Repository.Issue(r.Context(), productSession(r), chi.URLParam(r, "id"), key)
					assessmentResult(w, r, "certificate", v, e)
				})
				r.Post("/v1/staff/assessment-drafts", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok {
						return
					}
					var in assessments.Draft
					if !decodeAssessmentDraft(w, r, &in) {
						return
					}
					e := o.Repository.Draft(r.Context(), productSession(r), key, in)
					assessmentResult(w, r, "saved", true, e)
				})
				r.Post("/v1/staff/assessment-publications", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok {
						return
					}
					var in assessments.Publication
					if !decodeIdentityBody(w, r, &in) {
						return
					}
					e := o.Repository.Publish(r.Context(), productSession(r), key, in)
					assessmentResult(w, r, "saved", true, e)
				})
				r.Post("/v1/staff/assessment-orders/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok {
						return
					}
					var in assessments.Revocation
					if !decodeIdentityBody(w, r, &in) {
						return
					}
					e := o.Repository.Revoke(r.Context(), productSession(r), chi.URLParam(r, "id"), key, in)
					assessmentResult(w, r, "saved", true, e)
				})
			})
		})
	})
}

func (o *AssessmentOptions) checkoutAvailable(c *checkout.CheckoutParameters) bool {
	return o.PaymentsEnabled && (c == nil || o.CheckoutAvailable == nil || o.CheckoutAvailable(c.Provider))
}
