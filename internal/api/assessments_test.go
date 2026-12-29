package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

type assessmentHTTPFixture struct {
	assessments.Repository
	calls   int
	session identity.Session
	attempt assessments.Attempt
}

func (f *assessmentHTTPFixture) AllowAssessmentRequest(context.Context, string, string) error {
	return nil
}
func (f *assessmentHTTPFixture) Start(_ context.Context, session identity.Session, id string, in assessments.Start) (assessments.Attempt, error) {
	f.calls++
	f.session = session
	f.attempt.ID = id
	f.attempt.Name = in.Name
	return f.attempt, nil
}
func assessmentTestAccount() *IdentityOptions {
	account := &IdentityOptions{Service: &authFixture{session: identity.Session{Account: identity.Account{ID: "account-fixture"}, CSRFToken: "csrf"}}, Accounts: &accountsFixture{account: models.Account{ID: "account-fixture", Role: "student", EmailVerified: true}}, FrontendOrigin: "http://localhost:3000"}
	account.SetReady(true)
	return account
}
func TestAssessmentAuthenticatedBoundary(t *testing.T) {
	for _, tt := range []struct {
		name, origin, csrf, extra string
		status                    int
	}{
		{"allowed", "http://localhost:3000", "csrf", "", 200},
		{"no origin", "", "csrf", "", 403},
		{"wrong origin", "https://external.test", "csrf", "", 403},
		{"no csrf", "http://localhost:3000", "", "", 403},
		{"client score", "http://localhost:3000", "csrf", `,"score":100`, 422},
		{"client account", "http://localhost:3000", "csrf", `,"account_id":"x"`, 422},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &assessmentHTTPFixture{}
			router := New(Options{Origins: []string{"http://localhost:3000"}, Identity: assessmentTestAccount(), Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo}})
			r := httptest.NewRequest("POST", "/v1/assessment-attempts", strings.NewReader(`{"offer_id":"`+uuid.NewString()+`","name":"Practice learner"`+tt.extra+`}`))
			r.Header.Set("Origin", tt.origin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-CSRF-Token", tt.csrf)
			r.Header.Set("Idempotency-Key", uuid.NewString())
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "fixture"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != tt.status {
				t.Fatal(w.Code, w.Body.String())
			}
			if tt.status != 200 && repo.calls != 0 {
				t.Fatal("denial reached store")
			}
			if tt.status == 200 && repo.session.Account.ID != "account-fixture" {
				t.Fatal("missing current account")
			}
			for _, c := range w.Result().Cookies() {
				if c.Name == "lb_assessment" {
					t.Fatal("guest capability issued")
				}
			}
		})
	}
}
func TestAssessmentGuestCannotReachPrivateRoutes(t *testing.T) {
	repo := &assessmentHTTPFixture{}
	account := assessmentTestAccount()
	account.Service = &authFixture{err: identity.ErrUnauthenticated}
	router := New(Options{Identity: account, Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo}})
	for _, route := range []struct{ method, path string }{
		{"POST", "/v1/assessment-attempts"}, {"GET", "/v1/assessment-attempts/" + uuid.NewString()},
		{"PUT", "/v1/assessment-attempts/" + uuid.NewString() + "/answers"}, {"POST", "/v1/assessment-attempts/" + uuid.NewString() + "/submit"},
		{"GET", "/v1/me/assessment-orders"}, {"GET", "/v1/me/assessment-entitlements"},
		{"GET", "/v1/me/assessment-offers/" + uuid.NewString()},
		{"GET", "/v1/assessment-certificates/" + uuid.NewString() + "/download"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(route.method, route.path, nil))
		if w.Code != 401 {
			t.Fatal(route.path, w.Code, w.Body.String())
		}
	}
	if repo.calls != 0 {
		t.Fatal("guest reached repository")
	}
}
func TestAssessmentUnavailable(t *testing.T) {
	for _, path := range []string{"/v1/assessment-offers", "/v1/assessment-attempts/" + uuid.NewString(), "/v1/me/assessment-certificates"} {
		w := httptest.NewRecorder()
		New(Options{}).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 503 {
			t.Fatal(path, w.Code)
		}
	}

}

func TestAssessmentCheckoutRejectsClientAuthority(t *testing.T) {
	repo := &assessmentHTTPFixture{}
	account := &IdentityOptions{Service: &authFixture{session: identity.Session{CSRFToken: "csrf"}}, Accounts: &accountsFixture{account: models.Account{Role: "student", EmailVerified: true}}, FrontendOrigin: "http://localhost:3000"}
	account.SetReady(true)
	router := New(Options{Origins: []string{"http://localhost:3000"}, Identity: account, Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo, Service: assessments.NewService(repo, nil), PaymentsEnabled: true}})
	for _, field := range []string{`"attempt_id":"legacy"`, `"total_paise":1`, `"passed":true`, `"account_id":"foreign"`, `"items":[]`} {
		r := httptest.NewRequest("POST", "/v1/assessment-orders", strings.NewReader(`{"choice_id":"`+uuid.NewString()+`","accept_terms":true,`+field+`}`))
		r.Header.Set("Origin", "http://localhost:3000")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", uuid.NewString())
		r.Header.Set("X-CSRF-Token", "csrf")
		r.AddCookie(&http.Cookie{Name: "lb_session", Value: "fixture"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != 422 {
			t.Fatal("client authority", field, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("POST", "/v1/assessment-orders", strings.NewReader(`{}`))
	r.Header.Set("Origin", "http://localhost:3000")
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: "lb_session", Value: "fixture"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("missing CSRF", w.Code, w.Body.String())
	}
}
