package db_test

import (
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

type productBrowserAuth struct {
	accounts *db.IdentityStore
	tokens   map[string]identity.Digest
}

const productBrowserOrigin = "http://127.0.0.1:3015"

func (a productBrowserAuth) Authenticate(ctx context.Context, token string) (identity.Authentication, error) {
	hash, ok := a.tokens[token]
	if !ok {
		return identity.Authentication{}, identity.ErrUnauthenticated
	}
	session, err := a.accounts.SessionByToken(ctx, hash)
	return identity.Authentication{Session: session}, err
}
func (a productBrowserAuth) Activity(ctx context.Context, token string, proof identity.Proof) (identity.Authentication, error) {
	auth, err := a.Authenticate(ctx, token)
	if err != nil {
		return auth, err
	}
	if proof.Origin != productBrowserOrigin || subtle.ConstantTimeCompare([]byte(proof.CSRF), []byte(auth.Session.CSRFToken)) != 1 {
		return identity.Authentication{}, identity.ErrForbidden
	}
	auth.Session, err = a.accounts.TouchSession(ctx, auth.Session.ID, auth.Session.Generation, time.Now())
	return auth, err
}
func (a productBrowserAuth) Logout(ctx context.Context, token string, proof identity.Proof) error {
	auth, err := a.Authenticate(ctx, token)
	if err != nil {
		return err
	}
	if proof.Origin != productBrowserOrigin || subtle.ConstantTimeCompare([]byte(proof.CSRF), []byte(auth.Session.CSRFToken)) != 1 {
		return identity.ErrForbidden
	}
	return a.accounts.RevokeSession(ctx, auth.Session.ID, auth.Session.Generation)
}
func (productBrowserAuth) Begin(context.Context, string) (identity.LoginStart, error) {
	return identity.LoginStart{}, identity.ErrProviderUnavailable
}
func (productBrowserAuth) Complete(context.Context, string, string, string, string) (identity.LoginResult, error) {
	return identity.LoginResult{}, identity.ErrProviderUnavailable
}
func (productBrowserAuth) Refresh(context.Context, string, identity.Proof) (identity.LoginResult, error) {
	return identity.LoginResult{}, identity.ErrProviderUnavailable
}

func TestDisposableProductBrowserRuntime(t *testing.T) {
	if os.Getenv("TEST_PRODUCT_BROWSER") != "1" {
		t.Skip("opt-in local application browser fixture")
	}
	f := newFinanceFixture(t)
	f.captured(t)
	sessions := map[string]identity.Session{"learner": f.session, "instructor": f.actor(t, "instructor"), "super": f.actor(t, "super_admin"), "admin": f.actor(t, "admin"), "ungranted": f.actor(t, "admin"), "outsider": f.actor(t, "student")}
	discussionAssign(t, f, sessions["super"], sessions["instructor"], "batch")
	announcementGrant(t, f, sessions["super"], sessions["admin"], models.Scope{Kind: "batch", ID: f.request.BatchID})
	auth := productBrowserAuth{accounts: f.accounts, tokens: map[string]identity.Digest{}}
	roleTokens := map[string]string{}
	for role, session := range sessions {
		token := uuid.NewString()
		roleTokens[role], auth.tokens[token] = token, session.AccessHash
	}
	if err := f.accounts.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: productBrowserOrigin}
	account.SetReady(true)
	payment := &api.PaymentOptions{Repository: f.store}
	payment.SetReady(true)
	handler := api.New(api.Options{Identity: account, Payments: payment, Origins: []string{productBrowserOrigin}, Ready: f.pool.Ping,
		Discussions:   &api.DiscussionOptions{Repository: db.NewDiscussionStore(f.pool, f.accounts, f.store)},
		Announcements: &api.AnnouncementOptions{Repository: db.NewAnnouncementStore(f.pool, f.accounts, f.store)}})
	listener, err := net.Listen("tcp4", "127.0.0.1:18115")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// Browser lifetime is separate from fixture setup and production request budgets.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	var stopOnce sync.Once
	stop := make(chan struct{})
	var publicationFault atomic.Bool
	var faultCount atomic.Int32
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/session/") {
			role := strings.TrimPrefix(r.URL.Path, "/__test/session/")
			session, ok := sessions[role]
			if !ok {
				http.NotFound(w, r)
				return
			}
			cookie, err := account.Cookies.Session(roleTokens[role], session, time.Now())
			if err != nil {
				http.Error(w, "Local fixture session expired", 503)
				return
			}
			http.SetCookie(w, cookie)
			base := "/learn/questions"
			if role == "instructor" {
				base = "/teach/questions"
			} else if role == "super" || role == "admin" || role == "ungranted" {
				base = "/staff/questions"
			}
			http.Redirect(w, r, productBrowserOrigin+base, http.StatusSeeOther)
			return
		}
		if r.Method == "POST" && r.URL.Path == "/__test/publication-response-fault" {
			publicationFault.Store(true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/__test/fault-count" {
			_, _ = fmt.Fprintln(w, faultCount.Load())
			return
		}
		if r.Method == "POST" && r.URL.Path == "/__test/stop" {
			stopOnce.Do(func() { close(stop) })
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/publish") && publicationFault.CompareAndSwap(true, false) {
			captured := httptest.NewRecorder()
			handler.ServeHTTP(captured, r)
			if captured.Code == http.StatusOK {
				faultCount.Add(1)
				w.Header().Set("Access-Control-Allow-Origin", productBrowserOrigin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"request_id":"local-response-fault","error":{"code":"resource_unavailable","message":"Local response fault after commit."}}`))
				return
			}
			for key, values := range captured.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(captured.Code)
			_, _ = w.Write(captured.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Log("local product browser runtime ready: http://127.0.0.1:18115, four-minute window, managed login unavailable")
	select {
	case <-ctx.Done():
	case <-stop:
	case err := <-done:
		t.Fatal("browser runtime stopped early", err)
	}
	shutdown, finish := context.WithTimeout(context.Background(), 5*time.Second)
	defer finish()
	if err := server.Shutdown(shutdown); err != nil {
		_ = server.Close()
		t.Fatal(err)
	}
	if err := <-done; err != http.ErrServerClosed {
		t.Fatal(err)
	}
}
