package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type FinanceAssetRepository interface {
	CheckHistory(context.Context) error
	FinanceOperation(context.Context, identity.Session, string) (finance.Operation, error)
	Documents(context.Context, identity.Session, string, int, string) (finance.DocumentPage, error)
	StaffDocuments(context.Context, identity.Session, int, string) (finance.DocumentPage, error)
	Document(context.Context, identity.Session, string) (finance.Document, error)
	RequestDocumentRender(context.Context, identity.Session, string, string, finance.RevisionRequest) (finance.Operation, error)
	ExportScopes(context.Context, identity.Session) (finance.ExportScopes, error)
	CurrentExportAttempt(context.Context, identity.Session, finance.ExportRequest) (finance.ExportAttempt, error)
	CreateExport(context.Context, identity.Session, string, finance.ExportRequest) (finance.Operation, error)
	Exports(context.Context, identity.Session, int, string) (finance.ExportPage, error)
	Export(context.Context, identity.Session, string) (finance.Export, error)
	CreateDocumentDownload(context.Context, identity.Session, string, string, finance.RevisionRequest) (finance.DownloadGrant, error)
	CreateExportDownload(context.Context, identity.Session, string, string) (finance.DownloadGrant, error)
}

type FinanceDownloader interface {
	Download(context.Context, identity.Session, string) (finance.DownloadContent, error)
}

type FinanceAssetOptions struct {
	Enabled    bool
	Repository FinanceAssetRepository
	Service    FinanceDownloader
}

func (o *FinanceAssetOptions) mount(router chi.Router, account *IdentityOptions) {
	if o == nil || o.Repository == nil || account == nil || account.Service == nil || account.Accounts == nil {
		return
	}
	router.Group(func(r chi.Router) {
		r.Use(purchaseBudget, account.authenticate)
		r.Get("/v1/orders/{id}/documents", o.documents)
		r.Get("/v1/documents/{id}", o.document)
		r.With(staffOnly(false)).Get("/v1/staff/documents", o.staffDocuments)
		r.Get("/v1/finance/export-scopes", o.exportScopes)
		r.Get("/v1/finance/export-attempt", o.exportAttempt)
		r.Get("/v1/finance/exports", o.exports)
		r.Get("/v1/finance/exports/{id}", o.export)
		r.Get("/v1/downloads/{id}", o.download)
		r.Group(func(write chi.Router) {
			write.Use(account.mutation, o.writable)
			write.With(staffOnly(true)).Post("/v1/staff/documents/{id}/render", o.render)
			write.Post("/v1/finance/exports", o.createExport)
			write.Post("/v1/documents/{id}/download", o.documentGrant)
			write.Post("/v1/finance/exports/{id}/download", o.exportGrant)
		})
	})
}

func (o *FinanceAssetOptions) writable(next http.Handler) http.Handler {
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

func (o *FinanceAssetOptions) ready(r *http.Request) bool {
	return o.Enabled && o.Repository.CheckHistory(r.Context()) == nil
}

func (o *FinanceAssetOptions) visibleDocument(r *http.Request, v finance.Document, ready bool) finance.Document {
	if !ready {
		v.AllowedActions = finance.DocumentActions{}
	}
	a := r.Context().Value(authContextKey{}).(identityContext).Account
	if a.Role != "super_admin" || !a.EmailVerified || !a.ProfileComplete {
		v.AllowedActions.Render = false
	}
	if o.Service == nil {
		v.AllowedActions.Download = false
	}
	return v
}

func (o *FinanceAssetOptions) documents(w http.ResponseWriter, r *http.Request) {
	id, ok := financeResource(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.ready(r)
	v, err := o.Repository.Documents(r.Context(), session, id, 100, "")
	if err != nil {
		financeError(w, r, err)
		return
	}
	for i := range v.Documents {
		v.Documents[i] = o.visibleDocument(r, v.Documents[i], ready)
	}
	respond(w, r, 200, map[string]any{"documents": v.Documents})
}

func (o *FinanceAssetOptions) staffDocuments(w http.ResponseWriter, r *http.Request) {
	limit, after, ok := financePage(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.ready(r)
	v, err := o.Repository.StaffDocuments(r.Context(), session, limit, after)
	if err != nil {
		financeError(w, r, err)
		return
	}
	for i := range v.Documents {
		v.Documents[i] = o.visibleDocument(r, v.Documents[i], ready)
	}
	respond(w, r, 200, v)
}

func (o *FinanceAssetOptions) document(w http.ResponseWriter, r *http.Request) {
	id, ok := financeResource(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.ready(r)
	v, err := o.Repository.Document(r.Context(), session, id)
	if err != nil {
		financeError(w, r, err)
		return
	}
	respond(w, r, 200, map[string]any{"document": o.visibleDocument(r, v, ready)})
}

func (o *FinanceAssetOptions) operationResponse(w http.ResponseWriter, r *http.Request, key, kind, resource string, status int, mutationErr error) {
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
	if !validFinanceOperation(v, key) || v.ResourceKind != kind || (v.ResourceID != nil && *v.ResourceID != resource) {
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

func (o *FinanceAssetOptions) render(w http.ResponseWriter, r *http.Request) {
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in finance.RevisionRequest
	if !decodeIdentityBody(w, r, &in) || !financeRevision(w, r, in.ExpectedRevision) {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.RequestDocumentRender(r.Context(), session, id, key, in)
	o.operationResponse(w, r, key, "document", id, 200, err)
}

func (o *FinanceAssetOptions) exportScopes(w http.ResponseWriter, r *http.Request) {
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.ready(r)
	v, err := o.Repository.ExportScopes(r.Context(), session)
	if err != nil {
		financeError(w, r, err)
		return
	}
	if !ready {
		v.Scopes = []finance.ExportScope{}
	}
	respond(w, r, 200, v)
}

func (o *FinanceAssetOptions) exportAttempt(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	in := finance.ExportRequest{Dataset: q.Get("dataset"), Scope: finance.ExportScope{Kind: q.Get("scope_kind"), ID: q.Get("scope_id")}, From: q.Get("from"), To: q.Get("to")}
	if _, _, err := finance.ValidateExportRequest(in); err != nil {
		financeError(w, r, err)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.ready(r)
	v, err := o.Repository.CurrentExportAttempt(r.Context(), session, in)
	if err != nil {
		financeError(w, r, err)
		return
	}
	if v.Attempt != nil && (!validFinanceOperation(*v.Attempt, v.Attempt.OperationID) || v.Attempt.ResourceKind != "export" || (v.Attempt.Status == "pending" && v.AllowedActions.CreateNew)) {
		financeError(w, r, checkout.ErrRecovery)
		return
	}
	if !ready {
		v.AllowedActions.CreateNew = false
	}
	respond(w, r, 200, v)
}

func (o *FinanceAssetOptions) createExport(w http.ResponseWriter, r *http.Request) {
	key, ok := purchaseKey(w, r)
	if !ok {
		return
	}
	var in finance.ExportRequest
	if !decodeIdentityBody(w, r, &in) {
		return
	}
	if _, _, err := finance.ValidateExportRequest(in); err != nil {
		financeError(w, r, err)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	_, err := o.Repository.CreateExport(r.Context(), session, key, in)
	o.operationResponse(w, r, key, "export", key, 201, err)
}

func (o *FinanceAssetOptions) visibleExport(v finance.Export, ready bool) finance.Export {
	if !ready || o.Service == nil {
		v.AllowedActions = finance.ExportActions{}
	}
	return v
}

func (o *FinanceAssetOptions) exports(w http.ResponseWriter, r *http.Request) {
	limit, after, ok := financePage(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.ready(r)
	v, err := o.Repository.Exports(r.Context(), session, limit, after)
	if err != nil {
		financeError(w, r, err)
		return
	}
	for i := range v.Exports {
		v.Exports[i] = o.visibleExport(v.Exports[i], ready)
	}
	respond(w, r, 200, v)
}

func (o *FinanceAssetOptions) export(w http.ResponseWriter, r *http.Request) {
	id, ok := financeResource(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	ready := o.ready(r)
	v, err := o.Repository.Export(r.Context(), session, id)
	if err != nil {
		financeError(w, r, err)
		return
	}
	respond(w, r, 200, map[string]any{"export": o.visibleExport(v, ready)})
}

func assetGrantResponse(w http.ResponseWriter, r *http.Request, key string, v finance.DownloadGrant, err error) {
	if err != nil {
		financeError(w, r, err)
		return
	}
	_, timeErr := v.ExpiresAt.MarshalJSON()
	if v.DownloadID != key || v.ContentPath != "/v1/downloads/"+key || v.ExpiresAt.IsZero() || v.ExpiresAt.Year() < 1 || timeErr != nil {
		financeError(w, r, checkout.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}

func (o *FinanceAssetOptions) documentGrant(w http.ResponseWriter, r *http.Request) {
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
	v, err := o.Repository.CreateDocumentDownload(r.Context(), session, id, key, in)
	assetGrantResponse(w, r, key, v, err)
}

func (o *FinanceAssetOptions) exportGrant(w http.ResponseWriter, r *http.Request) {
	if o.Service == nil {
		financeError(w, r, checkout.ErrUnavailable)
		return
	}
	id, key, ok := financeWriteIDs(w, r)
	if !ok {
		return
	}
	var in map[string]json.RawMessage
	if !decodeIdentityBody(w, r, &in) {
		return
	}
	if in == nil || len(in) != 0 {
		financeError(w, r, checkout.ErrValidation)
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	v, err := o.Repository.CreateExportDownload(r.Context(), session, id, key)
	assetGrantResponse(w, r, key, v, err)
}

func exclusivelyDownloadExpired(err error) bool {
	switch v := err.(type) {
	case interface{ Unwrap() []error }:
		causes := v.Unwrap()
		if len(causes) == 0 {
			return false
		}
		for _, cause := range causes {
			if !exclusivelyDownloadExpired(cause) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return exclusivelyDownloadExpired(v.Unwrap())
	default:
		return err == finance.ErrDownloadExpired
	}
}

func (o *FinanceAssetOptions) download(w http.ResponseWriter, r *http.Request) {
	if !o.Enabled || o.Service == nil {
		financeError(w, r, checkout.ErrUnavailable)
		return
	}
	id, ok := financeResource(w, r)
	if !ok {
		return
	}
	session := r.Context().Value(authContextKey{}).(identityContext).Session
	v, err := o.Service.Download(r.Context(), session, id)
	if err != nil {
		if exclusivelyDownloadExpired(err) {
			failure(w, r, 410, "download_expired", "This grant expired. Request a new download grant to continue.", nil)
		} else {
			financeError(w, r, err)
		}
		return
	}
	extension, limit := "", 0
	switch v.MIME {
	case "application/pdf":
		extension, limit = ".pdf", 10<<20
	case "text/csv":
		extension, limit = ".csv", finance.ExportMaxBytes
	}
	if extension == "" || !strings.HasSuffix(v.Filename, extension) || !purchaseID(strings.TrimSuffix(v.Filename, extension)) || len(v.Body) == 0 || len(v.Body) > limit {
		financeError(w, r, checkout.ErrRecovery)
		return
	}
	w.Header().Set("Content-Type", v.MIME)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `attachment; filename="`+v.Filename+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(v.Body)))
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(v.Body); err != nil {
		slog.WarnContext(r.Context(), "download response interrupted", "request_id", r.Context().Value(requestKey{}))
	}
}
