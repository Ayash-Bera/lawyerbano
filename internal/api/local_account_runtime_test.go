package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func localAccountDatabase(raw, role string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "postgres" || u.Host != "127.0.0.1:55488" || u.Path != "/lawyerbano_test" || u.User == nil || u.User.Username() != role || u.Fragment != "" || u.RawPath != "" || u.Opaque != "" {
		return false
	}
	password, ok := u.User.Password()
	if !ok || password == "" {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	return err == nil && len(q) == 1 && len(q["sslmode"]) == 1 && q.Get("sslmode") == "disable"
}

func newLocalAccountHandler(t *testing.T, settled *atomic.Bool) http.Handler {
	t.Helper()
	owner, runtime := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if !localAccountDatabase(owner, "lawyerbano_owner") || !localAccountDatabase(runtime, "lawyerbano_app") {
		t.Fatal("requires the separate local test database and both expected roles")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, owner); err != nil {
		t.Fatal("local test database migration failed")
	}
	pool, err := db.Open(ctx, runtime)
	if err != nil {
		t.Fatal("local test database connection failed")
	}
	t.Cleanup(func() {
		if settled != nil && !settled.Load() {
			t.Log("local fixture pool cleanup withheld: settlement debt")
			return
		}
		pool.Close()
	})
	ownerConn, err := pgx.Connect(ctx, owner)
	if err != nil {
		t.Fatal("local fixture owner connection failed")
	}
	t.Cleanup(func() {
		if settled != nil && !settled.Load() {
			t.Log("local fixture owner cleanup withheld: settlement debt")
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := ownerConn.Close(cleanup); err != nil {
			t.Error("close local fixture owner", err)
		}
	})
	var fixtureHeld bool
	if err := ownerConn.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&fixtureHeld); err != nil {
		t.Fatal("local fixture recovery state unavailable")
	}
	t.Cleanup(func() {
		if settled != nil && !settled.Load() {
			t.Log("local fixture recovery cleanup withheld: settlement debt")
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := ownerConn.Exec(cleanup, "TRUNCATE app.accounts,app.identity_security,app.security_operations CASCADE"); err != nil {
			t.Error("isolate local account fixture", err)
		}
		if _, err := ownerConn.Exec(cleanup, "UPDATE app.recovery_barrier SET held=$1 WHERE singleton", fixtureHeld); err != nil {
			t.Error("restore local fixture recovery hold", err)
		}
	})
	if _, err := ownerConn.Exec(ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal("local fixture recovery bootstrap failed")
	}
	journalDir, err := os.MkdirTemp("", "lawyerbano-local-account-journal-")
	if err != nil {
		t.Fatal("local fixture journal directory unavailable")
	}
	journal := &localJournalProbe{diskTestJournal: &diskTestJournal{directory: journalDir}}
	repository := db.NewIdentityStore(pool, journal)
	fixture := newManagedTLSFixtureGuarded(t, settled)
	transport, ok := fixture.server.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatal("local fixture TLS transport unavailable")
	}
	transport = transport.Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = transport.TLSClientConfig.Clone()
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	fixtureAddr := fixture.server.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != fixtureAddr {
			return nil, errors.New("non-fixture destination refused")
		}
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", fixtureAddr)
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	issuer := fixture.server.URL + "/"
	provider, err := identity.NewAuth0(t.Context(), identity.ProviderConfig{Issuer: issuer, ClientID: "local-client", ClientSecret: "local-secret", Audience: "local-api", RedirectURL: localAccountAPI + "/auth/callback", ManagementClientID: "management", ManagementClientSecret: "local-management-secret", ManagementAudience: "https://canonical.auth0.com/api/v2/"}, client)
	if err != nil {
		t.Fatal("local fixture provider initialization failed")
	}
	cipher, err := identity.NewTokenCipher([]byte(strings.Repeat("x", 32)))
	if err != nil {
		t.Fatal("local fixture cipher initialization failed")
	}
	service, err := identity.NewService(identity.Config{Issuer: issuer, AllowedOrigin: localAccountFrontend}, localBrowserProvider{Provider: provider, issuer: issuer}, repository, cipher)
	if err != nil {
		t.Fatal("local fixture identity initialization failed")
	}
	store := db.NewStore(pool, []byte(strings.Repeat("y", 32)))
	options := &IdentityOptions{Service: service, Accounts: repository, Catalogue: repository, FrontendOrigin: localAccountFrontend}
	if err := repository.CheckHistory(ctx); err != nil {
		t.Fatalf("local fixture identity recovery unavailable: journal_verify_calls=%d journal_verify_failures=%d", journal.verifications.Load(), journal.failures.Load())
	}
	options.SetReady(true)
	router := New(Options{Catalog: store, Leads: store, Ready: pool.Ping, Origins: []string{localAccountFrontend}, Identity: options})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__test/authorize" {
			fixture.grants.serve(w, r)
			return
		}
		router.ServeHTTP(w, r)
	})
}

func TestLocalAccountBrowserRuntime(t *testing.T) {
	if os.Getenv("TEST_LOCAL_ACCOUNT_BROWSER") != "1" {
		t.Skip("opt-in synthetic account browser runtime")
	}
	settled := &atomic.Bool{}
	settled.Store(true)
	handler := newLocalAccountHandler(t, settled)
	listener, err := net.Listen("tcp4", "127.0.0.1:48187")
	if err != nil {
		t.Fatal("local account API port unavailable")
	}
	defer listener.Close()
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	settled.Store(false)
	t.Log("synthetic account runtime starting on 127.0.0.1:48187; separate local test database only")
	ok, err := runLocalAccountServer(ctx, server, listener, 10*time.Second, nil)
	settled.Store(ok)
	if err != nil {
		t.Fatal(err)
	}
}

func TestLocalAccountHTTPJourney(t *testing.T) {
	if os.Getenv("TEST_LOCAL_ACCOUNT_JOURNEY") != "1" {
		t.Skip("opt-in synthetic account HTTP journey")
	}
	h := newLocalAccountHandler(t, nil)
	request := func(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, localAccountAPI+path, strings.NewReader(body))
		r.Header.Set("Origin", localAccountFrontend)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	begin := func() (*http.Cookie, *url.URL) {
		t.Helper()
		start := request("GET", "/auth/login?return_to=/account&screen_hint=signup", "")
		if start.Code != 303 || len(start.Result().Cookies()) != 1 {
			t.Fatal("login did not start a browser-bound transaction")
		}
		transaction := start.Result().Cookies()[0]
		address, err := url.Parse(start.Header().Get("Location"))
		if err != nil || address.Scheme+"://"+address.Host != localAccountAPI || address.Path != "/__test/authorize" {
			t.Fatal("unexpected local authorization target")
		}
		page := request("GET", address.RequestURI(), "")
		if page.Code != 200 {
			t.Fatal("local authorization page unavailable")
		}
		marker := `name="ticket" value="`
		_, rest, found := strings.Cut(page.Body.String(), marker)
		if !found {
			t.Fatal("local authorization ticket absent")
		}
		ticket, _, found := strings.Cut(rest, `"`)
		if !found {
			t.Fatal("invalid local authorization ticket")
		}
		form := url.Values{"ticket": {ticket}}.Encode()
		r := httptest.NewRequest("POST", localAccountAPI+"/__test/authorize", strings.NewReader(form))
		r.Header.Set("Origin", localAccountAPI)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		authorize := httptest.NewRecorder()
		h.ServeHTTP(authorize, r)
		if authorize.Code != 303 {
			t.Fatal("synthetic authorization did not continue")
		}
		callback, err := url.Parse(authorize.Header().Get("Location"))
		if err != nil || callback.Scheme+"://"+callback.Host != localAccountAPI || callback.Path != "/auth/callback" {
			t.Fatal("invalid callback target")
		}
		return transaction, callback
	}
	transaction, callback := begin()
	wrongState := *callback
	wrongQuery := wrongState.Query()
	wrongQuery.Set("state", "invalid")
	wrongState.RawQuery = wrongQuery.Encode()
	for _, denied := range []*httptest.ResponseRecorder{
		request("GET", wrongState.RequestURI(), "", transaction),
		request("GET", callback.RequestURI(), ""),
	} {
		for _, c := range denied.Result().Cookies() {
			if c.Name == "lb_session" && c.MaxAge >= 0 {
				t.Fatal("invalid callback issued a session")
			}
		}
	}
	transaction, callback = begin()
	completed := request("GET", callback.RequestURI(), "", transaction)
	if completed.Code != 303 || !strings.HasPrefix(completed.Header().Get("Location"), localAccountFrontend+"/account/complete-profile") {
		t.Fatal("real callback did not reach profile continuation")
	}
	var session *http.Cookie
	for _, c := range completed.Result().Cookies() {
		if c.Name == "lb_session" {
			session = c
		}
	}
	if session == nil || !session.HttpOnly {
		t.Fatal("real session cookie absent")
	}
	replay := request("GET", callback.RequestURI(), "", transaction)
	for _, c := range replay.Result().Cookies() {
		if c.Name == "lb_session" && c.MaxAge >= 0 {
			t.Fatal("callback replay issued a session")
		}
	}
	me := request("GET", "/v1/me", "", session)
	var body struct {
		Data struct {
			Account models.Account `json:"account"`
			Session meSession      `json:"session"`
		} `json:"data"`
	}
	if me.Code != 200 || json.Unmarshal(me.Body.Bytes(), &body) != nil || body.Data.Account.Role != "student" || body.Data.Account.ProfileComplete || body.Data.Session.CSRFToken == "" {
		t.Fatal("new student session not confirmed")
	}
	profile := fmt.Sprintf(`{"name":"Local Learner","phone":"+919876543214","expected_revision":%d}`, body.Data.Account.Revision)
	pr := httptest.NewRequest("PATCH", localAccountAPI+"/v1/me/profile", strings.NewReader(profile))
	pr.Header.Set("Origin", localAccountFrontend)
	pr.Header.Set("Content-Type", "application/json")
	pr.Header.Set("X-CSRF-Token", body.Data.Session.CSRFToken)
	pr.Header.Set("Idempotency-Key", uuid.NewString())
	pr.AddCookie(session)
	pw := httptest.NewRecorder()
	h.ServeHTTP(pw, pr)
	if pw.Code != 200 || json.Unmarshal(pw.Body.Bytes(), &body) != nil || !body.Data.Account.ProfileComplete {
		t.Fatal("synthetic profile did not complete")
	}
	logout := httptest.NewRequest("POST", localAccountAPI+"/auth/logout", nil)
	logout.Header.Set("Origin", localAccountFrontend)
	logout.Header.Set("X-CSRF-Token", body.Data.Session.CSRFToken)
	logout.AddCookie(session)
	lw := httptest.NewRecorder()
	h.ServeHTTP(lw, logout)
	if lw.Code != 200 {
		t.Fatal("local logout did not complete")
	}
}
