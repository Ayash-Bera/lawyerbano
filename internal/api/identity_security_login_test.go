package api

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type securityRecoveryProvider struct{ *mountedSecurityProvider }

func (p *securityRecoveryProvider) ValidateAccess(ctx context.Context, token string) (identity.AccessClaims, error) {
	if token == "replacement-token" {
		p.validated = append(p.validated, token)
		return p.claims, nil
	}
	return p.securityEntryProvider.ValidateAccess(ctx, token)
}

type securityRecoveryRepository struct{ *mountedSecurityRepository }

func (r *securityRecoveryRepository) CreateSession(_ context.Context, in identity.LoginSession) (identity.Session, error) {
	if in.Reauthentication != nil || in.Profile.Key != r.session.Key || in.Session.Key != r.session.Key || in.SecurityRevision != 1 || len(in.Session.RefreshCiphertext) == 0 {
		return identity.Session{}, identity.ErrTransaction
	}
	r.created++
	saved := in.Session
	saved.Account = r.session.Account
	r.session = saved
	return saved, nil
}

func TestManagedSecurityMountedRetainedCookieRecovery(t *testing.T) {
	for _, reason := range []string{"revoked", "idle_expired"} {
		t.Run(reason, func(t *testing.T) {
			o, original, provider, _ := securityEntryFixture(t)
			if reason == "revoked" {
				original.session.Revoked = true
			} else {
				original.session.IdleExpiresAt = time.Now().Add(-time.Second)
			}
			oldSession := original.session
			oldCookie := &http.Cookie{Name: "lb_session", Value: "original-token", HttpOnly: true, Secure: true, Expires: oldSession.AccessExpiresAt}
			if !time.Now().Before(oldCookie.Expires) {
				t.Fatal("fixture cookie already expired in the browser")
			}
			repo := &securityRecoveryRepository{&mountedSecurityRepository{securityEntryRepository: original}}
			managed := &securityRecoveryProvider{&mountedSecurityProvider{securityEntryProvider: provider, callbackKey: oldSession.Key}}
			cipher, err := identity.NewTokenCipher(make([]byte, 32))
			if err != nil {
				t.Fatal(err)
			}
			o.Service, err = identity.NewService(identity.Config{Issuer: oldSession.Key.Issuer, AllowedOrigin: o.FrontendOrigin}, managed, repo, cipher)
			if err != nil {
				t.Fatal(err)
			}
			router := New(Options{Identity: o})
			assertSecurityRefusal(t, notificationLoginRequest(router, "/auth/security", oldCookie), http.StatusUnauthorized)
			if len(repo.transactions) != 0 || repo.created != 0 || managed.exchanges != 0 {
				t.Fatal("invalid presented session reached login creation")
			}
			validated := len(managed.validated)
			login := notificationLoginRequest(router, "/auth/login?"+url.Values{"return_to": {"/account/security"}}.Encode(), oldCookie)
			if login.Code != http.StatusSeeOther || len(repo.transactions) != 1 || len(managed.validated) != validated || repo.created != 0 {
				t.Fatal("ordinary login tried to authenticate or replace the old session")
			}
			tx := repo.transactions[0]
			if tx.ReturnPath != "/account/security" || tx.Reauthentication != nil || repo.session.ID != oldSession.ID || repo.session.Generation != oldSession.Generation {
				t.Fatal("ordinary login changed the original session or return path")
			}
			cookies := login.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != "lb_login" || !cookies[0].HttpOnly || !cookies[0].Secure {
				t.Fatal("ordinary login changed the retained session cookie")
			}
			location, err := url.Parse(login.Header().Get("Location"))
			if err != nil || location.Scheme != "https" || location.Host != "identity.example" || location.Path != "/authorize" || location.Query().Get("state") != managed.authorization.State {
				t.Fatal("ordinary login lost the hosted transaction redirect")
			}
			callbackPath := "/auth/callback?" + url.Values{"state": {managed.authorization.State}, "code": {"local-code"}}.Encode()
			callback := notificationLoginRequest(router, callbackPath, oldCookie, cookies[0])
			if callback.Code != http.StatusSeeOther || callback.Header().Get("Location") != o.FrontendOrigin+"/account/security" || repo.consumed != 1 || repo.created != 1 || managed.exchanges != 1 || len(repo.transactions) != 0 {
				t.Fatal("ordinary callback did not restore the fixed security destination")
			}
			current := callback.Result().Cookies()
			if len(current) != 2 || current[0].Name != "lb_login" || current[0].MaxAge >= 0 || current[1].Name != "lb_session" || current[1].Value != "replacement-token" || !current[1].HttpOnly || !current[1].Secure || !time.Now().Before(current[1].Expires) {
				t.Fatal("callback did not replace only after validated completion")
			}
			if repo.session.ID == oldSession.ID || repo.session.Key != oldSession.Key || repo.session.Revoked || !time.Now().Before(repo.session.IdleExpiresAt) {
				t.Fatal("callback reused stale session authority")
			}
			assertSecurityRefusal(t, notificationLoginRequest(router, "/auth/security", oldCookie), http.StatusUnauthorized)
			entry := notificationLoginRequest(router, "/auth/security", current[1])
			if entry.Code != http.StatusSeeOther || len(repo.transactions) != 1 || repo.transactions[0].ReturnPath != "/account/security" {
				t.Fatal("restored session could not begin bound security entry")
			}
			binding := repo.transactions[0].Reauthentication
			if binding == nil || *binding != (identity.ReauthenticationBinding{SessionID: repo.session.ID, Generation: repo.session.Generation, Key: repo.session.Key}) || binding.SessionID == oldSession.ID {
				t.Fatal("security entry did not bind the restored current session")
			}
		})
	}
}
