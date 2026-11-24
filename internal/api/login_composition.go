package api

import (
	"context"
	"net/http"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

const LoginRequestTimeout = 20 * time.Second

type loginService interface {
	BeginLogin(context.Context, string) (identity.LoginStart, error)
	LoginCallback(identity.CookieConfig) http.Handler
}

func (o *IdentityOptions) loginCallback() http.Handler {
	if service, ok := o.Service.(loginService); ok && !nilLiveDependency(service) {
		if handler := service.LoginCallback(o.Cookies); !nilLiveDependency(handler) {
			return handler
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, o.Cookies.ClearTransaction())
		identityError(w, r, identity.ErrRecoveryUnavailable)
	})
}

// Start before routing and global middleware, leaving the server time to write.
func loginRequestBudget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/login" && r.URL.Path != "/auth/callback" {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), LoginRequestTimeout)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
