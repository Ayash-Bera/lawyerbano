package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net"
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/go-chi/chi/v5"
)

type AssessmentOptions struct {
	Catalogue               assessments.Catalogue
	Repository              assessments.Repository
	Service                 *assessments.Service
	Secure, PaymentsEnabled bool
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
func assessmentBrowser(w http.ResponseWriter, r *http.Request, create, secure bool) ([]byte, bool) {
	const name = "lb_assessment"
	cookie, e := r.Cookie(name)
	token := ""
	if e == nil {
		token = cookie.Value
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || len(raw) != 32 {
			token = ""
		}
	}
	if token == "" {
		if !create {
			assessmentError(w, r, assessments.ErrNotFound)
			return nil, false
		}
		raw := make([]byte, 32)
		if _, e = rand.Read(raw); e != nil {
			assessmentError(w, r, assessments.ErrUnavailable)
			return nil, false
		}
		token = base64.RawURLEncoding.EncodeToString(raw)
		sameSite := http.SameSiteLaxMode
		if secure {
			sameSite = http.SameSiteNoneMode
		}
		http.SetCookie(w, &http.Cookie{Name: name, Value: token, Path: "/", HttpOnly: true, Secure: secure, SameSite: sameSite, MaxAge: 30 * 24 * 60 * 60})
	}
	hash := sha256.Sum256([]byte(token))
	return hash[:], true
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
		r.With(origin).Post("/v1/assessment-attempts", func(w http.ResponseWriter, r *http.Request) {
			key, ok := purchaseKey(w, r)
			if !ok {
				return
			}
			var in assessments.Start
			if !decodeIdentityBody(w, r, &in) {
				return
			}
			browser, ok := assessmentBrowser(w, r, true, o.Secure)
			if !ok {
				return
			}
			v, e := o.Repository.Start(r.Context(), browser, key, in)
			assessmentResult(w, r, "attempt", v, e)
		})
		r.Get("/v1/assessment-attempts/{id}", func(w http.ResponseWriter, r *http.Request) {
			browser, ok := assessmentBrowser(w, r, false, o.Secure)
			if !ok {
				return
			}
			v, e := o.Repository.Attempt(r.Context(), browser, chi.URLParam(r, "id"))
			assessmentResult(w, r, "attempt", v, e)
		})
		r.With(origin).Put("/v1/assessment-attempts/{id}/answers", func(w http.ResponseWriter, r *http.Request) {
			var in assessments.Save
			if !decodeAssessmentDraft(w, r, &in) {
				return
			}
			browser, ok := assessmentBrowser(w, r, false, o.Secure)
			if !ok {
				return
			}
			v, e := o.Repository.Save(r.Context(), browser, chi.URLParam(r, "id"), in)
			assessmentResult(w, r, "attempt", v, e)
		})
		r.With(origin).Post("/v1/assessment-attempts/{id}/submit", func(w http.ResponseWriter, r *http.Request) {
			var in assessments.Submit
			if !decodeIdentityBody(w, r, &in) {
				return
			}
			browser, ok := assessmentBrowser(w, r, false, o.Secure)
			if !ok {
				return
			}
			v, e := o.Repository.Submit(r.Context(), browser, chi.URLParam(r, "id"), in)
			assessmentResult(w, r, "attempt", v, e)
		})
		r.Get("/v1/assessment-certificates/{id}/verification", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Repository.PublicCertificate(r.Context(), chi.URLParam(r, "id"))
			assessmentResult(w, r, "certificate", v, e)
		})
		r.Group(func(r chi.Router) {
			r.Use(productAuth(account, o.Repository))
			r.Get("/v1/assessment-orders/{id}", func(w http.ResponseWriter, r *http.Request) {
				v, e := o.Repository.Order(r.Context(), productSession(r), chi.URLParam(r, "id"))
				if !o.PaymentsEnabled {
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
				if e = assessmentCertificateTemplate.Execute(&body, v); e != nil {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Content-Disposition", `attachment; filename="training-certificate.html"`)
				w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
				_, _ = w.Write(body.Bytes())
			})
			r.Group(func(r chi.Router) {
				r.Use(origin, productMutation(account))
				empty := func(w http.ResponseWriter, r *http.Request) bool {
					var in struct{}
					return decodeIdentityBody(w, r, &in)
				}
				r.Post("/v1/assessment-attempts/{id}/bind", func(w http.ResponseWriter, r *http.Request) {
					key, ok := purchaseKey(w, r)
					if !ok || !empty(w, r) {
						return
					}
					browser, ok := assessmentBrowser(w, r, false, o.Secure)
					if !ok {
						return
					}
					v, e := o.Repository.Bind(r.Context(), productSession(r), browser, chi.URLParam(r, "id"), key)
					assessmentResult(w, r, "attempt", v, e)
				})
				orderResult := func(w http.ResponseWriter, r *http.Request, v assessments.Order, e error) {
					if v.ID != "" && (errors.Is(e, checkout.ErrPending) || errors.Is(e, checkout.ErrPaymentUnavailable)) {
						current, err := o.Repository.Order(r.Context(), productSession(r), v.ID)
						if err != nil {
							assessmentError(w, r, err)
							return
						}
						v = current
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

var assessmentCertificateTemplate = template.Must(template.New("certificate").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><title>Training certificate</title><style>body{font:20px Georgia,serif;max-width:850px;margin:80px auto;padding:40px;border:3px solid #192937}h1{font-size:40px}small{font-size:14px}</style><h1>LawyerBano training certificate</h1><p>{{.Name}} has passed the assessment for <strong>{{.Title}}</strong>.</p><p>Issued {{.IssuedAt.Format "2 January 2006"}}</p><p>Certificate ID: {{.ID}}</p><p>Operator: Doctem Infra LLP</p><small>This training certificate is not a degree or a licence to practise law and makes no claim of BCI or university recognition. Current status is available through LawyerBano public certificate verification.</small></html>`))
