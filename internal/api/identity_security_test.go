package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type securityEntryProvider struct {
	identity.Provider
	claims        identity.AccessClaims
	validated     []string
	authorization identity.Authorization
	beginErr      error
}

func (p *securityEntryProvider) ValidateAccess(_ context.Context, raw string) (identity.AccessClaims, error) {
	p.validated = append(p.validated, raw)
	if raw != "original-token" {
		return identity.AccessClaims{}, identity.ErrInvalidToken
	}
	return p.claims, nil
}
func (p *securityEntryProvider) AuthorizationURL(a identity.Authorization) (string, error) {
	p.authorization = a
	if p.beginErr != nil {
		return "", p.beginErr
	}
	digest := sha256.Sum256([]byte(a.Verifier))
	query := url.Values{"state": {a.State}, "nonce": {a.Nonce}, "code_challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "code_challenge_method": {"S256"}, "response_type": {"code"}}
	return "https://identity.example/authorize?" + query.Encode(), nil
}

type securityEntryRepository struct {
	identity.Repository
	session         identity.Session
	transactions    []identity.Transaction
	loadErr, putErr error
	afterPut        func()
}

func (s *securityEntryRepository) CheckHistory(context.Context) error { return nil }

func (s *securityEntryRepository) SessionByToken(_ context.Context, hash identity.Digest) (identity.Session, error) {
	if s.loadErr != nil {
		return identity.Session{}, s.loadErr
	}
	if hash != s.session.AccessHash {
		return identity.Session{}, identity.ErrSessionStale
	}
	return s.session, nil
}
func (s *securityEntryRepository) EnsureSecurity(_ context.Context, _ identity.Key, now time.Time, _ time.Duration, _ func(context.Context) (identity.SecurityState, error)) (identity.SecuritySnapshot, error) {
	return identity.SecuritySnapshot{SecurityState: identity.SecurityState{Exists: true, PasswordReset: s.session.PasswordResetBaseline}, CheckedAt: now, Revision: 1}, nil
}
func (s *securityEntryRepository) PutTransaction(_ context.Context, tx identity.Transaction) error {
	if s.putErr != nil {
		return s.putErr
	}
	s.transactions = append(s.transactions, tx)
	if s.afterPut != nil {
		s.afterPut()
	}
	return nil
}

type securityEntryAccounts struct {
	AccountRepository
	calls, failAt int
	afterCheck    func(int)
}

func (s *securityEntryAccounts) CheckHistory(context.Context) error {
	s.calls++
	if s.afterCheck != nil {
		s.afterCheck(s.calls)
	}
	if s.calls == s.failAt {
		return identity.ErrRecoveryUnavailable
	}
	return nil
}

func securityEntryFixture(t *testing.T) (*IdentityOptions, *securityEntryRepository, *securityEntryProvider, *securityEntryAccounts) {
	t.Helper()
	now := time.Now()
	key := identity.Key{Issuer: "https://identity.example/", Subject: "auth0|original"}
	provider := &securityEntryProvider{claims: identity.AccessClaims{Key: key, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(10 * time.Minute)}}
	repo := &securityEntryRepository{session: identity.Session{ID: "00000000-0000-4000-8000-000000000022", Generation: 7, Key: key,
		Account: identity.Account{ID: "original-account", EmailVerified: true, ProfileComplete: true}, AccessHash: sha256.Sum256([]byte("original-token")),
		AccessExpiresAt: provider.claims.ExpiresAt, AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}}
	cipher, err := identity.NewTokenCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	service, err := identity.NewService(identity.Config{Issuer: key.Issuer, AllowedOrigin: "https://app.example"}, provider, repo, cipher)
	if err != nil {
		t.Fatal(err)
	}
	accounts := &securityEntryAccounts{}
	return &IdentityOptions{Service: service, Accounts: accounts, Cookies: identity.CookieConfig{Secure: true}, FrontendOrigin: "https://app.example"}, repo, provider, accounts
}

func securityEntryRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "/auth/security", nil)
}
func runSecurityEntry(o *IdentityOptions, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	o.securityEntry(w, r)
	return w
}
func assertSecurityRefusal(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status || w.Header().Get("Location") != "" || len(w.Result().Cookies()) != 0 {
		t.Fatalf("refusal status=%d redirect_present=%t cookies=%d", w.Code, w.Header().Get("Location") != "", len(w.Result().Cookies()))
	}
}

func TestSecurityEntryPreservesOriginalBinding(t *testing.T) {
	for _, mode := range []string{"absent", "cookie", "bearer", "matching cookie and bearer"} {
		t.Run(mode, func(t *testing.T) {
			o, repo, provider, accounts := securityEntryFixture(t)
			r := securityEntryRequest()
			if strings.Contains(mode, "cookie") {
				r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			}
			if strings.Contains(mode, "bearer") {
				r.Header.Set("Authorization", "Bearer original-token")
			}
			before := repo.session
			w := runSecurityEntry(o, r)
			if w.Code != http.StatusSeeOther || w.Header().Get("Cache-Control") != "no-store" || len(repo.transactions) != 1 {
				t.Fatalf("status=%d transactions=%d", w.Code, len(repo.transactions))
			}
			tx := repo.transactions[0]
			if mode == "absent" {
				if tx.Reauthentication != nil || len(provider.validated) != 0 {
					t.Fatal("signed-out flow fabricated authority")
				}
			} else {
				want := identity.ReauthenticationBinding{SessionID: before.ID, Generation: before.Generation, Key: before.Key}
				if tx.Reauthentication == nil || *tx.Reauthentication != want || len(provider.validated) != 2 {
					t.Fatal("original binding or post-wait authentication lost")
				}
			}
			if repo.session.ID != before.ID || repo.session.Generation != before.Generation || repo.session.Key != before.Key {
				t.Fatal("entry replaced original session")
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != "lb_login" || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
				t.Fatal("entry changed session cookie or lost transaction protection")
			}
			location, err := url.Parse(w.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			q := location.Query()
			if location.Host != "identity.example" || location.Path != "/authorize" || q.Get("prompt") != "login" || q.Get("state") != provider.authorization.State || q.Get("nonce") != tx.Nonce || q.Get("code_challenge_method") != "S256" {
				t.Fatal("managed authorization binding changed")
			}
			if tx.ReturnPath != "/account/security" || tx.StateHash != sha256.Sum256([]byte(q.Get("state"))) || tx.BrowserHash != sha256.Sum256([]byte(cookies[0].Value)) || tx.Verifier != provider.authorization.Verifier || accounts.calls != 3 {
				t.Fatal("original transaction or current history checks lost")
			}
		})
	}
}

func TestSecurityEntryRejectsPresentedCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*http.Request, *securityEntryRepository, *securityEntryProvider)
	}{
		{"bad token", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Authorization", "Bearer invalid")
		}},
		{"empty authorization", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header["Authorization"] = []string{""}
		}},
		{"duplicate authorization", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header["Authorization"] = []string{"Bearer original-token", "Bearer original-token"}
		}},
		{"bad scheme", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Authorization", "Basic original-token")
		}},
		{"empty cookie", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Cookie", "lb_session=")
		}},
		{"malformed cookie", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Cookie", "lb_session=\"unterminated")
		}},
		{"malformed cookie with bearer", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Cookie", "lb_session=\"unterminated")
			r.Header.Set("Authorization", "Bearer original-token")
		}},
		{"duplicate cookie", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Cookie", "lb_session=original-token; lb_session=original-token")
		}},
		{"malformed duplicate after valid cookie", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Cookie", "lb_session=original-token; lb_session=\"unterminated")
		}},
		{"malformed duplicate before valid cookie", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.Header.Set("Cookie", "lb_session=\"unterminated; lb_session=original-token")
		}},
		{"credential conflict", func(r *http.Request, _ *securityEntryRepository, _ *securityEntryProvider) {
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			r.Header.Set("Authorization", "Bearer other")
		}},
		{"expired token", func(r *http.Request, _ *securityEntryRepository, p *securityEntryProvider) {
			r.Header.Set("Authorization", "Bearer original-token")
			p.claims.ExpiresAt = time.Now().Add(-time.Second)
		}},
		{"retired binding", func(r *http.Request, s *securityEntryRepository, _ *securityEntryProvider) {
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			s.loadErr = identity.ErrSessionStale
		}},
		{"revoked", func(r *http.Request, s *securityEntryRepository, _ *securityEntryProvider) {
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			s.session.Revoked = true
		}},
		{"blocked", func(r *http.Request, s *securityEntryRepository, _ *securityEntryProvider) {
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			s.session.Account.Disabled = true
		}},
		{"rotating", func(r *http.Request, s *securityEntryRepository, _ *securityEntryProvider) {
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			s.session.Rotating = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, repo, provider, _ := securityEntryFixture(t)
			r := securityEntryRequest()
			tc.change(r, repo, provider)
			assertSecurityRefusal(t, runSecurityEntry(o, r), http.StatusUnauthorized)
			if len(repo.transactions) != 0 {
				t.Fatal("failed authentication downgraded to an unbound transaction")
			}
		})
	}
}

func TestSecurityEntryRefusesAfterWaits(t *testing.T) {
	for _, phase := range []int{1, 2, 3} {
		t.Run(fmtPhase(phase), func(t *testing.T) {
			o, repo, _, accounts := securityEntryFixture(t)
			accounts.failAt = phase
			r := securityEntryRequest()
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "original-token"})
			assertSecurityRefusal(t, runSecurityEntry(o, r), http.StatusServiceUnavailable)
			if phase < 3 && len(repo.transactions) != 0 {
				t.Fatal("history refusal persisted a transaction")
			}
		})
	}
	for _, field := range []string{"id", "generation", "key", "account", "revoked"} {
		t.Run(field, func(t *testing.T) {
			o, repo, _, _ := securityEntryFixture(t)
			original := repo.session
			repo.afterPut = func() {
				switch field {
				case "id":
					repo.session.ID = "00000000-0000-4000-8000-000000000023"
				case "generation":
					repo.session.Generation++
				case "key":
					repo.session.Key.Subject = "auth0|other"
				case "account":
					repo.session.Account.ID = "other-account"
				case "revoked":
					repo.session.Revoked = true
				}
			}
			r := securityEntryRequest()
			r.Header.Set("Authorization", "Bearer original-token")
			assertSecurityRefusal(t, runSecurityEntry(o, r), http.StatusUnauthorized)
			if len(repo.transactions) != 1 || repo.transactions[0].Reauthentication.SessionID != original.ID || repo.transactions[0].Reauthentication.Generation != original.Generation || repo.transactions[0].Reauthentication.Key != original.Key {
				t.Fatal("original binding changed after persistence wait")
			}
		})
	}
}

func fmtPhase(phase int) string {
	return []string{"", "initial history", "authenticated history", "final history"}[phase]
}

func TestSecurityEntryClosedRequestAndUnavailable(t *testing.T) {
	for _, target := range []string{"/auth/security?", "/auth/security?return_to=/staff", "/auth/security?subject=other", "/auth/security/", "/auth/%73ecurity"} {
		o, repo, _, _ := securityEntryFixture(t)
		assertSecurityRefusal(t, runSecurityEntry(o, httptest.NewRequest("GET", target, nil)), http.StatusBadRequest)
		if len(repo.transactions) != 0 {
			t.Fatal("closed route created a transaction")
		}
	}
	o, _, _, _ := securityEntryFixture(t)
	assertSecurityRefusal(t, runSecurityEntry(o, httptest.NewRequest("POST", "/auth/security", nil)), http.StatusMethodNotAllowed)
	assertSecurityRefusal(t, runSecurityEntry(o, httptest.NewRequest("GET", "/auth/security", strings.NewReader(`{"subject":"other"}`))), http.StatusBadRequest)
	for _, service := range []AuthService{nil, &authFixture{}} {
		o.Service = service
		assertSecurityRefusal(t, runSecurityEntry(o, securityEntryRequest()), http.StatusServiceUnavailable)
	}
	o, _, _, _ = securityEntryFixture(t)
	o.Accounts = nil
	assertSecurityRefusal(t, runSecurityEntry(o, securityEntryRequest()), http.StatusServiceUnavailable)
	for _, stage := range []string{"provider", "storage", "cancellation"} {
		t.Run(stage, func(t *testing.T) {
			o, repo, provider, _ := securityEntryFixture(t)
			r := securityEntryRequest()
			switch stage {
			case "provider":
				provider.beginErr = identity.ErrProviderUnavailable
			case "storage":
				repo.putErr = errors.New("storage unavailable")
			case "cancellation":
				ctx, cancel := context.WithCancel(r.Context())
				repo.afterPut = cancel
				r = r.WithContext(ctx)
			}
			assertSecurityRefusal(t, runSecurityEntry(o, r), http.StatusServiceUnavailable)
		})
	}
}
