package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
)

type notificationCORSRepository struct {
	notificationHTTPRepo
	calls   int
	session identity.Session
	change  notifications.PreferenceChange
}

func (r *notificationCORSRepository) ChangePreferences(ctx context.Context, session identity.Session, change notifications.PreferenceChange) (notifications.Preferences, error) {
	r.calls++
	r.session, r.change = session, change
	return r.notificationHTTPRepo.ChangePreferences(ctx, session, change)
}

func TestNotificationPreferencesCORSPreflight(t *testing.T) {
	repo := &notificationCORSRepository{}
	f := newFinanceHTTPFixture()
	h := New(Options{Origins: []string{financeTestOrigin}, Identity: &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, Notifications: &NotificationOptions{Repository: repo}})
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		t.Run(method, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodOptions, "/v1/notifications/preferences", nil)
			r.Header.Set("Origin", financeTestOrigin)
			r.Header.Set("Access-Control-Request-Method", method)
			r.Header.Set("Access-Control-Request-Headers", "content-type,x-csrf-token,idempotency-key")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusNoContent || w.Body.Len() != 0 || w.Header().Get("Access-Control-Allow-Origin") != financeTestOrigin || w.Header().Get("Access-Control-Allow-Credentials") != "true" || !contains(w.Header().Values("Vary"), "Origin") {
				t.Fatalf("credentialed preflight refused: status=%d headers=%v", w.Code, w.Header())
			}
			methods := strings.Split(w.Header().Get("Access-Control-Allow-Methods"), ", ")
			if !contains(methods, method) {
				t.Fatalf("preflight does not authorize %s within the closed method set: %q", method, methods)
			}
			for _, advertised := range methods {
				if !contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}, advertised) {
					t.Fatalf("unexpected advertised method: %q", advertised)
				}
			}
			if w.Header().Get("Access-Control-Allow-Headers") != "Content-Type, X-CSRF-Token, Idempotency-Key, X-Command-Generation, Authorization" || repo.calls != 0 {
				t.Fatal("preflight widened headers or invoked a mutation")
			}
		})
	}
	for _, origin := range []string{"", "https://foreign.example"} {
		t.Run("refused_origin_"+origin, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodOptions, "/v1/notifications/preferences", nil)
			r.Header.Set("Origin", origin)
			r.Header.Set("Access-Control-Request-Method", http.MethodPut)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Access-Control-Allow-Credentials") != "" || w.Header().Get("Access-Control-Allow-Methods") != "" || repo.calls != 0 {
				t.Fatal("untrusted preflight granted authority", w.Code)
			}
		})
	}
}

func TestNotificationPreferencesCORSMountedWrite(t *testing.T) {
	for _, tc := range []struct {
		name, origin, cookie, csrf string
		status                     int
	}{
		{"current", financeTestOrigin, "test-only", "csrf", http.StatusOK},
		{"missing_csrf", financeTestOrigin, "test-only", "", http.StatusForbidden},
		{"missing_cookie", financeTestOrigin, "", "csrf", http.StatusUnauthorized},
		{"foreign_origin", "https://foreign.example", "test-only", "csrf", http.StatusForbidden},
		{"missing_origin", "", "test-only", "csrf", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &notificationCORSRepository{}
			f := newFinanceHTTPFixture()
			h := New(Options{Origins: []string{financeTestOrigin}, Identity: &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, Notifications: &NotificationOptions{Repository: repo}})
			r := httptest.NewRequest(http.MethodPut, "/v1/notifications/preferences", strings.NewReader(`{"promotions_in_app":true,"expected_revision":1}`))
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-CSRF-Token", tc.csrf)
			r.Header.Set("Idempotency-Key", financeTestKey)
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: "lb_session", Value: tc.cookie})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || len(w.Result().Cookies()) != 0 {
				t.Fatalf("mounted PUT: status=%d expected=%d", w.Code, tc.status)
			}
			if tc.status != http.StatusOK {
				if repo.calls != 0 {
					t.Fatal("refused request reached preferences repository")
				}
				return
			}
			var body struct{ Data notifications.Preferences }
			if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Data.Revision != 2 || !body.Data.PromotionsInApp || repo.calls != 1 || repo.session.ID != "current-session" || repo.change != (notifications.PreferenceChange{Key: financeTestKey, PromotionsInApp: true, ExpectedRevision: 1}) {
				t.Fatal("mounted write changed original caller, command or response")
			}
			if w.Header().Get("Access-Control-Allow-Origin") != financeTestOrigin || w.Header().Get("Access-Control-Allow-Credentials") != "true" || w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("mounted response lost credentialed private boundary")
			}
		})
	}
}
