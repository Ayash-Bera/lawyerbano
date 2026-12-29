package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/go-chi/chi/v5"
)

type CertificateRateLimiter interface {
	AllowCertificateRequest(context.Context, string, string) error
}
type CertificateOptions struct {
	Repository  certificates.Repository
	Downloader  certificates.Downloader
	RateLimiter CertificateRateLimiter
	FilesOrigin string
	Ready       func() error
}

func (o *CertificateOptions) available(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o != nil && o.Ready != nil {
			if err := o.Ready(); err != nil {
				certificateError(w, r, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func certificateHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
}
func certificateError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, certificates.ErrValidation):
		failure(w, r, 422, "validation", "Check the request fields.", nil)
	case errors.Is(err, certificates.ErrConflict), errors.Is(err, certificates.ErrStale):
		failure(w, r, 409, "revision_conflict", "This certificate changed. Reload before saving.", nil)
	case errors.Is(err, certificates.ErrNotFound):
		failure(w, r, 404, "not_found", "Certificate not found.", nil)
	case errors.Is(err, certificates.ErrRateLimited):
		w.Header().Set("Retry-After", "60")
		failure(w, r, 429, "rate_limited", "Try again later.", nil)
	case errors.Is(err, certificates.ErrExhausted):
		failure(w, r, 503, "reconciliation_required", "This original certificate operation requires reconciliation.", nil)
	default:
		productError(w, r, err)
	}
}
func certificateResult(w http.ResponseWriter, r *http.Request, v any, err error) {
	if err != nil {
		certificateError(w, r, err)
		return
	}
	respond(w, r, 200, v)
}
func certificateQuery(r *http.Request) (certificates.Query, error) {
	q := certificates.Query{Limit: 20}
	for k, vs := range r.URL.Query() {
		if (k != "limit" && k != "cursor") || len(vs) != 1 {
			return q, certificates.ErrValidation
		}
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		var err error
		q.Limit, err = strconv.Atoi(v)
		if err != nil {
			return q, certificates.ErrValidation
		}
	}
	q.After = r.URL.Query().Get("cursor")
	return q, q.Validate()
}
func certificateBudget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		certificateHeaders(w)
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
func (o *CertificateOptions) limited(w http.ResponseWriter, r *http.Request, purpose string) bool {
	if o == nil || nilLiveDependency(o.RateLimiter) {
		certificateError(w, r, certificates.ErrUnavailable)
		return false
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		certificateError(w, r, certificates.ErrValidation)
		return false
	}
	if err = o.RateLimiter.AllowCertificateRequest(r.Context(), purpose, ip); err != nil {
		certificateError(w, r, err)
		return false
	}
	return true
}
func MountCertificates(router chi.Router, account *IdentityOptions, o *CertificateOptions) {
	if o == nil {
		o = &CertificateOptions{}
	}
	router.Group(func(r chi.Router) {
		r.Use(certificateBudget, o.available, productAuth(account, o.Repository))
		r.With(staffOnly(true)).Get("/v1/certificate-command-heads/{channel}", func(w http.ResponseWriter, r *http.Request) {
			commands, ok := o.Repository.(certificates.CommandRepository)
			if !ok || nilLiveDependency(commands) {
				certificateError(w, r, certificates.ErrUnavailable)
				return
			}
			if r.URL.RawQuery != "" {
				certificateError(w, r, certificates.ErrValidation)
				return
			}
			v, err := commands.CommandHead(r.Context(), productSession(r), chi.URLParam(r, "channel"))
			certificateResult(w, r, v, err)
		})
		r.Get("/v1/certificate-batches", func(w http.ResponseWriter, r *http.Request) {
			q, e := certificateQuery(r)
			if e != nil {
				certificateError(w, r, e)
				return
			}
			v, e := o.Repository.Batches(r.Context(), productSession(r), q)
			certificateResult(w, r, v, e)
		})
		r.Get("/v1/certificates", func(w http.ResponseWriter, r *http.Request) {
			q, e := certificateQuery(r)
			if e != nil {
				certificateError(w, r, e)
				return
			}
			v, e := o.Repository.List(r.Context(), productSession(r), q)
			certificateResult(w, r, v, e)
		})
		for _, path := range []string{"/v1/certificate-progress", "/v1/batches/{batch_id}/certificate-progress"} {
			r.Get(path, func(w http.ResponseWriter, r *http.Request) {
				q, e := certificateQuery(r)
				if e != nil {
					certificateError(w, r, e)
					return
				}
				v, e := o.Repository.Progress(r.Context(), productSession(r), chi.URLParam(r, "batch_id"), q)
				certificateResult(w, r, v, e)
			})
		}
		r.Get("/v1/batches/{batch_id}/certificate-families/{family_id}/history", func(w http.ResponseWriter, r *http.Request) {
			q, e := certificateQuery(r)
			if e != nil {
				certificateError(w, r, e)
				return
			}
			v, e := o.Repository.History(r.Context(), productSession(r), chi.URLParam(r, "batch_id"), chi.URLParam(r, "family_id"), q)
			certificateResult(w, r, v, e)
		})
		r.Get("/v1/certificates/{id}", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Repository.Get(r.Context(), productSession(r), chi.URLParam(r, "id"))
			certificateResult(w, r, v, e)
		})
		r.Get("/v1/batches/{batch_id}/certificates", func(w http.ResponseWriter, r *http.Request) {
			q, e := certificateQuery(r)
			if e != nil {
				certificateError(w, r, e)
				return
			}
			v, e := o.Repository.Review(r.Context(), productSession(r), chi.URLParam(r, "batch_id"), q)
			certificateResult(w, r, v, e)
		})
		r.Group(func(write chi.Router) {
			write.Use(productMutation(account))
			write.Post("/v1/certificates/{id}/download-grants", func(w http.ResponseWriter, r *http.Request) {
				if nilLiveDependency(o.Downloader) {
					certificateError(w, r, certificates.ErrUnavailable)
					return
				}
				var in struct{}
				if !decodeLiveBody(w, r, &in) {
					return
				}
				v, e := o.Repository.Grant(r.Context(), productSession(r), chi.URLParam(r, "id"))
				certificateResult(w, r, v, e)
			})
			write.With(staffOnly(true)).Post("/v1/batches/{batch_id}/certificates/finalizations", o.change("finalize"))
			for _, kind := range []string{"revoke", "reissue", "correct_name"} {
				write.With(staffOnly(true)).Post("/v1/batches/{batch_id}/certificate-families/{family_id}/"+kind, o.change(kind))
			}
		})
	})
	router.With(certificateBudget, o.available).Get("/v1/public/certificates/{public_id}", func(w http.ResponseWriter, r *http.Request) {
		if nilLiveDependency(o.Repository) {
			certificateError(w, r, certificates.ErrUnavailable)
			return
		}
		if !o.limited(w, r, "public") {
			return
		}
		if r.URL.RawQuery != "" {
			certificateError(w, r, certificates.ErrNotFound)
			return
		}
		v, e := o.Repository.Verify(r.Context(), chi.URLParam(r, "public_id"))
		certificateResult(w, r, v, e)
	})
}
func (o *CertificateOptions) change(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := liveKey(w, r)
		if !ok {
			return
		}
		c := certificates.Change{Key: key, Kind: kind, BatchID: chi.URLParam(r, "batch_id"), FamilyID: chi.URLParam(r, "family_id")}
		commands, counted := o.Repository.(certificates.CommandRepository)
		var generation int64
		var body []byte
		if counted {
			var err error
			values := r.Header.Values("X-Command-Generation")
			if len(values) != 1 {
				certificateError(w, r, certificates.ErrValidation)
				return
			}
			generation, err = strconv.ParseInt(values[0], 10, 64)
			if err != nil || generation < 1 || generation > certificates.MaxCommandGeneration || strconv.FormatInt(generation, 10) != values[0] {
				certificateError(w, r, certificates.ErrValidation)
				return
			}
			body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
			if err != nil {
				var limit *http.MaxBytesError
				if errors.As(err, &limit) {
					failure(w, r, 413, "body_too_large", "Request exceeds 16 KiB.", nil)
				} else {
					certificateError(w, r, certificates.ErrValidation)
				}
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		if kind == "finalize" {
			var in struct {
				ExpectedRevision uint64 `json:"expected_revision"`
				CurriculumSHA256 string `json:"curriculum_sha256"`
				CompletionDate   string `json:"completion_date"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.ExpectedRevision = in.ExpectedRevision
			c.CurriculumSHA256 = in.CurriculumSHA256
			c.CompletionDate = in.CompletionDate
		} else {
			var in struct {
				ExpectedRevision uint64 `json:"expected_revision"`
				Reason           string `json:"reason"`
				SourceRef        string `json:"source_ref"`
				Name             string `json:"name,omitempty"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.ExpectedRevision = in.ExpectedRevision
			c.Reason = in.Reason
			c.SourceRef = in.SourceRef
			c.Name = in.Name
		}
		if err := c.Validate(); err != nil {
			certificateError(w, r, err)
			return
		}
		var v certificates.Receipt
		var e error
		if counted {
			v, e = commands.ChangeCommand(r.Context(), productSession(r), certificates.CommandRequest{Change: c, Generation: generation, Body: string(body)})
		} else {
			v, e = o.Repository.Change(r.Context(), productSession(r), c)
		}
		certificateResult(w, r, v, e)
	}
}

var certificateFilename = regexp.MustCompile(`^certificate-LB-C-[A-F0-9]{32}\.pdf$`)

func CertificateFilesHandler(o *CertificateOptions) http.Handler {
	r := chi.NewRouter()
	r.Use(certificateBudget, o.available)
	r.Get("/v1/certificate-files/{token}", func(w http.ResponseWriter, r *http.Request) {
		if o == nil || nilLiveDependency(o.Downloader) {
			certificateError(w, r, certificates.ErrUnavailable)
			return
		}
		origin, err := url.Parse(o.FilesOrigin)
		if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") || r.Host != origin.Host {
			certificateError(w, r, certificates.ErrUnavailable)
			return
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Range") != "" || r.URL.RawQuery != "" {
			certificateError(w, r, certificates.ErrNotFound)
			return
		}
		if !o.limited(w, r, "file") {
			return
		}
		v, err := o.Downloader.Redeem(r.Context(), chi.URLParam(r, "token"))
		if err != nil {
			certificateError(w, r, err)
			return
		}
		if r.Context().Err() != nil || !certificateFilename.MatchString(v.Filename) || len(v.PDF) < 1 || len(v.PDF) > certificates.MaxPDFBytes {
			certificateError(w, r, certificates.ErrUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": v.Filename}))
		w.Header().Set("Content-Length", strconv.Itoa(len(v.PDF)))
		w.Header().Set("Accept-Ranges", "none")
		controller := http.NewResponseController(w)
		if err = controller.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			certificateError(w, r, certificates.ErrUnavailable)
			return
		}
		_, _ = w.Write(v.PDF)
	})
	return r
}
