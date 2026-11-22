package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/go-chi/chi/v5"
)

type TeachingOptions struct{ Repository teaching.Repository }

func teachingError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, teaching.ErrValidation):
		failure(w, r, 422, "validation", "Check the request fields.", nil)
	case errors.Is(err, teaching.ErrNotFound):
		failure(w, r, 404, "not_found", "Teaching scope not found.", nil)
	case errors.Is(err, identity.ErrForbidden), errors.Is(err, identity.ErrSessionStale), errors.Is(err, identity.ErrUnauthenticated), errors.Is(err, identity.ErrSecurityUnavailable), errors.Is(err, identity.ErrRecoveryUnavailable):
		identityError(w, r, err)
	default:
		failure(w, r, 503, "teaching_unavailable", "Teaching information is temporarily unavailable.", nil)
	}
}

func teachingQuery(r *http.Request) (teaching.Query, error) {
	q := teaching.Query{Limit: 20}
	values, err := parseTeachingQuery(r)
	if err != nil {
		return q, err
	}
	if value, ok := values["limit"]; ok {
		q.Limit, err = strconv.Atoi(value)
		if err != nil {
			return q, teaching.ErrValidation
		}
	}
	q.After = values["cursor"]
	return q, q.Validate()
}

func parseTeachingQuery(r *http.Request) (map[string]string, error) {
	values := make(map[string]string)
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, teaching.ErrValidation
	}
	for key, v := range q {
		if (key != "limit" && key != "cursor") || len(v) != 1 || v[0] == "" {
			return nil, teaching.ErrValidation
		}
		values[key] = v[0]
	}
	return values, nil
}

func MountTeaching(router chi.Router, account *IdentityOptions, o *TeachingOptions) {
	if o == nil {
		o = &TeachingOptions{}
	}
	router.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Cache-Control", "private, no-store")
				if !liveIdentityReady(account) || nilLiveDependency(o.Repository) {
					teachingError(w, req, teaching.ErrUnavailable)
					return
				}
				account.authenticate(next).ServeHTTP(w, req)
			})
		}, purchaseBudget)
		read := func(kind string) http.HandlerFunc {
			return func(w http.ResponseWriter, req *http.Request) {
				q, err := teachingQuery(req)
				batch, class := chi.URLParam(req, "batch_id"), chi.URLParam(req, "class_id")
				if err != nil || batch != "" && !teaching.ValidID(batch) || class != "" && !teaching.ValidID(class) {
					teachingError(w, req, teaching.ErrValidation)
					return
				}
				session := productSession(req)
				var out any
				switch kind {
				case "batches":
					out, err = o.Repository.Batches(req.Context(), session, q)
				case "classes":
					out, err = o.Repository.Classes(req.Context(), session, q)
				case "batch":
					out, err = o.Repository.BatchRoster(req.Context(), session, batch, q)
				case "class":
					out, err = o.Repository.ClassRoster(req.Context(), session, batch, class, q)
				}
				if err != nil {
					teachingError(w, req, err)
					return
				}
				respond(w, req, 200, out)
			}
		}
		r.Get("/v1/teaching/batches", read("batches"))
		r.Get("/v1/teaching/classes", read("classes"))
		r.Get("/v1/teaching/batches/{batch_id}/roster", read("batch"))
		r.Get("/v1/teaching/batches/{batch_id}/classes/{class_id}/roster", read("class"))
	})
}
