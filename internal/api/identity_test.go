package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
)

type authFixture struct {
	AuthService
	session identity.Session
	err     error
	calls   int
}

func (a *authFixture) Authenticate(context.Context, string) (identity.Authentication, error) {
	a.calls++
	return identity.Authentication{Session: a.session}, a.err
}
func (a *authFixture) Refresh(context.Context, string, identity.Proof) (identity.LoginResult, error) {
	return identity.LoginResult{Session: a.session}, a.err
}

type accountsFixture struct {
	AccountRepository
	historyErr error
	account    models.Account
	calls      int
}

func (a *accountsFixture) CheckHistory(context.Context) error { return a.historyErr }
func (a *accountsFixture) AccountView(context.Context, identity.Session) (models.Account, []models.Permission, error) {
	a.calls++
	return a.account, []models.Permission{}, nil
}
func TestIdentityRouteRecoveryAndRoleBoundaries(t *testing.T) {
	now := time.Now()
	auth := &authFixture{session: identity.Session{ID: "session", Account: identity.Account{ID: "account"}, CSRFToken: "csrf", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}}
	accounts := &accountsFixture{historyErr: identity.ErrRecoveryUnavailable, account: models.Account{ID: "account", Role: "student", EmailVerified: true, ProfileComplete: true}}
	router := New(Options{Origins: []string{"http://127.0.0.1:3104"}, Identity: &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: "http://127.0.0.1:3104"}})
	request := func(method, path, csrf string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(`{}`))
		r.Header.Set("Origin", "http://127.0.0.1:3104")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only-cookie"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/v1/me", ""); w.Code != 503 || accounts.calls != 0 {
		t.Fatalf("recovery barrier bypass: %d", w.Code)
	}
	accounts.historyErr = nil
	if w := request("GET", "/v1/me", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"csrf_token":"csrf"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("me contract: %d %s", w.Code, w.Body.String())
	}
	if w := request("GET", "/v1/staff/students", ""); w.Code != 403 {
		t.Fatalf("student staff access: %d", w.Code)
	}
	if w := request("PATCH", "/v1/me/profile", "wrong"); w.Code != 403 {
		t.Fatalf("CSRF: %d", w.Code)
	}
	if w := request("POST", "/auth/refresh", "csrf"); w.Code != 200 || len(w.Result().Cookies()) != 0 {
		t.Fatalf("no-op refresh overwrites cookie: %d", w.Code)
	}
	auth.err = identity.ErrSessionStale
	if w := request("POST", "/auth/refresh", "csrf"); w.Code != 401 || len(w.Result().Cookies()) != 0 {
		t.Fatalf("loser changed cookie: %d", w.Code)
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{errors.Join(identity.ErrReauthenticationRequired, identity.ErrProviderUnavailable), 401, "reauthentication_required"},
		{errors.Join(identity.ErrSessionStale, identity.ErrReauthenticationRequired), 401, "session_stale"},
		{identity.ErrProviderUnavailable, 503, "identity_unavailable"},
	} {
		auth.err = tc.err
		w := request("POST", "/auth/refresh", "csrf")
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) || len(w.Result().Cookies()) != 0 {
			t.Fatalf("refresh recovery boundary: %d %s", w.Code, w.Body.String())
		}
	}
}
