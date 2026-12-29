package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	browser []byte
	attempt assessments.Attempt
}

func (f *assessmentHTTPFixture) AllowAssessmentRequest(context.Context, string, string) error {
	return nil
}
func (f *assessmentHTTPFixture) Start(_ context.Context, b []byte, id string, in assessments.Start) (assessments.Attempt, error) {
	f.calls++
	f.browser = b
	f.attempt.ID = id
	f.attempt.Name = in.Name
	return f.attempt, nil
}
func TestAssessmentGuestBoundary(t *testing.T) {
	for _, tt := range []struct {
		name, origin, extra string
		secure              bool
		status              int
	}{{"local", "http://localhost:3000", "", false, 200}, {"secure", "http://localhost:3000", "", true, 200}, {"no origin", "", "", false, 403}, {"wrong origin", "https://external.test", "", false, 403}, {"client score", "http://localhost:3000", `,"score":100`, false, 422}, {"client account", "http://localhost:3000", `,"account_id":"x"`, false, 422}} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &assessmentHTTPFixture{}
			router := New(Options{Origins: []string{"http://localhost:3000"}, Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo, Secure: tt.secure}})
			r := httptest.NewRequest("POST", "/v1/assessment-attempts", strings.NewReader(`{"offer_id":"`+uuid.NewString()+`","name":"Practice learner"`+tt.extra+`}`))
			r.Header.Set("Origin", tt.origin)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", uuid.NewString())
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != tt.status {
				t.Fatal(w.Code, w.Body.String())
			}
			if tt.status != 200 {
				if repo.calls != 0 {
					t.Fatal("denial reached store")
				}
				return
			}
			c := w.Result().Cookies()
			if len(c) != 1 || !c[0].HttpOnly || c[0].Secure != tt.secure || c[0].Name != "lb_assessment" {
				t.Fatal("cookie contract")
			}
			raw, e := base64.RawURLEncoding.DecodeString(c[0].Value)
			if e != nil || len(raw) != 32 {
				t.Fatal("opaque cookie")
			}
			h := sha256.Sum256([]byte(c[0].Value))
			if string(repo.browser) != string(h[:]) || strings.Contains(w.Body.String(), c[0].Value) {
				t.Fatal("cookie exposure")
			}
			if tt.secure && c[0].SameSite != http.SameSiteNoneMode {
				t.Fatal("cross-site secure cookie")
			}
		})
	}
}
func TestAssessmentUnavailableAndCookieIsolation(t *testing.T) {
	for _, path := range []string{"/v1/assessment-offers", "/v1/assessment-attempts/" + uuid.NewString(), "/v1/me/assessment-certificates"} {
		w := httptest.NewRecorder()
		New(Options{}).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 503 {
			t.Fatal(path, w.Code)
		}
	}
	repo := &assessmentHTTPFixture{}
	r := New(Options{Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo}})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/assessment-attempts/"+uuid.NewString(), nil))
	if w.Code != 404 || repo.calls != 0 {
		t.Fatal("missing cookie read", w.Code)
	}
}

func TestAssessmentCheckoutRejectsClientAuthority(t *testing.T) {
	repo := &assessmentHTTPFixture{}
	account := &IdentityOptions{Service: &authFixture{session: identity.Session{CSRFToken: "csrf"}}, Accounts: &accountsFixture{account: models.Account{Role: "student", EmailVerified: true}}, FrontendOrigin: "http://localhost:3000"}
	account.SetReady(true)
	router := New(Options{Origins: []string{"http://localhost:3000"}, Identity: account, Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo, Service: assessments.NewService(repo, nil), PaymentsEnabled: true}})
	for _, field := range []string{`"total_paise":1`, `"passed":true`, `"account_id":"foreign"`, `"items":[]`} {
		r := httptest.NewRequest("POST", "/v1/assessment-orders", strings.NewReader(`{"choice_id":"`+uuid.NewString()+`","attempt_id":"`+uuid.NewString()+`","accept_terms":true,`+field+`}`))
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
