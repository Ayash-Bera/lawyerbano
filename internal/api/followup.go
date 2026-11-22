package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/go-chi/chi/v5"
)

type FollowupOptions struct{ Repository followup.Repository }

func followupError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, followup.ErrValidation):
		failure(w, r, 422, "validation", "Check the request fields.", nil)
	case errors.Is(err, followup.ErrLimit):
		failure(w, r, 422, "result_limit", "Narrow the scope or search before continuing.", nil)
	case errors.Is(err, followup.ErrConflict):
		failure(w, r, 409, "revision_conflict", "The request or resource changed. Refresh before continuing.", nil)
	case errors.Is(err, followup.ErrNotFound):
		failure(w, r, 404, "not_found", "Resource not found.", nil)
	case errors.Is(err, followup.ErrUnavailable):
		failure(w, r, 503, "unavailable", "Current evidence is unavailable.", nil)
	default:
		productError(w, r, err)
	}
}
func followupResult(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		followupError(w, r, err)
		return
	}
	respond(w, r, status, v)
}
func followupQuery(r *http.Request) (followup.Query, error) {
	q := followup.Query{Scope: followup.Scope{Kind: "platform"}, Limit: 25}
	values := r.URL.Query()
	allowed := map[string]bool{"scope_kind": true, "scope_id": true, "q": true, "source": true, "state": true, "type": true, "severity": true, "unread": true, "limit": true, "after": true}
	for key, vs := range values {
		if !allowed[key] || len(vs) != 1 {
			return q, followup.ErrValidation
		}
	}
	if v := values.Get("scope_kind"); v != "" {
		q.Scope.Kind = v
	}
	q.Scope.ID = values.Get("scope_id")
	q.Q = values.Get("q")
	q.Source = values.Get("source")
	q.State = values.Get("state")
	q.Type = values.Get("type")
	q.Severity = values.Get("severity")
	q.After = values.Get("after")
	if v := values.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return q, followup.ErrValidation
		}
		q.Limit = n
	}
	if v := values.Get("unread"); v != "" {
		if v != "true" && v != "false" {
			return q, followup.ErrValidation
		}
		q.Unread = v == "true"
	}
	return q, followup.ValidateQuery(q)
}
func MountFollowup(router chi.Router, account *IdentityOptions, o *FollowupOptions) {
	if o == nil {
		o = &FollowupOptions{}
	}
	router.Group(func(r chi.Router) {
		r.Use(productAuth(account, o.Repository), purchaseBudget)
		const base = "/v1/staff/followup"
		r.Get(base+"/scope-choices", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r, "kind", "action")
			if e != nil {
				followupError(w, r, followup.ErrValidation)
				return
			}
			v, e := o.Repository.Choices(r.Context(), productSession(r), r.URL.Query().Get("action"), r.URL.Query().Get("kind"), q)
			followupResult(w, r, 200, v, e)
		})
		r.Get(base+"/scopes", func(w http.ResponseWriter, r *http.Request) {
			values, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil {
				followupError(w, r, followup.ErrValidation)
				return
			}
			var requested []followup.Scope
			for key, vs := range values {
				if (key != "export_scope_kind" && key != "export_scope_id") || len(vs) != 1 {
					followupError(w, r, followup.ErrValidation)
					return
				}
			}
			if len(values) != 0 {
				scope := followup.Scope{Kind: values.Get("export_scope_kind"), ID: values.Get("export_scope_id")}
				if followup.ValidateScope(scope) != nil || scope.Kind == "platform" && values.Has("export_scope_id") {
					followupError(w, r, followup.ErrValidation)
					return
				}
				requested = append(requested, scope)
			}
			v, e := o.Repository.Scopes(r.Context(), productSession(r), requested...)
			followupResult(w, r, 200, v, e)
		})
		r.Get(base+"/leads", func(w http.ResponseWriter, r *http.Request) {
			q, e := followupQuery(r)
			if e != nil {
				followupError(w, r, e)
				return
			}
			v, e := o.Repository.Leads(r.Context(), productSession(r), q)
			followupResult(w, r, 200, v, e)
		})
		r.Get(base+"/purchases", func(w http.ResponseWriter, r *http.Request) {
			q, e := followupQuery(r)
			if e != nil {
				followupError(w, r, e)
				return
			}
			v, e := o.Repository.Purchases(r.Context(), productSession(r), q)
			followupResult(w, r, 200, v, e)
		})
		r.Get(base+"/events", func(w http.ResponseWriter, r *http.Request) {
			q, e := followupQuery(r)
			if e != nil {
				followupError(w, r, e)
				return
			}
			v, e := o.Repository.Events(r.Context(), productSession(r), q)
			followupResult(w, r, 200, v, e)
		})
		r.Get(base+"/contact-exports/{id}", func(w http.ResponseWriter, r *http.Request) {
			if len(r.URL.Query()) != 0 {
				followupError(w, r, followup.ErrValidation)
				return
			}
			v, e := o.Repository.Export(r.Context(), productSession(r), chi.URLParam(r, "id"))
			followupResult(w, r, 200, v, e)
		})
		r.Get(base+"/contact-exports/{id}/download", func(w http.ResponseWriter, r *http.Request) {
			if len(r.URL.Query()) != 0 {
				followupError(w, r, followup.ErrValidation)
				return
			}
			w.Header().Set("X-Content-Type-Options", "nosniff")
			v, e := o.Repository.Download(r.Context(), productSession(r), chi.URLParam(r, "id"))
			followupResult(w, r, 200, v, e)
		})
		r.Group(func(writes chi.Router) {
			writes.Use(productMutation(account))
			writes.Post(base+"/contact-exports", func(w http.ResponseWriter, r *http.Request) {
				key, ok := liveKey(w, r)
				if !ok {
					return
				}
				var in followup.ExportRequest
				if !decodeFollowupBody(w, r, &in) {
					return
				}
				if followup.ValidateQuery(in.Query) != nil || in.ExpectedRevision != 0 || in.Query.After != "" {
					followupError(w, r, followup.ErrValidation)
					return
				}
				v, e := o.Repository.CreateExport(r.Context(), productSession(r), key, in)
				followupResult(w, r, 201, v, e)
			})
			writes.Post(base+"/events/read", func(w http.ResponseWriter, r *http.Request) {
				key, ok := liveKey(w, r)
				if !ok {
					return
				}
				var in followup.ReadRequest
				if !decodeFollowupBody(w, r, &in) {
					return
				}
				v, e := o.Repository.MarkRead(r.Context(), productSession(r), key, in)
				followupResult(w, r, 200, v, e)
			})
		})
	})
}
func decodeFollowupBody(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			failure(w, r, 413, "body_too_large", "Request exceeds 16 KiB.", nil)
		} else {
			followupError(w, r, followup.ErrValidation)
		}
		return false
	}
	invalid := func() bool { followupError(w, r, followup.ErrValidation); return false }
	if !utf8.Valid(raw) || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return invalid()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return invalid()
	}
	required := []string{"query", "expected_revision"}
	if _, ok := out.(*followup.ReadRequest); ok {
		required = append(required, "event_id", "version", "read")
	}
	for _, field := range required {
		if _, ok := fields[field]; !ok {
			return invalid()
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !followupJSONValue(d, 0) {
		return invalid()
	}
	if _, err = d.Token(); err != io.EOF {
		return invalid()
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return invalid()
	}
	return true
}
func followupJSONValue(d *json.Decoder, depth int) bool {
	if depth > 5 {
		return false
	}
	token, err := d.Token()
	if err != nil || token == nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}
	if delim != '{' {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return false
		}
		seen[name] = true
		if !followupJSONValue(d, depth+1) {
			return false
		}
	}
	token, err = d.Token()
	return err == nil && token == json.Delim('}')
}
