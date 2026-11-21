package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/go-chi/chi/v5"
)

type DiscussionOptions struct{ Repository discussions.Repository }

func productError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, discussions.ErrValidation):
		failure(w, r, 422, "validation", "Check the request fields.", nil)
	case errors.Is(err, discussions.ErrConflict):
		failure(w, r, 409, "revision_conflict", "This resource changed. Reload before saving.", nil)
	case errors.Is(err, discussions.ErrNotFound), errors.Is(err, live.ErrNotFound):
		failure(w, r, 404, "not_found", "Resource not found.", nil)
	case errors.Is(err, identity.ErrForbidden), errors.Is(err, identity.ErrSessionStale), errors.Is(err, identity.ErrUnauthenticated), errors.Is(err, identity.ErrSecurityUnavailable), errors.Is(err, identity.ErrRecoveryUnavailable):
		identityError(w, r, err)
	default:
		failure(w, r, 503, "resource_unavailable", "This resource is temporarily unavailable.", nil)
	}
}
func productAuth(account *IdentityOptions, repository any) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			if !liveIdentityReady(account) || nilLiveDependency(repository) {
				productError(w, r, discussions.ErrUnavailable)
				return
			}
			account.authenticate(next).ServeHTTP(w, r)
		})
	}
}
func productMutation(account *IdentityOptions) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if account == nil {
				productError(w, r, discussions.ErrUnavailable)
				return
			}
			account.mutation(next).ServeHTTP(w, r)
		})
	}
}
func productQuery(r *http.Request, extra ...string) (discussions.Query, error) {
	q := discussions.Query{Limit: 20}
	allowed := map[string]bool{"limit": true, "cursor": true, "hidden": true}
	for _, key := range extra {
		allowed[key] = true
	}
	for key, values := range r.URL.Query() {
		if !allowed[key] || len(values) != 1 {
			return q, discussions.ErrValidation
		}
	}
	var err error
	if value := r.URL.Query().Get("limit"); value != "" {
		q.Limit, err = strconv.Atoi(value)
		if err != nil {
			return q, discussions.ErrValidation
		}
	}
	q.After = r.URL.Query().Get("cursor")
	hidden := r.URL.Query().Get("hidden")
	if hidden != "" && hidden != "true" && hidden != "false" {
		return q, discussions.ErrValidation
	}
	q.Hidden = hidden == "true"
	return q, q.Validate()
}
func productSession(r *http.Request) identity.Session {
	return r.Context().Value(authContextKey{}).(identityContext).Session
}
func productResult(w http.ResponseWriter, r *http.Request, status int, data any, err error) {
	if err != nil {
		productError(w, r, err)
		return
	}
	respond(w, r, status, data)
}

func MountDiscussions(router chi.Router, account *IdentityOptions, o *DiscussionOptions) {
	if o == nil {
		o = &DiscussionOptions{}
	}
	router.Group(func(r chi.Router) {
		r.Use(productAuth(account, o.Repository), purchaseBudget)
		r.Get("/v1/discussion-batches", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r)
			if e != nil {
				productError(w, r, e)
				return
			}
			v, e := o.Repository.Batches(r.Context(), productSession(r), q)
			productResult(w, r, 200, v, e)
		})
		base := "/v1/batches/{batch_id}/questions"
		r.Get(base, func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r)
			if e != nil {
				productError(w, r, e)
				return
			}
			v, e := o.Repository.Questions(r.Context(), productSession(r), chi.URLParam(r, "batch_id"), q)
			productResult(w, r, 200, v, e)
		})
		r.Get(base+"/{id}", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Repository.Question(r.Context(), productSession(r), chi.URLParam(r, "batch_id"), chi.URLParam(r, "id"))
			productResult(w, r, 200, v, e)
		})
		r.Get(base+"/{id}/replies", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r)
			if e != nil {
				productError(w, r, e)
				return
			}
			v, e := o.Repository.Replies(r.Context(), productSession(r), chi.URLParam(r, "batch_id"), chi.URLParam(r, "id"), q)
			productResult(w, r, 200, v, e)
		})
		r.Get(base+"/{id}/history", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r)
			if e != nil {
				productError(w, r, e)
				return
			}
			v, e := o.Repository.History(r.Context(), productSession(r), chi.URLParam(r, "batch_id"), chi.URLParam(r, "id"), q)
			productResult(w, r, 200, v, e)
		})
		r.Group(func(writes chi.Router) {
			writes.Use(productMutation(account))
			writes.Post(base, o.discussionChange("ask"))
			writes.Patch(base+"/{id}", o.discussionChange("edit"))
			writes.Post(base+"/{id}/replies", o.discussionChange("reply"))
			writes.Patch(base+"/{id}/replies/{reply_id}", o.discussionChange("edit_reply"))
			writes.Post(base+"/{id}/moderation", o.discussionChange("moderate"))
		})
	})
}
func (o *DiscussionOptions) discussionChange(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := liveKey(w, r)
		if !ok {
			return
		}
		c := discussions.Change{Kind: kind, Key: key, BatchID: chi.URLParam(r, "batch_id"), QuestionID: chi.URLParam(r, "id"), ReplyID: chi.URLParam(r, "reply_id")}
		switch kind {
		case "ask":
			var in struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.Title, c.Body = in.Title, in.Body
		case "edit":
			var in struct {
				ExpectedRevision uint64 `json:"expected_revision"`
				Title            string `json:"title"`
				Body             string `json:"body"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.ExpectedRevision, c.Title, c.Body = in.ExpectedRevision, in.Title, in.Body
		case "reply", "edit_reply":
			var in struct {
				ExpectedRevision uint64 `json:"expected_revision"`
				Body             string `json:"body"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.ExpectedRevision, c.Body = in.ExpectedRevision, in.Body
		case "moderate":
			var in struct {
				ExpectedRevision uint64 `json:"expected_revision"`
				Hidden           bool   `json:"hidden"`
				Reason           string `json:"reason"`
				ReplyID          string `json:"reply_id"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.ExpectedRevision, c.Hidden, c.Reason, c.ReplyID = in.ExpectedRevision, in.Hidden, in.Reason, in.ReplyID
		}
		if err := c.Validate(); err != nil {
			productError(w, r, err)
			return
		}
		v, e := o.Repository.Change(r.Context(), productSession(r), c)
		status := 200
		if kind == "ask" || kind == "reply" {
			status = 201
		}
		productResult(w, r, status, v, e)
	}
}
