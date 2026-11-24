package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func TestManagedSecurityMountedEntry(t *testing.T) {
	for _, mode := range []string{"absent", "cookie", "bearer"} {
		t.Run(mode, func(t *testing.T) {
			o, repo, _, _ := securityEntryFixture(t)
			router := New(Options{Identity: o})
			r := securityEntryRequest()
			if mode == "cookie" {
				r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			} else if mode == "bearer" {
				r.Header.Set("Authorization", "Bearer original-token")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != http.StatusSeeOther || w.Header().Get("Cache-Control") != "no-store" || len(repo.transactions) != 1 {
				t.Fatalf("mounted entry status=%d transactions=%d", w.Code, len(repo.transactions))
			}
			tx := repo.transactions[0]
			if tx.ReturnPath != "/account/security" || (tx.Reauthentication == nil) != (mode == "absent") {
				t.Fatal("mounted entry changed its fixed return or credential binding")
			}
			if tx.Reauthentication != nil && *tx.Reauthentication != (identity.ReauthenticationBinding{SessionID: repo.session.ID, Generation: repo.session.Generation, Key: repo.session.Key}) {
				t.Fatal("mounted entry lost the original session")
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != "lb_login" || !cookies[0].HttpOnly || !cookies[0].Secure {
				t.Fatal("mounted entry changed the session cookie")
			}
		})
	}
}

func TestManagedSecurityMountedRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, method, target, cookie string
		status                       int
	}{
		{"invalid credential", "GET", "/auth/security", "lb_session=invalid", 401},
		{"hidden duplicate", "GET", "/auth/security", "lb_session=original-token; lb_session=\"unterminated", 401},
		{"query identity", "GET", "/auth/security?subject=other", "", 400},
		{"empty query", "GET", "/auth/security?", "", 400},
		{"mutation", "POST", "/auth/security", "", 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, repo, _, _ := securityEntryFixture(t)
			r := httptest.NewRequest(tc.method, tc.target, nil)
			if tc.cookie != "" {
				r.Header.Set("Cookie", tc.cookie)
			}
			w := httptest.NewRecorder()
			New(Options{Identity: o}).ServeHTTP(w, r)
			assertSecurityRefusal(t, w, tc.status)
			if len(repo.transactions) != 0 {
				t.Fatal("refused mounted request stored a transaction")
			}
		})
	}
	for _, mode := range []string{"absent identity", "missing service", "unsupported service", "missing accounts", "held history"} {
		t.Run(mode, func(t *testing.T) {
			o, repo, _, accounts := securityEntryFixture(t)
			switch mode {
			case "absent identity":
				o = nil
			case "missing service":
				o.Service = nil
			case "unsupported service":
				o.Service = &authFixture{}
			case "missing accounts":
				o.Accounts = nil
			case "held history":
				accounts.failAt = 1
			}
			w := httptest.NewRecorder()
			New(Options{Identity: o}).ServeHTTP(w, securityEntryRequest())
			assertSecurityRefusal(t, w, http.StatusServiceUnavailable)
			if len(repo.transactions) != 0 {
				t.Fatal("unavailable mounted entry stored a transaction")
			}
		})
	}
}

type mountedSecurityProvider struct {
	*securityEntryProvider
	callbackKey identity.Key
	exchanges   int
}

func (p *mountedSecurityProvider) ValidateAccess(ctx context.Context, raw string) (identity.AccessClaims, error) {
	if raw == "replacement-token" {
		p.validated = append(p.validated, raw)
		return p.claims, nil
	}
	return p.securityEntryProvider.ValidateAccess(ctx, raw)
}

func (p *mountedSecurityProvider) Exchange(_ context.Context, code, verifier, nonce string) (identity.Tokens, error) {
	p.exchanges++
	if code != "local-code" || verifier != p.authorization.Verifier || nonce != p.authorization.Nonce {
		return identity.Tokens{}, identity.ErrTransaction
	}
	claims := p.claims
	claims.Key = p.callbackKey
	return identity.Tokens{AccessToken: "replacement-token", RefreshToken: "replacement-refresh", Claims: claims,
		Profile: identity.Profile{Key: p.callbackKey, Email: "learner@example.test", EmailVerified: true}}, nil
}

type mountedSecurityRepository struct {
	*securityEntryRepository
	consumed, created int
}

func (s *mountedSecurityRepository) TakeTransaction(_ context.Context, state, browser identity.Digest, now time.Time) (identity.Transaction, error) {
	s.consumed++
	transactions := s.transactions
	s.transactions = nil
	if len(transactions) != 1 {
		return identity.Transaction{}, identity.ErrTransaction
	}
	tx := transactions[0]
	if tx.StateHash != state || tx.BrowserHash != browser || !now.Before(tx.ExpiresAt) {
		return identity.Transaction{}, identity.ErrTransaction
	}
	return tx, nil
}

func (s *mountedSecurityRepository) CreateSession(_ context.Context, in identity.LoginSession) (identity.Session, error) {
	want := identity.ReauthenticationBinding{SessionID: s.session.ID, Generation: s.session.Generation, Key: s.session.Key}
	if in.Reauthentication == nil || *in.Reauthentication != want || s.session.Revoked {
		return identity.Session{}, identity.ErrSessionStale
	}
	s.created++
	saved := in.Session
	saved.Account = s.session.Account
	s.session = saved
	return saved, nil
}

func TestManagedSecurityMountedCallback(t *testing.T) {
	for _, mode := range []string{"success", "missing browser", "duplicate browser", "changed subject", "changed issuer", "changed generation", "revoked original"} {
		t.Run(mode, func(t *testing.T) {
			o, original, provider, _ := securityEntryFixture(t)
			repo := &mountedSecurityRepository{securityEntryRepository: original}
			managed := &mountedSecurityProvider{securityEntryProvider: provider, callbackKey: original.session.Key}
			cipher, err := identity.NewTokenCipher(make([]byte, 32))
			if err != nil {
				t.Fatal(err)
			}
			o.Service, err = identity.NewService(identity.Config{Issuer: original.session.Key.Issuer, AllowedOrigin: o.FrontendOrigin}, managed, repo, cipher)
			if err != nil {
				t.Fatal(err)
			}
			router := New(Options{Identity: o})
			entry := notificationLoginRequest(router, "/auth/security", &http.Cookie{Name: "lb_session", Value: "original-token"})
			if entry.Code != http.StatusSeeOther || len(entry.Result().Cookies()) != 1 || len(repo.transactions) != 1 {
				t.Fatalf("entry status=%d", entry.Code)
			}
			browser := entry.Result().Cookies()[0]
			cookies := []*http.Cookie{{Name: "lb_session", Value: "original-token"}, browser}
			switch mode {
			case "missing browser":
				cookies = cookies[:1]
			case "duplicate browser":
				cookies = append(cookies, browser)
			case "changed subject":
				managed.callbackKey.Subject = "other"
			case "changed issuer":
				managed.callbackKey.Issuer = "https://other.example/"
			case "changed generation":
				original.session.Generation++
			case "revoked original":
				original.session.Revoked = true
			}
			path := "/auth/callback?" + url.Values{"state": {managed.authorization.State}, "code": {"local-code"}}.Encode()
			callback := notificationLoginRequest(router, path, cookies...)
			if callback.Code != http.StatusSeeOther || repo.consumed != 1 || len(repo.transactions) != 0 {
				t.Fatal("callback did not consume its original transaction")
			}
			var cleared, replacement int
			for _, cookie := range callback.Result().Cookies() {
				switch cookie.Name {
				case "lb_login":
					if cookie.MaxAge >= 0 || cookie.Value != "" {
						t.Fatal("callback retained the login cookie")
					}
					cleared++
				case "lb_session":
					if cookie.Value == "" || cookie.MaxAge < 0 {
						t.Fatal("callback cleared the prior session")
					}
					replacement++
				default:
					t.Fatal("callback set an unexpected cookie")
				}
			}
			if cleared != 1 {
				t.Fatal("callback did not clear exactly one transaction cookie")
			}
			if mode == "success" {
				if replacement != 1 || repo.created != 1 || callback.Header().Get("Location") != o.FrontendOrigin+"/account/security" {
					t.Fatal("successful callback lost the fixed return or replacement session")
				}
			} else if replacement != 0 || repo.created != 0 || !strings.HasPrefix(callback.Header().Get("Location"), o.FrontendOrigin+"/login?error=") {
				t.Fatal("refused callback changed the prior session cookie")
			}
			before := managed.exchanges
			replay := notificationLoginRequest(router, path, cookies...)
			if replay.Code != http.StatusSeeOther || managed.exchanges != before || repo.created != replacement || len(replay.Result().Cookies()) != 1 || replay.Result().Cookies()[0].Name != "lb_login" {
				t.Fatal("consumed callback replay reached exchange or changed session cookie")
			}
		})
	}
}
