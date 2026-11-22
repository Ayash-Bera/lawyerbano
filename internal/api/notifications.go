package api

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/go-chi/chi/v5"
)

type NotificationOptions struct{ Repository notifications.Repository }

func notificationResult(w http.ResponseWriter, r *http.Request, status int, data any, err error) {
	if errors.Is(err, notifications.ErrRateLimited) {
		w.Header().Set("Retry-After", "60")
		failure(w, r, 429, "rate_limited", "Please wait before trying again.", nil)
		return
	}
	productResult(w, r, status, data, err)
}

func notificationBody(w http.ResponseWriter, r *http.Request, out any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
	if err != nil {
		failure(w, r, 413, "body_too_large", "Request exceeds 8 KiB.", nil)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return decodeLiveBody(w, r, out)
}
func notificationQuery(r *http.Request) (notifications.Query, error) {
	q := notifications.Query{Limit: 20}
	for key, values := range r.URL.Query() {
		if (key != "limit" && key != "cursor") || len(values) != 1 {
			return q, notifications.ErrValidation
		}
	}
	if value := r.URL.Query().Get("limit"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil {
			return q, notifications.ErrValidation
		}
		q.Limit = n
	}
	q.After = r.URL.Query().Get("cursor")
	return q, q.Validate()
}
func MountNotifications(router chi.Router, account *IdentityOptions, o *NotificationOptions) {
	if o == nil {
		o = &NotificationOptions{}
	}
	router.Group(func(r chi.Router) {
		r.Use(productAuth(account, o.Repository), purchaseBudget)
		r.Get("/v1/notifications", func(w http.ResponseWriter, r *http.Request) {
			q, err := notificationQuery(r)
			if err != nil {
				productError(w, r, err)
				return
			}
			v, err := o.Repository.List(r.Context(), productSession(r), q)
			notificationResult(w, r, 200, v, err)
		})
		r.Get("/v1/notifications/preferences", func(w http.ResponseWriter, r *http.Request) {
			if len(r.URL.Query()) != 0 {
				productError(w, r, notifications.ErrValidation)
				return
			}
			v, err := o.Repository.Preferences(r.Context(), productSession(r))
			notificationResult(w, r, 200, v, err)
		})
		r.Get("/v1/notifications/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			if !discussions.ValidID(id) || len(r.URL.Query()) != 0 {
				productError(w, r, notifications.ErrValidation)
				return
			}
			v, err := o.Repository.Get(r.Context(), productSession(r), id)
			notificationResult(w, r, 200, v, err)
		})
		r.Group(func(writes chi.Router) {
			writes.Use(productMutation(account))
			writes.Put("/v1/notifications/preferences", func(w http.ResponseWriter, r *http.Request) {
				key, ok := liveKey(w, r)
				if !ok {
					return
				}
				var body struct {
					PromotionsInApp  bool   `json:"promotions_in_app"`
					ExpectedRevision uint64 `json:"expected_revision"`
				}
				if !notificationBody(w, r, &body) {
					return
				}
				c := notifications.PreferenceChange{Key: key, PromotionsInApp: body.PromotionsInApp, ExpectedRevision: body.ExpectedRevision}
				if err := c.Validate(); err != nil || len(r.URL.Query()) != 0 {
					productError(w, r, notifications.ErrValidation)
					return
				}
				v, err := o.Repository.ChangePreferences(r.Context(), productSession(r), c)
				notificationResult(w, r, 200, v, err)
			})
			writes.Post("/v1/notifications/{id}/read", func(w http.ResponseWriter, r *http.Request) {
				key, ok := liveKey(w, r)
				if !ok {
					return
				}
				id := chi.URLParam(r, "id")
				if !discussions.ValidID(id) || len(r.URL.Query()) != 0 {
					productError(w, r, notifications.ErrValidation)
					return
				}
				var body struct{}
				if !notificationBody(w, r, &body) {
					return
				}
				v, err := o.Repository.MarkRead(r.Context(), productSession(r), id, key)
				notificationResult(w, r, 200, v, err)
			})
		})
	})
}
