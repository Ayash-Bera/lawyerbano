package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type securityStarter interface {
	BeginSecurity(context.Context, *identity.Session) (identity.LoginStart, error)
}

func (o *IdentityOptions) securityEntry(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path != "/auth/security" || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || (r.Body != nil && r.Body != http.NoBody) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if o == nil || o.Service == nil || o.Accounts == nil {
		identityError(w, r, identity.ErrProviderUnavailable)
		return
	}
	starter, ok := o.Service.(securityStarter)
	if !ok {
		identityError(w, r, identity.ErrProviderUnavailable)
		return
	}
	if err := r.Context().Err(); err != nil {
		identityError(w, r, err)
		return
	}
	if err := o.checkHistory(r.Context()); err != nil {
		identityError(w, r, err)
		return
	}
	raw, cookiePresent, err := identity.Credentials(r)
	authorizationPresent, sessionCookieCount := securityCredentialPresence(r)
	if sessionCookieCount > 1 || (sessionCookieCount > 0 && !cookiePresent) {
		identityError(w, r, identity.ErrInvalidToken)
		return
	}
	var original *identity.Session
	if err != nil {
		if !errors.Is(err, identity.ErrUnauthenticated) || raw != "" || cookiePresent || authorizationPresent || sessionCookieCount != 0 {
			identityError(w, r, err)
			return
		}
	} else {
		auth, err := o.Service.Authenticate(r.Context(), raw)
		if err != nil {
			identityError(w, r, err)
			return
		}
		original = &auth.Session
	}
	if err := o.checkHistory(r.Context()); err != nil {
		identityError(w, r, err)
		return
	}
	start, err := starter.BeginSecurity(r.Context(), original)
	if err != nil {
		identityError(w, r, err)
		return
	}
	if original != nil {
		auth, err := o.Service.Authenticate(r.Context(), raw)
		if err != nil {
			identityError(w, r, err)
			return
		}
		if auth.Session.ID != original.ID || auth.Session.Generation != original.Generation || auth.Session.Key != original.Key || auth.Session.Account.ID != original.Account.ID {
			identityError(w, r, identity.ErrSessionStale)
			return
		}
	}
	if err := o.checkHistory(r.Context()); err != nil {
		identityError(w, r, err)
		return
	}
	if err := r.Context().Err(); err != nil {
		identityError(w, r, err)
		return
	}
	http.SetCookie(w, o.Cookies.Transaction(start))
	http.Redirect(w, r, start.URL, http.StatusSeeOther)
}

// A malformed session cookie can be omitted by net/http's parsed cookie view.
func securityCredentialPresence(r *http.Request) (authorization bool, sessionCookies int) {
	for name, values := range r.Header {
		if strings.EqualFold(name, "Authorization") {
			authorization = true
		}
		if strings.EqualFold(name, "Cookie") {
			for _, value := range values {
				for _, part := range strings.Split(value, ";") {
					key, _, _ := strings.Cut(part, "=")
					if strings.TrimSpace(key) == "lb_session" {
						sessionCookies++
					}
				}
			}
		}
	}
	return authorization, sessionCookies
}
