package db_test

import (
	"context"
	"crypto/subtle"
	"encoding/json"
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

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type productBrowserAuth struct {
	accounts *db.IdentityStore
	tokens   map[string]identity.Digest
}

var productBrowserOrigin = defaultProductBrowserOrigin

type productBrowserQuestionFault struct {
	mu        sync.Mutex
	armed     bool
	pending   bool
	committed bool
	release   chan struct{}
	count     int
}

func (f *productBrowserQuestionFault) control(w http.ResponseWriter, r *http.Request) bool {
	const base = "/__test/question-response-fault/"
	if !strings.HasPrefix(r.URL.Path, base) {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == "POST" && r.URL.Path == base+"arm":
		if f.armed || f.pending {
			w.WriteHeader(http.StatusConflict)
			return true
		}
		f.armed, f.release = true, make(chan struct{})
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "POST" && r.URL.Path == base+"release":
		if !f.pending || !f.committed || f.release == nil {
			w.WriteHeader(http.StatusConflict)
			return true
		}
		close(f.release)
		f.release = nil
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "GET" && r.URL.Path == base+"status":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"armed": f.armed, "waiting": f.pending, "committed": f.committed, "count": f.count})
	default:
		http.NotFound(w, r)
	}
	return true
}

func (f *productBrowserQuestionFault) serve(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
	if r.Method != "POST" || !strings.HasPrefix(r.URL.Path, "/v1/batches/") || !strings.Contains(r.URL.Path, "/questions/") || !strings.HasSuffix(r.URL.Path, "/replies") {
		return false
	}
	f.mu.Lock()
	if !f.armed {
		f.mu.Unlock()
		return false
	}
	f.armed, f.pending = false, true
	release := f.release
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.pending, f.committed, f.release = false, false, nil
		f.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	captured := httptest.NewRecorder()
	next.ServeHTTP(captured, r.WithContext(ctx))
	if captured.Code != http.StatusCreated {
		for key, values := range captured.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(captured.Code)
		_, _ = w.Write(captured.Body.Bytes())
		return true
	}
	f.mu.Lock()
	f.committed = true
	f.count++
	f.mu.Unlock()
	select {
	case <-release:
	case <-ctx.Done():
	}
	w.Header().Set("Access-Control-Allow-Origin", productBrowserOrigin)
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"request_id":"local-question-response-fault","error":{"code":"resource_unavailable","message":"Local response fault after commit."}}`))
	return true
}

func TestProductBrowserQuestionFault(t *testing.T) {
	for _, cancelResponse := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelResponse), func(t *testing.T) {
			var fault productBrowserQuestionFault
			control := func(action string, want int) {
				t.Helper()
				w := httptest.NewRecorder()
				if !fault.control(w, httptest.NewRequest("POST", "/__test/question-response-fault/"+action, nil)) || w.Code != want {
					t.Fatalf("control %s: %d", action, w.Code)
				}
			}
			control("release", 409)
			control("arm", 204)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered, proceed, done := make(chan time.Duration, 1), make(chan struct{}), make(chan bool, 1)
			response := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/v1/batches/batch/questions/question/replies", nil).WithContext(ctx)
			go func() {
				done <- fault.serve(response, req, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					deadline, _ := r.Context().Deadline()
					entered <- time.Until(deadline)
					select {
					case <-proceed:
						w.WriteHeader(http.StatusCreated)
					case <-r.Context().Done():
						w.WriteHeader(http.StatusRequestTimeout)
					}
				}))
			}()
			select {
			case remaining := <-entered:
				if remaining <= 0 || remaining > 20*time.Second {
					t.Fatal("original request budget", remaining)
				}
			case <-time.After(time.Second):
				t.Fatal("original handler did not run")
			}
			control("release", 409)
			control("arm", 409)
			close(proceed)
			until := time.Now().Add(time.Second)
			for {
				status := httptest.NewRecorder()
				fault.control(status, httptest.NewRequest("GET", "/__test/question-response-fault/status", nil))
				var state struct {
					Waiting, Committed bool
					Count              int
				}
				if err := json.Unmarshal(status.Body.Bytes(), &state); err != nil {
					t.Fatal(err)
				}
				if state.Committed && state.Waiting && state.Count == 1 {
					break
				}
				if time.Now().After(until) {
					t.Fatal("commit hold not observed", state)
				}
				time.Sleep(time.Millisecond)
			}
			select {
			case <-done:
				t.Fatal("response escaped before release")
			default:
			}
			if cancelResponse {
				cancel()
			} else {
				control("release", 204)
			}
			select {
			case handled := <-done:
				if !handled || response.Code != 503 {
					t.Fatal("committed response fault", handled, response.Code)
				}
			case <-time.After(time.Second):
				t.Fatal("response wait survived release/cancellation")
			}
			control("release", 409)
			if fault.serve(httptest.NewRecorder(), req, nil) {
				t.Fatal("retry unexpectedly intercepted")
			}
		})
	}
	t.Run("denied", func(t *testing.T) {
		var fault productBrowserQuestionFault
		fault.control(httptest.NewRecorder(), httptest.NewRequest("POST", "/__test/question-response-fault/arm", nil))
		response := httptest.NewRecorder()
		fault.serve(response, httptest.NewRequest("POST", "/v1/batches/batch/questions/question/replies", nil), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Original", "retained")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("denied"))
		}))
		if response.Code != 403 || response.Body.String() != "denied" || response.Header().Get("X-Original") != "retained" || fault.count != 0 || fault.pending {
			t.Fatal("rejected command was treated as committed", response, fault.count)
		}
	})
}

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
	config, err := loadProductBrowserRuntimeConfig(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	// The shared fixture origin is fixed before setup; this opt-in test stays serial.
	previousOrigin := productBrowserOrigin
	productBrowserOrigin = config.origin
	t.Cleanup(func() { productBrowserOrigin = previousOrigin })
	fixture := newProductBrowserFixture(t)
	sessions, account, roleTokens := fixture.sessions, fixture.account, fixture.tokens
	handler := http.HandlerFunc(fixture.serve)
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", config.port))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	// Browser lifetime is separate from fixture setup and production request budgets.
	ctx, cancel := context.WithTimeout(t.Context(), config.lifetime)
	defer cancel()
	var stopOnce sync.Once
	stop := make(chan struct{})
	var publicationFault atomic.Bool
	var faultCount atomic.Int32
	var questionFault productBrowserQuestionFault
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if questionFault.control(w, r) {
			return
		}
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
		if !questionFault.serve(w, r, handler) {
			handler.ServeHTTP(w, r)
		}
	})
	t.Logf("local product browser runtime ready: http://%s, frontend %s, window %s, post-login authorization fixtures only; managed login unavailable", listener.Addr(), config.origin, config.lifetime)
	if err := runProductBrowserRuntime(ctx, server, listener, stop); err != nil {
		t.Fatal(err)
	}
}
