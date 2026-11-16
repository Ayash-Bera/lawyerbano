package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/lestrrat-go/jwx/v2/jwa"
	"github.com/lestrrat-go/jwx/v2/jwk"
	"github.com/lestrrat-go/jwx/v2/jwt"
)

type diskTestJournal struct {
	mu        sync.Mutex
	directory string
}

func (j *diskTestJournal) Record(_ context.Context, e recovery.Evidence) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	p := filepath.Join(j.directory, e.OperationID+"-"+e.Stage)
	if old, err := os.ReadFile(p); err == nil {
		if string(old) != string(b) {
			return recovery.ErrConflict
		}
		return nil
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
func (j *diskTestJournal) Verify(_ context.Context, _ int64, evidence []recovery.Evidence) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	files, err := os.ReadDir(j.directory)
	if err != nil || len(files) != len(evidence) {
		return recovery.ErrHeld
	}
	for _, e := range evidence {
		b, err := os.ReadFile(filepath.Join(j.directory, e.OperationID+"-"+e.Stage))
		if err != nil {
			return err
		}
		want, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if string(b) != string(want) {
			return recovery.ErrHeld
		}
	}
	return nil
}

func TestDisposableManagedHTTPJourney(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	journal := &diskTestJournal{directory: t.TempDir()}
	repository := db.NewIdentityStore(pool, journal)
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
	var providerServer *httptest.Server
	token := func(audience, nonce string) string {
		b := jwt.NewBuilder().Issuer(providerServer.URL+"/").Subject("auth0|http-learner").Audience([]string{audience}).IssuedAt(time.Now().Add(-time.Second)).Expiration(time.Now().Add(90*time.Second)).JwtID(uuid.NewString()).Claim("email", "http-learner@example.test").Claim("email_verified", true)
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
	providerServer = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				if r.Form.Get("code") != "local-code" || base64.RawURLEncoding.EncodeToString(hash[:]) != challenge.Load() {
					http.Error(w, "bad code proof", 401)
					return
				}
				id = token("local-client", nonce.Load().(string))
			} else {
				if r.Form.Get("grant_type") != "refresh_token" || r.Form.Get("refresh_token") != "local-refresh" {
					http.Error(w, "bad refresh", 401)
					return
				}
				refresh = "local-rotated-refresh"
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": token("local-api", ""), "refresh_token": refresh, "id_token": id, "token_type": "Bearer"})
		case "/api/v2/users/auth0|http-learner":
			if lookupDown.Load() {
				http.Error(w, "lookup unavailable", 503)
				return
			}
			if r.Header.Get("Authorization") != "Bearer local-management" {
				http.Error(w, "bad management credential", 401)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"user_id": "auth0|http-learner", "blocked": false})
		default:
			http.NotFound(w, r)
		}
	}))
	defer providerServer.Close()
	provider, err := identity.NewAuth0(ctx, identity.ProviderConfig{Issuer: providerServer.URL + "/", ClientID: "local-client", ClientSecret: "local-secret", Audience: "local-api", RedirectURL: "http://127.0.0.1:8080/auth/callback", ManagementClientID: "management", ManagementClientSecret: "local-management-secret", ManagementAudience: "https://canonical.auth0.com/api/v2/"}, providerServer.Client())
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := identity.NewTokenCipher([]byte(strings.Repeat("x", 32)))
	if err != nil {
		t.Fatal(err)
	}
	service, err := identity.NewService(identity.Config{Issuer: providerServer.URL + "/", AllowedOrigin: "http://127.0.0.1:3104"}, provider, repository, cipher)
	if err != nil {
		t.Fatal(err)
	}
	store := db.NewStore(pool, []byte(strings.Repeat("y", 32)))
	identityOptions := &IdentityOptions{Service: service, Accounts: repository, Catalogue: repository, FrontendOrigin: "http://127.0.0.1:3104"}
	router := New(Options{Catalog: store, Leads: store, Ready: pool.Ping, Origins: []string{"http://127.0.0.1:3104"}, Identity: identityOptions})
	var cookie *http.Cookie
	csrf := ""
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Origin", "http://127.0.0.1:3104")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", uuid.NewString())
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	start := request("GET", "/auth/login?return_to=/staff/students", "")
	if start.Code != 303 {
		t.Fatalf("login entry: %d %s", start.Code, start.Body.String())
	}
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	nonce.Store(location.Query().Get("nonce"))
	challenge.Store(location.Query().Get("code_challenge"))
	cookie = start.Result().Cookies()[0]
	callbackPath := "/auth/callback?state=" + url.QueryEscape(location.Query().Get("state")) + "&code=local-code"
	callback := request("GET", callbackPath, "")
	if callback.Code != 303 || callback.Header().Get("Location") != "http://127.0.0.1:3104/account/complete-profile" {
		t.Fatalf("callback: %d %s", callback.Code, callback.Body.String())
	}
	for _, c := range callback.Result().Cookies() {
		if c.Name == "lb_session" {
			cookie = c
		}
	}
	if cookie.Name != "lb_session" || !cookie.HttpOnly {
		t.Fatal("managed session cookie absent")
	}
	readMe := func(w *httptest.ResponseRecorder) (models.Account, meSession) {
		var body struct {
			Data struct {
				Account models.Account `json:"account"`
				Session meSession      `json:"session"`
			} `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("me response: %d %s", w.Code, w.Body.String())
		}
		return body.Data.Account, body.Data.Session
	}
	a, session := readMe(request("GET", "/v1/me", ""))
	csrf = session.CSRFToken
	if a.Role != "student" || a.ProfileComplete {
		t.Fatal("public login escalated or invented profile")
	}
	if w := request("GET", "/v1/staff/students", ""); w.Code != 403 {
		t.Fatal("student staff route allowed", w.Code)
	}
	a, session = readMe(request("PATCH", "/v1/me/profile", fmt.Sprintf(`{"name":"HTTP Learner","phone":"+919876543214","expected_revision":%d}`, a.Revision)))
	csrf = session.CSRFToken
	if !a.ProfileComplete {
		t.Fatal("profile not persisted")
	}
	runPurchaseHTTPJourney(t, ctx, ownerURL, pool, repository, journal, identityOptions, cookie, csrf, a.ID)
	if _, err := repository.Bootstrap(ctx, a.ID, uuid.NewString()); err != nil {
		t.Fatal("operator bootstrap", err)
	}
	if w := request("GET", "/v1/staff/students", ""); w.Code != 200 {
		t.Fatalf("staff read after bootstrap: %d %s", w.Code, w.Body.String())
	}
	created := request("POST", "/v1/staff/courses", `{"slug":"local-http-course","title":"Local HTTP course","summary":"Local protocol test","description":"Local test content only","image_url":"","content_approval_ref":"local-test-only","reason":"Create local fixture"}`)
	var receipt struct {
		Data models.OperationStatus `json:"data"`
	}
	if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &receipt) != nil || receipt.Data.ResourceID == "" {
		t.Fatalf("catalogue creation: %d %s", created.Code, created.Body.String())
	}
	if w := request("GET", "/v1/operations/"+receipt.Data.OperationID, ""); w.Code != 200 {
		t.Fatalf("catalogue receipt lookup: %d %s", w.Code, w.Body.String())
	}
	if w := request("GET", "/v1/operations/"+uuid.NewString(), ""); w.Code != 404 {
		t.Fatalf("unknown receipt lookup: %d %s", w.Code, w.Body.String())
	}
	if w := request("GET", "/v1/staff/courses/"+receipt.Data.ResourceID, ""); w.Code != 200 {
		t.Fatalf("catalogue protected read: %d %s", w.Code, w.Body.String())
	}
	if w := request("POST", "/v1/staff/courses/"+receipt.Data.ResourceID+"/publication", `{"published":true,"expected_revision":1,"reason":"Publish local fixture"}`); w.Code != 200 {
		t.Fatalf("catalogue publication: %d %s", w.Code, w.Body.String())
	}
	if w := request("GET", "/v1/courses/local-http-course", ""); w.Code != 200 {
		t.Fatalf("confirmed public course: %d %s", w.Code, w.Body.String())
	}
	if w := request("PATCH", "/v1/staff/accounts/"+uuid.NewString()+"/status", `{"blocked":true,"expected_revision":1,"reason":"unknown account"}`); w.Code != 404 {
		t.Fatalf("unknown target must be terminal: %d %s", w.Code, w.Body.String())
	}
	if err := repository.CheckHistory(ctx); err != nil {
		t.Fatal("unknown target held account access", err)
	}
	oldCookie := cookie
	refresh := request("POST", "/auth/refresh", `{}`)
	_, session = readMe(refresh)
	csrf = session.CSRFToken
	if len(refresh.Result().Cookies()) != 1 {
		t.Fatal("rotation cookie absent")
	}
	cookie = refresh.Result().Cookies()[0]
	if cookie.Value == oldCookie.Value || exchanges.Load() != 2 {
		t.Fatal("SDK exchange did not rotate binding")
	}
	current := cookie
	cookie = oldCookie
	if w := request("GET", "/v1/me", ""); w.Code != 401 {
		t.Fatal("retired binding accepted", w.Code)
	}
	cookie = current
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	if _, err := owner.Exec(ctx, "UPDATE app.identity_security SET checked_at=now()-interval '6 minutes'"); err != nil {
		t.Fatal(err)
	}
	lookupDown.Store(true)
	if w := request("GET", "/v1/me", ""); w.Code != 503 {
		t.Fatal("stale lookup outage allowed", w.Code)
	}
	if w := request("POST", "/auth/logout", `{}`); w.Code != 200 {
		t.Fatalf("local logout during provider outage: %d %s", w.Code, w.Body.String())
	}
	if w := request("GET", "/v1/me", ""); w.Code != 401 {
		t.Fatal("logged-out binding accepted", w.Code)
	}
	if err := repository.CheckHistory(ctx); err != nil {
		t.Fatal("HTTP journey receipt mismatch", err)
	}
}
