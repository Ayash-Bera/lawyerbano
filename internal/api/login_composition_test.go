package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type compositionLoginService struct {
	AuthService
	began, completed bool
}

func (s *compositionLoginService) BeginLogin(context.Context, string) (identity.LoginStart, error) {
	s.began = true
	return identity.LoginStart{}, identity.ErrRecoveryUnavailable
}

func (s *compositionLoginService) LoginCallback(identity.CookieConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.completed = true
		w.WriteHeader(http.StatusServiceUnavailable)
	})
}

func TestLoginCompositionUsesDomainPorts(t *testing.T) {
	service := &compositionLoginService{}
	accounts := &accountsFixture{historyErr: identity.ErrRecoveryUnavailable}
	router := New(Options{Identity: &IdentityOptions{Service: service, Accounts: accounts}})
	for _, path := range []string{"/auth/login", "/auth/callback"} {
		w := notificationLoginRequest(router, path)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("domain refusal lost for %s: %d", path, w.Code)
		}
	}
	if !service.began || !service.completed {
		t.Fatal("generic history intercepted specialized login ports")
	}
	unsupported := New(Options{Identity: &IdentityOptions{Service: &authFixture{}, Accounts: &accountsFixture{}}})
	w := notificationLoginRequest(unsupported, "/auth/callback", &http.Cookie{Name: "lb_session", Value: "retained"})
	cookies := w.Result().Cookies()
	if w.Code != http.StatusServiceUnavailable || len(cookies) != 1 || cookies[0].Name != "lb_login" || cookies[0].MaxAge >= 0 {
		t.Fatal("unsupported callback issued or cleared a session cookie")
	}
}

func TestLoginRequestBudgetStartsBeforeMiddlewareAndPreservesParent(t *testing.T) {
	for _, earlier := range []bool{false, true} {
		t.Run(map[bool]string{false: "configured budget", true: "earlier parent"}[earlier], func(t *testing.T) {
			parent := context.Background()
			parentDeadline := time.Now().Add(50 * time.Millisecond)
			if earlier {
				var cancel context.CancelFunc
				parent, cancel = context.WithDeadline(parent, parentDeadline)
				defer cancel()
			}
			started := time.Now()
			var entered bool
			handler := loginRequestBudget(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				deadline, ok := r.Context().Deadline()
				if !ok || deadline.After(started.Add(LoginRequestTimeout+time.Millisecond)) {
					t.Fatal("middleware entered without the login budget")
				}
				if earlier && !deadline.Equal(parentDeadline) {
					t.Fatal("composition extended the parent deadline")
				}
				entered = true
				w.WriteHeader(http.StatusNoContent)
			}))
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/auth/callback", nil).WithContext(parent))
			if !entered {
				t.Fatal("callback middleware not reached")
			}
		})
	}
}

type delayedLoginPorts struct {
	*notificationLoginFixture
	stage        string
	reached      bool
	cancellation error
}

func (p *delayedLoginPorts) Exchange(ctx context.Context, code, verifier, nonce string) (identity.Tokens, error) {
	if p.stage == "provider" {
		p.reached = true
		<-ctx.Done()
		p.cancellation = ctx.Err()
	}
	return p.notificationLoginFixture.Exchange(ctx, code, verifier, nonce)
}

func (p *delayedLoginPorts) EnsureSecurity(ctx context.Context, key identity.Key, now time.Time, freshness time.Duration, fetch func(context.Context) (identity.SecurityState, error)) (identity.SecuritySnapshot, error) {
	if p.stage == "repository" {
		p.reached = true
		<-ctx.Done()
		p.cancellation = ctx.Err()
	}
	return p.notificationLoginFixture.EnsureSecurity(ctx, key, now, freshness, fetch)
}

func TestMountedLoginCallbackStopsAfterEffectiveDeadline(t *testing.T) {
	for _, stage := range []string{"provider", "repository"} {
		t.Run(stage, func(t *testing.T) {
			fixture, _ := newNotificationLoginFixture(t)
			ports := &delayedLoginPorts{notificationLoginFixture: fixture, stage: stage}
			cipher, err := identity.NewTokenCipher(make([]byte, 32))
			if err != nil {
				t.Fatal(err)
			}
			service, err := identity.NewService(identity.Config{Issuer: fixture.key.Issuer, AllowedOrigin: notificationLoginOrigin}, ports, ports, cipher)
			if err != nil {
				t.Fatal(err)
			}
			router := New(Options{Identity: &IdentityOptions{Service: service, Accounts: &accountsFixture{}, FrontendOrigin: notificationLoginOrigin}})
			cookie := fixture.begin(router, "/notifications")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			r := httptest.NewRequest("GET", fixture.callback(), nil).WithContext(ctx)
			r.AddCookie(cookie)
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "retained-session"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if !ports.reached || !errors.Is(ports.cancellation, context.DeadlineExceeded) || fixture.sessions != 0 {
				t.Fatalf("deadline did not stop reached %s work: reached=%t cancellation=%v sessions=%d", stage, ports.reached, ports.cancellation, fixture.sessions)
			}
			assertNotificationLoginRefused(t, w)
		})
	}
}
