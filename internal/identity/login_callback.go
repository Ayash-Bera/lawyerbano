package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LoginCallback completes a transaction started by BeginLogin or BeginSecurity.
func (s *Service) LoginCallback(cookies CookieConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s == nil {
			http.Error(w, "Account access is unavailable.", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path != "/auth/callback" || r.URL.RawPath != "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "Use GET.", http.StatusMethodNotAllowed)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.SetCookie(w, cookies.ClearTransaction())
		query, parseErr := url.ParseQuery(r.URL.RawQuery)
		state, code, providerError := query.Get("state"), query.Get("code"), query.Get("error")
		if len(query["state"]) != 1 {
			state = ""
		}
		if parseErr != nil || len(query["code"]) > 1 || len(query["error"]) > 1 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			providerError = "invalid_callback"
		}
		result, issuance, err := s.CompleteLogin(ctx, state, callbackBrowserToken(r), code, providerError)
		if err == nil {
			var cookie *http.Cookie
			cookie, err = cookies.Session(result.AccessToken, result.Session, s.now())
			if err == nil {
				target := result.ReturnPath
				if !result.Session.Account.ProfileComplete {
					target = ProfileContinuation(target)
				}
				err = s.checkCallbackIssuance(ctx, result, issuance)
				if err == nil {
					http.SetCookie(w, cookie)
					http.Redirect(w, r, s.config.AllowedOrigin+target, http.StatusSeeOther)
					return
				}
			}
		}
		failure := "reauthentication_required"
		if errors.Is(err, ErrEmailConflict) {
			failure = "account_conflict"
		}
		http.Redirect(w, r, s.config.AllowedOrigin+"/login?error="+failure, http.StatusSeeOther)
	})
}

func (s *Service) checkCallbackIssuance(ctx context.Context, result LoginResult, issuance *LoginIssuance) error {
	if issuance != nil {
		return s.CheckLoginIssuance(ctx, result, issuance)
	}
	history, ok := s.repository.(interface{ CheckHistory(context.Context) error })
	if !ok {
		return ErrRecoveryUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := history.CheckHistory(ctx); err != nil {
		return err
	}
	auth, security, err := s.authenticate(ctx, result.AccessToken)
	if err != nil {
		return err
	}
	if loginSessionBinding(auth.Session) != loginSessionBinding(result.Session) {
		return ErrSessionStale
	}
	if err := history.CheckHistory(ctx); err != nil {
		return err
	}
	// History verification can wait while another request retires this generation.
	hash := sha256.Sum256([]byte(result.AccessToken))
	current, err := s.repository.SessionByToken(ctx, hash)
	if err != nil {
		return err
	}
	if loginSessionBinding(current) != loginSessionBinding(result.Session) {
		return ErrSessionStale
	}
	if err := s.checkSession(current, auth.Claims, hash); err != nil {
		return err
	}
	if err := s.checkSecurityAge(security); err != nil {
		return err
	}
	return ctx.Err()
}

func callbackBrowserToken(r *http.Request) string {
	count := 0
	for name, values := range r.Header {
		if strings.EqualFold(name, "Cookie") {
			for _, value := range values {
				for _, part := range strings.Split(value, ";") {
					key, _, _ := strings.Cut(part, "=")
					if strings.TrimSpace(key) == "lb_login" {
						count++
					}
				}
			}
		}
	}
	if count != 1 {
		return ""
	}
	cookie, err := r.Cookie("lb_login")
	if err != nil {
		return ""
	}
	return cookie.Value
}
