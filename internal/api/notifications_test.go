package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/go-chi/chi/v5"
)

type notificationHTTPRepo struct{ notifications.Repository }

func (*notificationHTTPRepo) ChangePreferences(_ context.Context, _ identity.Session, c notifications.PreferenceChange) (notifications.Preferences, error) {
	return notifications.Preferences{Revision: 2, PromotionsInApp: c.PromotionsInApp}, nil
}
func (*notificationHTTPRepo) Preferences(context.Context, identity.Session) (notifications.Preferences, error) {
	return notifications.Preferences{Revision: 1}, nil
}
func (*notificationHTTPRepo) List(context.Context, identity.Session, notifications.Query) (notifications.Page, error) {
	return notifications.Page{Items: []notifications.Item{}}, nil
}

func TestNotificationsMountedValidationAndMiddleware(t *testing.T) {
	f := newFinanceHTTPFixture()
	r := chi.NewRouter()
	r.Use(requestID)
	MountNotifications(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &NotificationOptions{Repository: &notificationHTTPRepo{}})
	for _, tc := range []struct {
		name, method, path, body, csrf, cookie string
		want                                   int
	}{
		{"default", "GET", "/v1/notifications", "", "", "test-only", 200},
		{"preferences", "GET", "/v1/notifications/preferences", "", "", "test-only", 200},
		{"oversized page", "GET", "/v1/notifications?limit=51", "", "", "test-only", 422},
		{"foreign account", "GET", "/v1/notifications?account_id=" + financeTestID, "", "", "test-only", 422},
		{"duplicate cursor", "GET", "/v1/notifications?cursor=a&cursor=b", "", "", "test-only", 422},
		{"change", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":true,"expected_revision":1}`, "csrf", "test-only", 200},
		{"missing csrf", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":true,"expected_revision":1}`, "", "test-only", 403},
		{"missing cookie", "GET", "/v1/notifications", "", "", "", 401},
		{"unknown body", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":true,"expected_revision":1,"account_id":"x"}`, "csrf", "test-only", 422},
		{"duplicate field", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":true,"promotions_in_app":false,"expected_revision":1}`, "csrf", "test-only", 422},
		{"missing choice", "PUT", "/v1/notifications/preferences", `{"expected_revision":1}`, "csrf", "test-only", 422},
		{"null choice", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":null,"expected_revision":1}`, "csrf", "test-only", 422},
		{"stale zero", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":true,"expected_revision":0}`, "csrf", "test-only", 422},
		{"8KiB boundary", "PUT", "/v1/notifications/preferences", strings.Repeat(" ", 8192) + `{}`, "csrf", "test-only", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Origin", financeTestOrigin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", tc.csrf)
			req.Header.Set("Idempotency-Key", financeTestKey)
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "lb_session", Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("private response cacheable")
			}
		})
	}
}
func TestNotificationsMissingDependenciesUnavailable(t *testing.T) {
	r := chi.NewRouter()
	MountNotifications(r, nil, nil)
	for _, path := range []string{"/v1/notifications", "/v1/notifications/preferences", "/v1/notifications/" + financeTestID} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 503 {
			t.Fatal(path, w.Code)
		}
	}
}

func TestNotificationsRateLimitResponse(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/v1/notifications", nil)
	notificationResult(w, r, 200, nil, notifications.ErrRateLimited)
	if w.Code != 429 || w.Header().Get("Retry-After") != "60" {
		t.Fatal(w.Code, w.Header())
	}
}
