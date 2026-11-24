package identity

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"
)

type callbackRepository struct {
	*pushLoginTestRepository
	historyCalls int
	history      func(context.Context, int) error
	complete     bool
}

func (r *callbackRepository) CheckHistory(ctx context.Context) error {
	r.historyCalls++
	if r.history != nil {
		return r.history(ctx, r.historyCalls)
	}
	return nil
}

func (r *callbackRepository) CreateSession(ctx context.Context, input LoginSession) (Session, error) {
	session, err := r.pushLoginTestRepository.CreateSession(ctx, input)
	if err != nil {
		return Session{}, err
	}
	session.Account.ProfileComplete = r.complete
	r.session = session
	return session, nil
}

func callbackFixture(t *testing.T, noHost bool) (*Service, *callbackRepository, *pushLoginTestProvider, *time.Time) {
	t.Helper()
	s, base, provider, now := pushLoginFixture(t)
	base.noHost = noHost
	r := &callbackRepository{pushLoginTestRepository: base, complete: true}
	s.repository = r
	r.attempt.create = func(session *Session) error { session.Account.ProfileComplete = r.complete; return nil }
	return s, r, provider, now
}

func callbackRequest(start LoginStart, state string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/auth/callback?"+url.Values{"state": {state}, "code": {"code"}}.Encode(), nil)
	r.AddCookie(&http.Cookie{Name: "lb_login", Value: start.BrowserToken})
	r.AddCookie(&http.Cookie{Name: "lb_session", Value: "retained-browser-session"})
	return r
}

func assertCallbackRefusal(t *testing.T, response *httptest.ResponseRecorder, conflict bool) {
	t.Helper()
	want := "https://app.example/login?error=reauthentication_required"
	if conflict {
		want = "https://app.example/login?error=account_conflict"
	}
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != want {
		t.Fatalf("callback refusal: status=%d expected_redirect=%t", response.Code, response.Header().Get("Location") == want)
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "lb_login" || cookies[0].MaxAge != -1 {
		t.Fatal("refusal must clear only the login transaction cookie")
	}
}

func TestLoginCallbackSuccessAndReplay(t *testing.T) {
	for _, noHost := range []bool{false, true} {
		for _, complete := range []bool{false, true} {
			name := "pending"
			if noHost {
				name = "ordinary"
			}
			if complete {
				name += "/profile_complete"
			} else {
				name += "/profile_required"
			}
			t.Run(name, func(t *testing.T) {
				s, r, provider, _ := callbackFixture(t, noHost)
				r.complete = complete
				start, state := beginPushLoginTest(t, s)
				response := httptest.NewRecorder()
				r.attempt.final = func(context.Context) error {
					if response.Header().Get("Location") != "" || len(response.Header().Values("Set-Cookie")) != 1 {
						t.Fatal("response escaped before final issuance proof")
					}
					return nil
				}
				handler := s.LoginCallback(CookieConfig{Secure: true})
				handler.ServeHTTP(response, callbackRequest(start, state))
				target := "/account/security"
				if !complete {
					target = "/account/complete-profile"
				}
				if response.Code != 303 || response.Header().Get("Location") != "https://app.example"+target || r.tx != nil || provider.exchanges != 1 {
					t.Fatal("callback did not consume and complete the actual service flow")
				}
				cookies := response.Result().Cookies()
				if len(cookies) != 2 || cookies[0].Name != "lb_login" || cookies[0].MaxAge != -1 || cookies[1].Name != "lb_session" || cookies[1].Value != provider.tokens.AccessToken || !cookies[1].HttpOnly || !cookies[1].Secure || cookies[1].SameSite != http.SameSiteNoneMode {
					t.Fatal("success cookie contract differs")
				}
				if response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Referrer-Policy") != "no-referrer" {
					t.Fatal("callback response can be cached or disclose its URL")
				}
				if noHost && (r.historyCalls != 2 || r.ordinary != 1 || r.attempt.finals != 0) {
					t.Fatal("ordinary callback did not use full history")
				}
				if !noHost && (r.historyCalls != 0 || r.ordinary != 0 || r.attempt.finals != 1 || r.attempt.creates != 1) {
					t.Fatal("bound callback did not use its original opaque proof")
				}
				saved := r.session
				replay := httptest.NewRecorder()
				handler.ServeHTTP(replay, callbackRequest(start, state))
				assertCallbackRefusal(t, replay, false)
				if provider.exchanges != 1 || !reflect.DeepEqual(saved, r.session) {
					t.Fatal("replay exchanged or replaced the session")
				}
			})
		}
	}
}

func TestLoginCallbackFinalBoundRefusal(t *testing.T) {
	for _, failure := range []string{"proof", "cancellation", "claims_expiry", "security_expiry", "host_change"} {
		t.Run(failure, func(t *testing.T) {
			s, r, provider, now := callbackFixture(t, false)
			start, state := beginPushLoginTest(t, s)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.attempt.final = func(context.Context) error {
				switch failure {
				case "proof":
					return ErrRecoveryUnavailable
				case "cancellation":
					cancel()
				case "claims_expiry":
					*now = provider.claims.ExpiresAt
				case "security_expiry":
					*now = now.Add(SecurityFreshness + time.Second)
				case "host_change":
					r.attempt.host.IntentHash[0] ^= 1
				}
				return nil
			}
			response := httptest.NewRecorder()
			s.LoginCallback(CookieConfig{}).ServeHTTP(response, callbackRequest(start, state).WithContext(ctx))
			assertCallbackRefusal(t, response, false)
			if r.attempt.finals != 1 || r.attempt.creates != 1 || r.historyCalls != 0 || r.ordinary != 0 || r.tx != nil {
				t.Fatal("final refusal did not retain the original branch and consumed transaction")
			}
		})
	}
}

func TestLoginCallbackOrdinaryCurrentness(t *testing.T) {
	for _, failure := range []string{"first_history", "last_history", "generation", "password_floor", "revoked", "account_disabled", "claims_expiry", "cancel", "missing_history"} {
		t.Run(failure, func(t *testing.T) {
			s, r, provider, now := callbackFixture(t, true)
			start, state := beginPushLoginTest(t, s)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.history = func(_ context.Context, call int) error {
				if failure == "first_history" || failure == "last_history" && call == 2 {
					return ErrRecoveryUnavailable
				}
				if call == 2 {
					switch failure {
					case "generation":
						r.session.Generation++
					case "password_floor":
						r.session.PasswordResetBaseline = "later-reset"
					case "revoked":
						r.session.Revoked = true
					case "account_disabled":
						r.session.Account.Disabled = true
					case "claims_expiry":
						*now = provider.claims.ExpiresAt
					case "cancel":
						cancel()
					}
				}
				return nil
			}
			if failure == "missing_history" {
				s.repository = r.pushLoginTestRepository
			}
			response := httptest.NewRecorder()
			s.LoginCallback(CookieConfig{}).ServeHTTP(response, callbackRequest(start, state).WithContext(ctx))
			assertCallbackRefusal(t, response, false)
			if r.ordinary != 1 || r.attempt.finals != 0 || r.attempt.creates != 0 || r.tx != nil {
				t.Fatal("ordinary final refusal switched branches")
			}
			if failure != "first_history" && failure != "missing_history" && r.historyCalls != 2 {
				t.Fatal("currentness control did not reach the last history boundary")
			}
		})
	}
}

func TestLoginCallbackTransactionRefusal(t *testing.T) {
	for _, failure := range []string{"missing_browser", "empty_browser", "wrong_browser", "duplicate_browser", "malformed_after", "malformed_before", "separate_headers", "provider_error", "duplicate_code", "malformed_query"} {
		t.Run(failure, func(t *testing.T) {
			s, r, provider, _ := callbackFixture(t, false)
			start, state := beginPushLoginTest(t, s)
			request := callbackRequest(start, state)
			switch failure {
			case "missing_browser":
				request.Header.Set("Cookie", "lb_session=retained-browser-session")
			case "empty_browser":
				request.Header.Set("Cookie", "lb_login=")
			case "wrong_browser":
				request.Header.Set("Cookie", "lb_login=other-browser")
			case "duplicate_browser":
				request.AddCookie(&http.Cookie{Name: "lb_login", Value: start.BrowserToken})
			case "malformed_after":
				request.Header.Set("Cookie", "lb_login="+start.BrowserToken+"; lb_login=\"unterminated")
			case "malformed_before":
				request.Header.Set("Cookie", "lb_login=\"unterminated; lb_login="+start.BrowserToken)
			case "separate_headers":
				request.Header.Add("Cookie", "lb_login=\"unterminated")
			case "provider_error":
				request.URL.RawQuery += "&error=access_denied"
			case "duplicate_code":
				request.URL.RawQuery += "&code=another"
			case "malformed_query":
				request.URL.RawQuery += "&extra=%ZZ"
			}
			response := httptest.NewRecorder()
			s.LoginCallback(CookieConfig{}).ServeHTTP(response, request)
			assertCallbackRefusal(t, response, false)
			if r.tx != nil || provider.exchanges != 0 || r.attempt.creates != 0 || r.ordinary != 0 {
				t.Fatal("invalid transaction was not consumed before exchange and creation")
			}
		})
	}
}

func TestLoginCallbackReauthenticationMismatch(t *testing.T) {
	for _, mismatch := range []string{"subject", "issuer"} {
		t.Run(mismatch, func(t *testing.T) {
			s, r, provider, now := callbackFixture(t, false)
			original := Session{ID: "4de69b32-bbab-4dcc-998c-41101cd783a3", Generation: 7, Key: provider.claims.Key, Account: Account{ID: r.attempt.host.AccountID}, AbsoluteExpiresAt: now.Add(time.Hour)}
			r.session = original
			start, err := s.BeginSecurity(context.Background(), &original)
			if err != nil {
				t.Fatal(err)
			}
			address, err := url.Parse(start.URL)
			if err != nil {
				t.Fatal(err)
			}
			if mismatch == "subject" {
				provider.tokens.Claims.Key.Subject = "auth0|other"
			} else {
				provider.tokens.Claims.Key.Issuer = "https://other.example/"
			}
			provider.tokens.Profile.Key = provider.tokens.Claims.Key
			response := httptest.NewRecorder()
			s.LoginCallback(CookieConfig{}).ServeHTTP(response, callbackRequest(start, address.Query().Get("state")))
			assertCallbackRefusal(t, response, false)
			if r.tx != nil || provider.exchanges != 1 || r.prepares != 0 || r.attempt.creates != 0 || r.ordinary != 0 || !reflect.DeepEqual(r.session, original) {
				t.Fatal("account mismatch consumed or replaced the wrong authority")
			}
		})
	}
}

func TestLoginCallbackFailuresAndClosedRequest(t *testing.T) {
	for _, failure := range []string{"conflict", "invalid_cookie", "unsupported_history", "method", "path", "encoded_path", "nil_service"} {
		t.Run(failure, func(t *testing.T) {
			s, r, provider, _ := callbackFixture(t, false)
			start, state := beginPushLoginTest(t, s)
			request := callbackRequest(start, state)
			wantStatus := http.StatusSeeOther
			switch failure {
			case "conflict":
				r.createError = errors.Join(ErrEmailConflict, errors.New("controlled conflict"))
			case "invalid_cookie":
				provider.tokens.AccessToken = "invalid\ncredential"
			case "unsupported_history":
				r.prepare = func(VerifiedLogin) error { return ErrRecoveryUnavailable }
			case "method":
				request.Method, wantStatus = http.MethodPost, http.StatusMethodNotAllowed
			case "path":
				request.URL.Path, wantStatus = "/other", http.StatusNotFound
			case "encoded_path":
				request.URL.RawPath, wantStatus = "/auth/%63allback", http.StatusNotFound
			case "nil_service":
				s, wantStatus = nil, http.StatusServiceUnavailable
			}
			response := httptest.NewRecorder()
			s.LoginCallback(CookieConfig{}).ServeHTTP(response, request)
			if wantStatus == http.StatusSeeOther {
				assertCallbackRefusal(t, response, failure == "conflict")
				if r.attempt.finals != 0 || r.tx != nil {
					t.Fatal("invalid completion reached final proof or retained transaction")
				}
			} else if response.Code != wantStatus || len(response.Result().Cookies()) != 0 || provider.exchanges != 0 || r.tx == nil {
				t.Fatal("closed handler request reached the login flow")
			}
		})
	}
}
