package api

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

const notificationLoginOrigin = "http://127.0.0.1:3015"

type notificationLoginFixture struct {
	identity.Provider
	identity.Repository
	t             *testing.T
	authorization identity.Authorization
	transaction   *identity.Transaction
	puts          int
	exchanges     int
	sessions      int
	key           identity.Key
	session       identity.Session
}

func (f *notificationLoginFixture) AuthorizationURL(a identity.Authorization) (string, error) {
	f.authorization = a
	return f.key.Issuer + "authorize?state=" + url.QueryEscape(a.State), nil
}

func (f *notificationLoginFixture) Exchange(_ context.Context, code, verifier, nonce string) (identity.Tokens, error) {
	f.exchanges++
	if code != "local-code" || verifier != f.authorization.Verifier || nonce != f.authorization.Nonce || verifier == "" || nonce == "" {
		f.t.Fatal("exchange lost the original code, PKCE verifier or nonce")
	}
	now := time.Now()
	return identity.Tokens{
		AccessToken: "local-access", RefreshToken: "local-refresh",
		Claims:  identity.AccessClaims{Key: f.key, IssuedAt: now.Add(-time.Second), ExpiresAt: now.Add(10 * time.Minute)},
		Profile: identity.Profile{Key: f.key, Email: "learner@example.test", EmailVerified: true, Name: "Learner"},
	}, nil
}

func (f *notificationLoginFixture) Security(_ context.Context, key identity.Key) (identity.SecurityState, error) {
	if key != f.key {
		f.t.Fatal("security lookup changed the original identity")
	}
	return identity.SecurityState{Exists: true}, nil
}

func (f *notificationLoginFixture) PutTransaction(_ context.Context, tx identity.Transaction) error {
	f.puts++
	f.transaction = &tx
	return nil
}

func (f *notificationLoginFixture) TakeTransaction(_ context.Context, state, browser identity.Digest, now time.Time) (identity.Transaction, error) {
	tx := f.transaction
	f.transaction = nil
	if tx == nil || tx.StateHash != state || tx.BrowserHash != browser || !now.Before(tx.ExpiresAt) {
		return identity.Transaction{}, identity.ErrTransaction
	}
	return *tx, nil
}

func (f *notificationLoginFixture) EnsureSecurity(ctx context.Context, key identity.Key, now time.Time, freshness time.Duration, fetch func(context.Context) (identity.SecurityState, error)) (identity.SecuritySnapshot, error) {
	if key != f.key || freshness != identity.SecurityFreshness {
		f.t.Fatal("security request changed identity or freshness")
	}
	state, err := fetch(ctx)
	return identity.SecuritySnapshot{SecurityState: state, CheckedAt: now, Revision: 1}, err
}

func (f *notificationLoginFixture) CreateSession(_ context.Context, input identity.LoginSession) (identity.Session, error) {
	f.sessions++
	if input.Profile.Key != f.key || input.SecurityRevision != 1 || len(input.Session.RefreshCiphertext) == 0 {
		f.t.Fatal("session lost its identity, security revision or protected credential")
	}
	session := input.Session
	session.Account = identity.Account{ID: "00000000-0000-4000-8000-000000000001", EmailVerified: true, ProfileComplete: true}
	f.session = session
	return session, nil
}

func (f *notificationLoginFixture) CheckHistory(context.Context) error { return nil }

func (f *notificationLoginFixture) SessionByToken(_ context.Context, hash identity.Digest) (identity.Session, error) {
	if hash != f.session.AccessHash {
		return identity.Session{}, identity.ErrSessionStale
	}
	return f.session, nil
}

func (f *notificationLoginFixture) ValidateAccess(_ context.Context, raw string) (identity.AccessClaims, error) {
	if sha256.Sum256([]byte(raw)) != f.session.AccessHash {
		return identity.AccessClaims{}, identity.ErrInvalidToken
	}
	return identity.AccessClaims{Key: f.key, IssuedAt: time.Now().Add(-time.Second), ExpiresAt: f.session.AccessExpiresAt}, nil
}

func newNotificationLoginFixture(t *testing.T) (*notificationLoginFixture, http.Handler) {
	t.Helper()
	f := &notificationLoginFixture{t: t, key: identity.Key{Issuer: "https://identity.example.test/", Subject: "local-learner"}}
	cipher, err := identity.NewTokenCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	service, err := identity.NewService(identity.Config{Issuer: f.key.Issuer, AllowedOrigin: notificationLoginOrigin}, f, f, cipher)
	if err != nil {
		t.Fatal(err)
	}
	router := New(Options{Origins: []string{notificationLoginOrigin}, Identity: &IdentityOptions{
		Service: service, Accounts: &accountsFixture{}, FrontendOrigin: notificationLoginOrigin,
	}})
	return f, router
}

func notificationLoginRequest(router http.Handler, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func (f *notificationLoginFixture) begin(router http.Handler, path string) *http.Cookie {
	f.t.Helper()
	w := notificationLoginRequest(router, "/auth/login?"+url.Values{"return_to": {path}}.Encode())
	if w.Code != http.StatusSeeOther || f.puts != 1 || f.transaction == nil || f.transaction.ReturnPath != path {
		f.t.Fatalf("login did not retain canonical destination: status=%d puts=%d", w.Code, f.puts)
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil || u.Scheme+"://"+u.Host+"/" != f.key.Issuer || u.Query().Get("state") != f.authorization.State || f.authorization.State == "" {
		f.t.Fatal("login redirect lost the original state")
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "lb_login" || cookies[0].Value == "" || !cookies[0].HttpOnly {
		f.t.Fatal("login must issue only the original transaction cookie")
	}
	if f.transaction.StateHash != sha256.Sum256([]byte(f.authorization.State)) || f.transaction.BrowserHash != sha256.Sum256([]byte(cookies[0].Value)) || f.transaction.Verifier != f.authorization.Verifier || f.transaction.Nonce != f.authorization.Nonce {
		f.t.Fatal("persisted transaction lost its original bindings")
	}
	return cookies[0]
}

func (f *notificationLoginFixture) callback() string {
	return "/auth/callback?" + url.Values{"state": {f.authorization.State}, "code": {"local-code"}}.Encode()
}

func assertNotificationLoginRefused(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != notificationLoginOrigin+"/login?error=reauthentication_required" {
		t.Fatalf("callback refusal: status=%d", w.Code)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "lb_login" || cookies[0].MaxAge >= 0 {
		t.Fatal("refused callback must clear only the transaction cookie")
	}
}

func TestNotificationMountedLoginCallback(t *testing.T) {
	for _, path := range []string{"/notifications", "/notifications/preferences"} {
		t.Run(path, func(t *testing.T) {
			f, router := newNotificationLoginFixture(t)
			cookie := f.begin(router, path)
			w := notificationLoginRequest(router, f.callback(), cookie)
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != notificationLoginOrigin+path || f.exchanges != 1 || f.sessions != 1 || f.transaction != nil {
				t.Fatalf("callback did not complete the original destination: status=%d exchanges=%d sessions=%d", w.Code, f.exchanges, f.sessions)
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 2 || cookies[0].Name != "lb_login" || cookies[0].MaxAge >= 0 || cookies[1].Name != "lb_session" || cookies[1].Value != "local-access" || !cookies[1].HttpOnly || !time.Now().Before(cookies[1].Expires) || cookies[1].Expires.After(time.Now().Add(10*time.Minute)) {
				t.Fatal("callback did not clear its transaction and issue a bounded session cookie")
			}
			assertNotificationLoginRefused(t, notificationLoginRequest(router, f.callback(), cookie))
			if f.exchanges != 1 || f.sessions != 1 {
				t.Fatal("consumed callback performed another exchange or session creation")
			}
		})
	}
}

func TestNotificationMountedLoginUnsafeDestinations(t *testing.T) {
	for _, path := range []string{"/notifications/", "/notifications/other", "/notifications/preferences/other", "/notifications/preferences/", "/notifications?next=/staff", "/notifications/preferences?x=1", "/notifications#fragment", "/%6eotifications", "/notifications/%70references", "//notifications", "/notifications/../staff", "/notifications\\preferences", "https://example.test/notifications"} {
		t.Run(path, func(t *testing.T) {
			f, router := newNotificationLoginFixture(t)
			w := notificationLoginRequest(router, "/auth/login?"+url.Values{"return_to": {path}}.Encode())
			if w.Code != http.StatusUnauthorized || len(w.Result().Cookies()) != 0 || f.puts != 0 || f.authorization.State != "" {
				t.Fatalf("unsafe login destination reached transaction creation: status=%d puts=%d", w.Code, f.puts)
			}
			cookie := f.begin(router, "/notifications")
			f.transaction.ReturnPath = path
			assertNotificationLoginRefused(t, notificationLoginRequest(router, f.callback(), cookie))
			if f.transaction != nil || f.exchanges != 0 || f.sessions != 0 {
				t.Fatal("unsafe stored destination reached exchange or retained a usable transaction")
			}
		})
	}
}

func TestNotificationMountedLoginCallbackBinding(t *testing.T) {
	for _, mode := range []string{"missing_cookie", "duplicate_cookie", "wrong_cookie", "wrong_state", "expired"} {
		t.Run(mode, func(t *testing.T) {
			f, router := newNotificationLoginFixture(t)
			cookie := f.begin(router, "/notifications/preferences")
			cookies := []*http.Cookie{cookie}
			callback := f.callback()
			switch mode {
			case "missing_cookie":
				cookies = nil
			case "duplicate_cookie":
				cookies = append(cookies, cookie)
			case "wrong_cookie":
				cookies = []*http.Cookie{{Name: "lb_login", Value: "wrong-browser"}}
			case "wrong_state":
				callback = "/auth/callback?state=wrong&code=local-code"
			case "expired":
				f.transaction.ExpiresAt = time.Now().Add(-time.Second)
			}
			assertNotificationLoginRefused(t, notificationLoginRequest(router, callback, cookies...))
			if f.transaction != nil || f.exchanges != 0 || f.sessions != 0 {
				t.Fatal("unbound callback performed an exchange or retained its transaction")
			}
		})
	}
}
