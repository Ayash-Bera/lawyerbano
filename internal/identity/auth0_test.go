package identity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jwt"
)

type oidcFixture struct {
	server             *httptest.Server
	key                jwk.Key
	mode               string
	nonce              string
	managementAudience string
	exchanges          atomic.Int32
	last               url.Values
}

func newOIDCFixture(t *testing.T) *oidcFixture {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key, err := jwk.FromRaw(private)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, "local-key"); err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.AlgorithmKey, jwa.RS256); err != nil {
		t.Fatal(err)
	}
	public, err := jwk.PublicKeyOf(key)
	if err != nil {
		t.Fatal(err)
	}
	keys := jwk.NewSet()
	if err := keys.AddKey(public); err != nil {
		t.Fatal(err)
	}
	f := &oidcFixture{key: key, nonce: "nonce", managementAudience: "https://tenant.eu.auth0.com/api/v2/"}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/jwks.json":
			_ = json.NewEncoder(w).Encode(keys)
		case "/oauth/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") == "client_credentials" {
				if r.Form.Get("audience") != f.managementAudience {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"invalid_target"}`))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "local-management", "token_type": "Bearer", "expires_in": 600})
				return
			}
			f.exchanges.Add(1)
			f.last = r.Form
			if f.mode == "unavailable" {
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"error":"local secret must not escape"}`))
				return
			}
			idAudience, nonce, subject := "local-client", f.nonce, "auth0|learner"
			if f.mode == "id-audience" {
				idAudience = "another-client"
			}
			if f.mode == "nonce" {
				nonce = "another-nonce"
			}
			if f.mode == "subject" {
				subject = "auth0|another"
			}
			idExpiry := time.Now().Add(time.Minute)
			if f.mode == "id-expired" {
				idExpiry = time.Now().Add(-time.Second)
			}
			id := f.token(t, idAudience, subject, nonce, idExpiry)
			if f.mode == "missing-id" {
				id = ""
			}
			if r.Form.Get("grant_type") == "refresh_token" {
				id = ""
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": f.token(t, "local-api", "auth0|learner", "", time.Now().Add(15*time.Minute)), "id_token": id, "refresh_token": "local-rotated", "token_type": "Bearer"})
		case "/api/v2/users/auth0|learner":
			if r.Header.Get("Authorization") != "Bearer local-management" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if f.mode == "deleted" {
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"statusCode":404,"error":"Not Found"}`))
				return
			}
			if f.mode == "rate-limit" {
				w.WriteHeader(429)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"user_id": "auth0|learner", "blocked": f.mode == "blocked", "last_password_reset": "2026-01-01T00:00:00Z"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *oidcFixture) token(t *testing.T, audience, subject, nonce string, expiry time.Time) string {
	t.Helper()
	b := jwt.NewBuilder().Issuer(f.server.URL+"/").Subject(subject).Audience([]string{audience}).IssuedAt(time.Now().Add(-time.Second)).Expiration(expiry).Claim("email", "learner@example.test").Claim("email_verified", true).Claim("name", "Local Learner")
	if nonce != "" {
		b = b.Claim("nonce", nonce)
	}
	token, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := jwt.Sign(token, jwt.WithKey(jwa.RS256, f.key))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

func (f *oidcFixture) provider(t *testing.T) *Auth0 {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p, err := NewAuth0(ctx, f.config(), f.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *oidcFixture) config() ProviderConfig {
	return ProviderConfig{Issuer: f.server.URL + "/", ClientID: "local-client", ClientSecret: "local-test-secret", Audience: "local-api", RedirectURL: "https://app.example.test/auth/callback", ManagementClientID: "local-management-client", ManagementClientSecret: "local-management-secret", ManagementAudience: f.managementAudience}
}

func TestAuth0ManagementAudienceValidation(t *testing.T) {
	f := newOIDCFixture(t)
	for _, audience := range []string{"", "tenant.eu.auth0.com/api/v2/", "http://tenant.eu.auth0.com/api/v2/", "https://tenant.eu.auth0.com/", "https://tenant.eu.auth0.com/api/v2", "https://tenant.eu.auth0.com/api/v2/?", "https://tenant.eu.auth0.com/api/v2/?query=1", "https://tenant.eu.auth0.com/api/v2/#fragment", "https://user@tenant.eu.auth0.com/api/v2/", "https://tenant.eu.auth0.com/api/%76%32/"} {
		t.Run(audience, func(t *testing.T) {
			config := f.config()
			config.ManagementAudience = audience
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if _, err := NewAuth0(ctx, config, f.server.Client()); !errors.Is(err, ErrConfiguration) {
				t.Fatalf("invalid audience configuration accepted: %v", err)
			}
		})
	}
}

func TestAuth0ManagementUsesCanonicalAudienceOnIssuerDomain(t *testing.T) {
	f := newOIDCFixture(t)
	for _, canonical := range []bool{false, true} {
		config := f.config()
		if !canonical {
			config.ManagementAudience = config.Issuer + "api/v2/"
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		provider, err := NewAuth0(ctx, config, f.server.Client())
		if err != nil {
			t.Fatal(err)
		}
		state, err := provider.Security(ctx, Key{Issuer: config.Issuer, Subject: "auth0|learner"})
		if canonical {
			if err != nil || !state.Exists {
				t.Fatalf("canonical audience rejected: %v", err)
			}
		} else if !errors.Is(err, ErrProviderUnavailable) {
			t.Fatalf("derived audience accepted: %v", err)
		}
	}
}

func TestAuth0CodeFlow(t *testing.T) {
	f := newOIDCFixture(t)
	p := f.provider(t)
	address, err := p.AuthorizationURL(Authorization{State: "state", Nonce: "nonce", Verifier: strings.Repeat("v", 43)})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(address)
	for key, want := range map[string]string{"state": "state", "nonce": "nonce", "code_challenge_method": "S256", "response_type": "code", "audience": "local-api", "scope": "openid profile email offline_access"} {
		if u.Query().Get(key) != want {
			t.Errorf("wrong %s", key)
		}
	}
	if u.Query().Get("code_challenge") == "" || u.Query().Has("code_verifier") {
		t.Fatal("PKCE verifier exposed or challenge absent")
	}
	for _, mode := range []string{"", "nonce", "id-audience", "subject", "missing-id", "id-expired"} {
		t.Run(mode, func(t *testing.T) {
			f.mode = mode
			tokens, err := p.Exchange(context.Background(), "code", strings.Repeat("v", 43), "nonce")
			if mode == "" {
				if err != nil || tokens.Profile.Key.Subject != "auth0|learner" || !tokens.Profile.EmailVerified {
					t.Fatalf("exchange rejected: %v", err)
				}
				if f.last.Get("code_verifier") != strings.Repeat("v", 43) {
					t.Fatal("PKCE missing")
				}
			} else if err == nil {
				t.Fatal("invalid identity accepted")
			}
		})
	}
}

func TestAuth0AccessTrustBoundaries(t *testing.T) {
	f := newOIDCFixture(t)
	p := f.provider(t)
	for _, scenario := range []string{"issuer", "signature", "algorithm", "missing-iat", "missing-exp", "future-iat"} {
		t.Run(scenario, func(t *testing.T) {
			b := jwt.NewBuilder().Issuer(f.server.URL + "/").Subject("auth0|learner").Audience([]string{"local-api"})
			if scenario != "missing-iat" {
				issued := time.Now().Add(-time.Second)
				if scenario == "future-iat" {
					issued = time.Now().Add(time.Minute)
				}
				b = b.IssuedAt(issued)
			}
			if scenario != "missing-exp" {
				b = b.Expiration(time.Now().Add(time.Minute))
			}
			if scenario == "issuer" {
				b = b.Issuer("https://another.example/")
			}
			token, err := b.Build()
			if err != nil {
				t.Fatal(err)
			}
			var key any = f.key
			algorithm := jwa.RS256
			if scenario == "signature" {
				private, err := rsa.GenerateKey(rand.Reader, 2048)
				if err != nil {
					t.Fatal(err)
				}
				key = private
			}
			if scenario == "algorithm" {
				algorithm = jwa.HS256
				key = []byte("local-test-hmac-key")
			}
			raw, err := jwt.Sign(token, jwt.WithKey(algorithm, key))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.ValidateAccess(context.Background(), string(raw)); !errors.Is(err, ErrInvalidToken) {
				t.Fatalf("unsafe access token accepted: %v", err)
			}
		})
	}
}

func TestAuth0AccessValidation(t *testing.T) {
	f := newOIDCFixture(t)
	p := f.provider(t)
	for _, tt := range []struct {
		name, audience, subject string
		expiry                  time.Time
		valid                   bool
	}{{"valid", "local-api", "auth0|learner", time.Now().Add(time.Minute), true}, {"wrong-audience", "other", "auth0|learner", time.Now().Add(time.Minute), false}, {"expired", "local-api", "auth0|learner", time.Now().Add(-time.Second), false}, {"missing-subject", "local-api", "", time.Now().Add(time.Minute), false}} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := p.ValidateAccess(context.Background(), f.token(t, tt.audience, tt.subject, "", tt.expiry))
			if (err == nil) != tt.valid {
				t.Fatalf("valid=%t error=%v", tt.valid, err)
			}
		})
	}
	if _, err := p.ValidateAccess(context.Background(), "not-a-jwt"); !errors.Is(err, ErrInvalidToken) {
		t.Fatal("malformed token accepted")
	}
}

func TestAuth0RefreshNeverRetries(t *testing.T) {
	f := newOIDCFixture(t)
	p := f.provider(t)
	f.mode = "unavailable"
	_, err := p.Refresh(context.Background(), "local-refresh")
	if err == nil || strings.Contains(err.Error(), "local secret") || f.exchanges.Load() != 1 {
		t.Fatalf("unsafe error/retry: calls=%d", f.exchanges.Load())
	}
	f.mode = ""
	tokens, err := p.Refresh(context.Background(), "local-refresh")
	if err != nil || tokens.RefreshToken != "local-rotated" || f.last.Get("grant_type") != "refresh_token" {
		t.Fatalf("refresh rejected: %v", err)
	}
}

func TestAuth0SecurityLookup(t *testing.T) {
	f := newOIDCFixture(t)
	p := f.provider(t)
	for _, mode := range []string{"", "blocked", "deleted", "rate-limit"} {
		t.Run(mode, func(t *testing.T) {
			f.mode = mode
			state, err := p.Security(context.Background(), Key{Issuer: f.server.URL + "/", Subject: "auth0|learner"})
			if mode == "rate-limit" {
				if !errors.Is(err, ErrProviderUnavailable) {
					t.Fatal("rate limit accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if state.Exists != (mode != "deleted") || state.Blocked != (mode == "blocked") {
				t.Fatal("wrong security state")
			}
			if mode == "" && state.PasswordReset != "2026-01-01T00:00:00Z" {
				t.Fatal("password reset epoch lost")
			}
		})
	}
}

func TestManagedLoginUsesSDKAndSessionBinding(t *testing.T) {
	f := newOIDCFixture(t)
	s, r, _, _ := serviceFixture(t)
	s.provider = f.provider(t)
	s.config.Issuer = f.server.URL + "/"
	s.now = time.Now
	r.snapshot.CheckedAt = time.Now()
	start, err := s.Begin(context.Background(), "/account/complete-profile")
	if err != nil {
		t.Fatal(err)
	}
	address, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.nonce = address.Query().Get("nonce")
	result, err := s.Complete(context.Background(), address.Query().Get("state"), start.BrowserToken, "local-code", "")
	if err != nil {
		t.Fatalf("managed code flow: %v", err)
	}
	auth, err := s.Authenticate(context.Background(), result.AccessToken)
	if err != nil || auth.Session.Account.ID != "account" || auth.Claims.Key.Issuer != f.server.URL+"/" {
		t.Fatalf("managed session binding: %v", err)
	}
	if result.ReturnPath != "/account/complete-profile" {
		t.Fatal("profile completion return lost")
	}
}
