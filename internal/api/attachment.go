package api

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/go-chi/chi/v5"
	"net/http"
)

type AttachmentOptions struct {
	Enabled          bool
	DownloadsEnabled bool
	Service          *attachments.Service
}

func (o *AttachmentOptions) Available() bool { return o != nil && o.Enabled && o.Service.Available() }
func (o *AttachmentOptions) DownloadAvailable() bool {
	return o != nil && (o.Enabled || o.DownloadsEnabled) && o.Service.DownloadAvailable()
}
func (o *AttachmentOptions) Mount(router chi.Router, account *IdentityOptions, checks ...func(context.Context) error) {
	if o == nil || o.Service == nil || !liveIdentityReady(account) {
		return
	}
	router.With(livePrivate, purchaseBudget, account.authenticate, account.mutation).Post("/v1/files/{id}/download-grants", func(w http.ResponseWriter, r *http.Request) {
		if !o.DownloadAvailable() {
			attachmentError(w, r, attachments.ErrUnavailable)
			return
		}
		if err := liveEffects(r.Context(), checks); err != nil {
			attachmentError(w, r, err)
			return
		}
		o.downloadGrant(w, r)
	})
	router.Group(func(r chi.Router) {
		r.Use(livePrivate, purchaseBudget, account.authenticate, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !o.Available() {
					attachmentError(w, r, attachments.ErrUnavailable)
					return
				}
				if err := liveEffects(r.Context(), checks); err != nil {
					attachmentError(w, r, err)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/v1/uploads/{id}", o.upload)
		r.With(liveRoles("admin", "instructor", "super_admin")).Get("/v1/materials/{id}/uploads", o.uploads)
		r.Group(func(r chi.Router) {
			r.Use(account.mutation, liveRoles("admin", "instructor", "super_admin"))
			r.Post("/v1/materials/{id}/uploads", o.createUpload)
			r.Post("/v1/uploads/{id}/parts", o.part)
			r.Post("/v1/uploads/{id}/complete", o.complete)
		})
	})
}
func (o *AttachmentOptions) uploads(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	cursor, limit, ok := courseworkPage(w, r)
	if !ok {
		return
	}
	page, err := o.Service.Uploads(r.Context(), liveSession(r), id, cursor, limit)
	if err != nil {
		attachmentError(w, r, err)
		return
	}
	respond(w, r, 200, page)
}
func attachmentError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, attachments.ErrValidation):
		failure(w, r, 422, "validation", "Check the file request and identifiers.", nil)
	case errors.Is(err, attachments.ErrConflict):
		failure(w, r, 409, "operation_conflict", "Reload the upload status or check the original operation.", nil)
	case errors.Is(err, attachments.ErrNotFound):
		failure(w, r, 404, "not_found", "File not found.", nil)
	case errors.Is(err, attachments.ErrIntegrity):
		failure(w, r, 409, "file_integrity", "The file bytes could not be verified.", nil)
	case errors.Is(err, attachments.ErrUncertain):
		failure(w, r, 503, "outcome_uncertain", "Check the original upload status before retrying.", nil)
	case errors.Is(err, attachments.ErrUnavailable), errors.Is(err, attachments.ErrLeaseLost):
		failure(w, r, 503, "attachments_unavailable", "File processing is temporarily unavailable.", nil)
	default:
		courseworkError(w, r, err)
	}
}
func (o *AttachmentOptions) upload(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	u, err := o.Service.Upload(r.Context(), liveSession(r), id)
	if err != nil {
		attachmentError(w, r, err)
		return
	}
	respond(w, r, 200, u)
}
func (o *AttachmentOptions) createUpload(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input attachments.UploadInput
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	u, err := o.Service.CreateUpload(r.Context(), liveSession(r), id, key, input)
	if err != nil {
		attachmentError(w, r, err)
		return
	}
	respond(w, r, 202, u)
}
func (o *AttachmentOptions) part(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input attachments.PartInput
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	part, err := o.Service.Part(r.Context(), liveSession(r), id, key, input)
	if err != nil {
		attachmentError(w, r, err)
		return
	}
	respond(w, r, 200, part)
}
func (o *AttachmentOptions) complete(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input attachments.CompleteInput
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	u, err := o.Service.CompleteUpload(r.Context(), liveSession(r), id, key, input)
	if err != nil {
		attachmentError(w, r, err)
		return
	}
	respond(w, r, 202, u)
}
