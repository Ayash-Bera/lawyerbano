package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/go-chi/chi/v5"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strconv"
	"unicode/utf8"
)

type CourseworkOptions struct {
	Enabled    bool
	Repository coursework.Repository
}

func (o *CourseworkOptions) Available() bool {
	return o != nil && o.Enabled && !nilLiveDependency(o.Repository)
}
func (o *CourseworkOptions) Mount(router chi.Router, account *IdentityOptions, checks ...func(context.Context) error) {
	if o == nil || nilLiveDependency(o.Repository) || !liveIdentityReady(account) {
		return
	}
	router.Group(func(r chi.Router) {
		r.Use(livePrivate, purchaseBudget, account.authenticate, func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !o.Available() {
					courseworkError(w, r, coursework.ErrUnavailable)
					return
				}
				if err := liveEffects(r.Context(), checks); err != nil {
					courseworkError(w, r, err)
					return
				}
				next.ServeHTTP(w, r)
			})
		})
		r.Get("/v1/coursework/batches", o.batches)
		r.Get("/v1/batches/{id}/materials", o.materials)
		r.Get("/v1/materials/{id}", o.material)
		r.Get("/v1/coursework/operations/{id}", o.operation)
		o.mountAssignments(r, account)
		r.Group(func(w chi.Router) {
			w.Use(account.mutation, liveRoles("admin", "instructor", "super_admin"))
			w.Post("/v1/batches/{id}/materials", o.createMaterial)
			w.Patch("/v1/materials/{id}", o.editMaterial)
			w.Post("/v1/materials/{id}/publish", o.publishMaterial)
			w.Post("/v1/materials/{id}/remove", o.removeMaterial)
		})
	})
}
func courseworkError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case financeIdentityError(err):
		identityError(w, r, err)
	case errors.Is(err, coursework.ErrValidation):
		failure(w, r, 422, "validation", "Check the material fields and identifiers.", nil)
	case errors.Is(err, coursework.ErrConflict):
		failure(w, r, 409, "operation_conflict", "Reload the current revision or check the original operation.", nil)
	case errors.Is(err, coursework.ErrNotFound), errors.Is(err, checkout.ErrNotFound):
		failure(w, r, 404, "not_found", "Material not found.", nil)
	case errors.Is(err, coursework.ErrHeld):
		failure(w, r, 409, "inspection_required", "Every selected file must finish inspection before publication.", nil)
	default:
		failure(w, r, 503, "coursework_unavailable", "Coursework is temporarily unavailable.", nil)
	}
}
func courseworkID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := chi.URLParam(r, "id")
	if !purchaseID(id) {
		courseworkError(w, r, coursework.ErrValidation)
		return "", false
	}
	return id, true
}
func courseworkKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := r.Header.Get("Idempotency-Key")
	if len(r.Header.Values("Idempotency-Key")) != 1 || !purchaseID(key) {
		courseworkError(w, r, coursework.ErrValidation)
		return "", false
	}
	return key, true
}
func courseworkPage(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	q := r.URL.Query()
	limit := 20
	var err error
	for key, values := range q {
		if (key != "cursor" && key != "limit") || len(values) != 1 {
			courseworkError(w, r, coursework.ErrValidation)
			return "", 0, false
		}
	}
	if raw, ok := q["limit"]; ok {
		limit, err = strconv.Atoi(raw[0])
	}
	cursor := q.Get("cursor")
	if err != nil || limit < 1 || limit > 100 || (cursor != "" && !purchaseID(cursor)) {
		courseworkError(w, r, coursework.ErrValidation)
		return "", 0, false
	}
	return cursor, limit, true
}
func (o *CourseworkOptions) batches(w http.ResponseWriter, r *http.Request) {
	cursor, limit, ok := courseworkPage(w, r)
	if !ok {
		return
	}
	v, err := o.Repository.Batches(r.Context(), liveSession(r), cursor, limit)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, 200, v)
}
func (o *CourseworkOptions) materials(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	cursor, limit, ok := courseworkPage(w, r)
	if !ok {
		return
	}
	v, err := o.Repository.Materials(r.Context(), liveSession(r), id, cursor, limit)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, 200, v)
}
func (o *CourseworkOptions) material(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	v, err := o.Repository.Material(r.Context(), liveSession(r), id)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, 200, v)
}
func (o *CourseworkOptions) operation(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	v, err := o.Repository.Operation(r.Context(), liveSession(r), id)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, 200, v)
}
func (o *CourseworkOptions) createMaterial(w http.ResponseWriter, r *http.Request) {
	o.writeMaterial(w, r, true)
}
func (o *CourseworkOptions) editMaterial(w http.ResponseWriter, r *http.Request) {
	o.writeMaterial(w, r, false)
}
func (o *CourseworkOptions) writeMaterial(w http.ResponseWriter, r *http.Request, create bool) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input coursework.MaterialInput
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	var op coursework.Operation
	var err error
	status := 200
	if create {
		op, err = o.Repository.CreateMaterial(r.Context(), liveSession(r), id, key, input)
		status = 201
	} else {
		op, err = o.Repository.EditMaterial(r.Context(), liveSession(r), id, key, input)
	}
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, status, op)
}
func (o *CourseworkOptions) publishMaterial(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input coursework.PublishInput
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	op, err := o.Repository.PublishMaterial(r.Context(), liveSession(r), id, key, input)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, 200, op)
}

func decodeCourseworkBody(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	if err != nil {
		failure(w, r, 413, "body_too_large", "Request exceeds 128 KiB.", nil)
		return false
	}
	invalid := func() bool { courseworkError(w, r, coursework.ErrValidation); return false }
	if !utf8.Valid(raw) {
		return invalid()
	}
	if !courseworkJSONValue(json.NewDecoder(bytes.NewReader(raw)), 0) {
		return invalid()
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return invalid()
	}
	fields := map[string]reflect.Type{}
	liveJSONFields(reflect.TypeOf(out).Elem(), fields)
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		_, known := fields[key]
		if err != nil || !ok || !known || seen[key] {
			return invalid()
		}
		seen[key] = true
		var value json.RawMessage
		if decoder.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return invalid()
		}
	}
	if _, err = decoder.Token(); err != nil {
		return invalid()
	}
	if _, err = decoder.Token(); err != io.EOF {
		return invalid()
	}
	if len(seen) != len(fields) {
		return invalid()
	}
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil {
		return invalid()
	}
	return true
}

func courseworkJSONValue(decoder *json.Decoder, depth int) bool {
	if depth > 32 {
		return false
	}
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			token, err := decoder.Token()
			key, ok := token.(string)
			if err != nil || !ok || seen[key] {
				return false
			}
			seen[key] = true
			if !courseworkJSONValue(decoder, depth+1) {
				return false
			}
		}
		token, err = decoder.Token()
		return err == nil && token == json.Delim('}')
	case '[':
		for decoder.More() {
			if !courseworkJSONValue(decoder, depth+1) {
				return false
			}
		}
		token, err = decoder.Token()
		return err == nil && token == json.Delim(']')
	default:
		return false
	}
}
