package api

import (
	"context"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/go-chi/chi/v5"
)

func (o *AssessmentOptions) mountResources(r chi.Router, origin, mutation func(http.Handler) http.Handler) {
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if nilLiveDependency(o.Resources) {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/v1/assessment-orders/{id}/resources", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Resources.Resources(r.Context(), productSession(r), chi.URLParam(r, "id"))
			assessmentResult(w, r, "resources", v, e)
		})
		r.Get("/v1/assessment-resource-downloads/{id}", o.resourceDownload)
		r.Group(func(r chi.Router) {
			r.Use(origin, mutation)
			r.Post("/v1/staff/assessment-resources", func(w http.ResponseWriter, r *http.Request) {
				key, ok := purchaseKey(w, r)
				if !ok {
					return
				}
				var in assessments.Resource
				if !decodeIdentityBody(w, r, &in) {
					return
				}
				e := o.Resources.RegisterResource(r.Context(), productSession(r), key, in)
				assessmentResult(w, r, "saved", true, e)
			})
			r.Post("/v1/assessment-orders/{id}/resources/{resourceID}/download-grants", func(w http.ResponseWriter, r *http.Request) {
				key, ok := purchaseKey(w, r)
				if !ok {
					return
				}
				var in struct{}
				if !decodeIdentityBody(w, r, &in) {
					return
				}
				if o.ResourceFiles == nil || !o.ResourceFiles.DownloadAvailable() {
					assessmentError(w, r, assessments.ErrUnavailable)
					return
				}
				v, e := o.Resources.GrantResource(r.Context(), productSession(r), chi.URLParam(r, "id"), chi.URLParam(r, "resourceID"), key)
				assessmentResult(w, r, "download", v, e)
			})
		})
	})
}

func (o *AssessmentOptions) resourceDownload(w http.ResponseWriter, r *http.Request) {
	if o.ResourceFiles == nil {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	session, id := productSession(r), chi.URLParam(r, "id")
	transfer, err := o.ResourceFiles.OpenAuthorizedDownload(r.Context(), func(ctx context.Context) (attachments.DownloadSource, error) {
		return o.Resources.RedeemResource(ctx, session, id)
	}, func(ctx context.Context, source attachments.DownloadSource) error {
		return o.Resources.RevalidateResource(ctx, session, id, source)
	})
	if err != nil {
		assessmentError(w, r, err)
		return
	}
	defer transfer.Body.Close()
	if err = http.NewResponseController(w).SetWriteDeadline(transfer.Deadline); err != nil {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	first := make([]byte, min(transfer.Size, 32<<10))
	if _, err = io.ReadFull(transfer.Body, first); err != nil {
		assessmentError(w, r, assessments.ErrUnavailable)
		return
	}
	if err = transfer.Revalidate(); err != nil {
		assessmentError(w, r, err)
		return
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": transfer.Filename}))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'none'")
	w.Header().Set("Content-Length", strconv.FormatInt(transfer.Size, 10))
	if _, err = w.Write(first); err != nil {
		panic(http.ErrAbortHandler)
	}
	if _, err = io.CopyN(w, transfer.Body, transfer.Size-int64(len(first))); err != nil {
		panic(http.ErrAbortHandler)
	}
}
