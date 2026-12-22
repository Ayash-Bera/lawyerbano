package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jwt"
)

type localJournalProbe struct {
	*diskTestJournal
	verifications atomic.Int32
	failures      atomic.Int32
}

func (j *localJournalProbe) Verify(ctx context.Context, epoch int64, evidence []recovery.Evidence) error {
	j.verifications.Add(1)
	err := j.diskTestJournal.Verify(ctx, epoch, evidence)
	if err != nil {
		j.failures.Add(1)
	}
	return err
}

type managedTLSFixture struct {
	server     *httptest.Server
	nonce      *atomic.Value
	challenge  *atomic.Value
	lookupDown *atomic.Bool
	exchanges  *atomic.Int32
	grants     *localBrowserGrants
}

func newManagedTLSFixture(t *testing.T) *managedTLSFixture {
	return newManagedTLSFixtureGuarded(t, nil)
}

func newManagedTLSFixtureGuarded(t *testing.T, settled *atomic.Bool) *managedTLSFixture {
	t.Helper()
	return newManagedTLSFixtureIdentity(t, settled, "auth0|http-learner", "http-learner@example.test")
}

func newManagedTLSFixtureIdentity(t *testing.T, settled *atomic.Bool, subject, email string) *managedTLSFixture {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key, err := jwk.FromRaw(private)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, "http-fixture"); err != nil {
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
	var nonce, challenge atomic.Value
	var lookupDown atomic.Bool
	var exchanges atomic.Int32
	grants := newLocalBrowserGrants()
	var providerServer *httptest.Server
	token := func(audience, nonce string) string {
		b := jwt.NewBuilder().Issuer(providerServer.URL+"/").Subject(subject).Audience([]string{audience}).IssuedAt(time.Now().Add(-time.Second)).Expiration(time.Now().Add(90*time.Second)).JwtID(uuid.NewString()).Claim("email", email).Claim("email_verified", true)
		if nonce != "" {
			b = b.Claim("nonce", nonce)
		}
		v, err := b.Build()
		if err != nil {
			t.Error(err)
			return ""
		}
		signed, err := jwt.Sign(v, jwt.WithKey(jwa.RS256, key))
		if err != nil {
			t.Error(err)
			return ""
		}
		return string(signed)
	}
	tlsFixture := newLocalManagedTLS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/jwks.json":
			json.NewEncoder(w).Encode(keys)
		case "/oauth/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", 400)
				return
			}
			if r.Form.Get("grant_type") == "client_credentials" {
				if r.Form.Get("audience") != "https://canonical.auth0.com/api/v2/" {
					http.Error(w, "bad audience", 401)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"access_token": "local-management", "token_type": "Bearer", "expires_in": 600})
				return
			}
			exchanges.Add(1)
			id := ""
			refresh := "local-refresh"
			if r.Form.Get("grant_type") == "authorization_code" {
				hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
				code := r.Form.Get("code")
				var loginNonce string
				if code == "local-code" {
					if base64.RawURLEncoding.EncodeToString(hash[:]) != challenge.Load() {
						http.Error(w, "bad code proof", 401)
						return
					}
					loginNonce, _ = nonce.Load().(string)
				} else {
					var ok bool
					loginNonce, ok = grants.consumeCode(code, base64.RawURLEncoding.EncodeToString(hash[:]))
					if !ok {
						http.Error(w, "bad code proof", 401)
						return
					}
				}
				id = token("local-client", loginNonce)
			} else {
				if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "local-refresh" {
					http.Error(w, "bad refresh", 401)
					return
				}
				refresh = "local-rotated-refresh"
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": token("local-api", ""), "refresh_token": refresh, "id_token": id, "token_type": "Bearer"})
		case "/api/v2/users/" + subject:
			if lookupDown.Load() {
				http.Error(w, "lookup unavailable", 503)
				return
			}
			if r.Header.Get("Authorization") != "Bearer local-management" {
				http.Error(w, "bad management credential", 401)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"user_id": subject, "blocked": false})
		default:
			http.NotFound(w, r)
		}
	}))
	providerServer = tlsFixture.server
	t.Cleanup(func() {
		if settled != nil && !settled.Load() {
			t.Log("local fixture TLS cleanup withheld: main server settlement debt")
			return
		}
		if !tlsFixture.closeWithin(10 * time.Second) {
			if settled != nil {
				settled.Store(false)
			}
			t.Error("local fixture TLS cleanup settlement debt")
		}
	})
	return &managedTLSFixture{server: providerServer, nonce: &nonce, challenge: &challenge, lookupDown: &lookupDown, exchanges: &exchanges, grants: grants}
}
