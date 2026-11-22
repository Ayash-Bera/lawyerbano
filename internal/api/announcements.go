package api

import (
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/go-chi/chi/v5"
)

type AnnouncementOptions struct{ Repository announcements.Repository }

func MountAnnouncements(router chi.Router, account *IdentityOptions, o *AnnouncementOptions) {
	if o == nil {
		o = &AnnouncementOptions{}
	}
	router.Group(func(r chi.Router) {
		r.Use(productAuth(account, o.Repository), purchaseBudget)
		r.Get("/v1/staff/announcement-scopes", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r, "kind")
			kind := r.URL.Query().Get("kind")
			if e != nil || q.Hidden || (kind != "platform" && kind != "course" && kind != "batch") || (kind == "platform" && q.After != "") {
				productError(w, r, announcements.ErrValidation)
				return
			}
			v, e := o.Repository.Scopes(r.Context(), productSession(r), kind, q)
			productResult(w, r, 200, v, e)
		})
		r.Get("/v1/announcements", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r)
			if e != nil {
				productError(w, r, e)
				return
			}
			v, e := o.Repository.Notices(r.Context(), productSession(r), q)
			productResult(w, r, 200, v, e)
		})
		r.Get("/v1/announcements/{event_id}", func(w http.ResponseWriter, r *http.Request) {
			v, e := o.Repository.Notice(r.Context(), productSession(r), chi.URLParam(r, "event_id"))
			productResult(w, r, 200, v, e)
		})
		r.Get("/v1/staff/announcements", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r, "scope_kind", "scope_id")
			scope := announcements.Scope{Kind: r.URL.Query().Get("scope_kind"), ID: r.URL.Query().Get("scope_id")}
			if e != nil || scope.Validate() != nil {
				productError(w, r, announcements.ErrValidation)
				return
			}
			v, e := o.Repository.List(r.Context(), productSession(r), scope, q)
			productResult(w, r, 200, v, e)
		})
		r.Get("/v1/staff/announcements/{id}/history", func(w http.ResponseWriter, r *http.Request) {
			q, e := productQuery(r)
			if e != nil {
				productError(w, r, e)
				return
			}
			v, e := o.Repository.History(r.Context(), productSession(r), chi.URLParam(r, "id"), q)
			productResult(w, r, 200, v, e)
		})
		r.Group(func(writes chi.Router) {
			writes.Use(productMutation(account))
			writes.Post("/v1/staff/announcements", o.announcementChange("create"))
			writes.Patch("/v1/staff/announcements/{id}", o.announcementChange("edit"))
			writes.Post("/v1/staff/announcements/{id}/publish", o.announcementChange("publish"))
		})
	})
}
func (o *AnnouncementOptions) announcementChange(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := liveKey(w, r)
		if !ok {
			return
		}
		c := announcements.Change{Kind: kind, Key: key, ID: chi.URLParam(r, "id")}
		if kind == "publish" {
			var in struct {
				Category         string `json:"category"`
				ScopeKind        string `json:"scope_kind"`
				ScopeID          string `json:"scope_id"`
				ExpectedRevision uint64 `json:"expected_revision"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.Scope = announcements.Scope{Kind: in.ScopeKind, ID: in.ScopeID}
			c.ExpectedRevision = in.ExpectedRevision
			c.Category = in.Category
		} else {
			var in struct {
				ScopeKind        string `json:"scope_kind"`
				ScopeID          string `json:"scope_id"`
				ExpectedRevision uint64 `json:"expected_revision"`
				Title            string `json:"title"`
				Body             string `json:"body"`
			}
			if !decodeLiveBody(w, r, &in) {
				return
			}
			c.Scope = announcements.Scope{Kind: in.ScopeKind, ID: in.ScopeID}
			c.ExpectedRevision, c.Title, c.Body = in.ExpectedRevision, in.Title, in.Body
		}
		if err := c.Validate(); err != nil {
			productError(w, r, err)
			return
		}
		v, e := o.Repository.Change(r.Context(), productSession(r), c)
		status := 200
		if kind == "create" {
			status = 201
		}
		productResult(w, r, status, v, e)
	}
}
