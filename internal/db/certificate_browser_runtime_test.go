package db_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/certificateruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

type certificateBrowserObject struct {
	body []byte
	head http.Header
}

type certificateBrowserStorage struct {
	mu      sync.Mutex
	objects map[string]certificateBrowserObject
}

type certificateBrowserAuth struct {
	productBrowserAuth
	states map[identity.Key]identity.SecurityState
}

func (a certificateBrowserAuth) Authenticate(ctx context.Context, token string) (identity.Authentication, error) {
	auth, err := a.productBrowserAuth.Authenticate(ctx, token)
	if err != nil {
		return auth, err
	}
	state, ok := a.states[auth.Session.Key]
	if !ok {
		return auth, identity.ErrUnauthenticated
	}
	_, err = a.accounts.EnsureSecurity(ctx, auth.Session.Key, time.Now(), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return state, nil
	})
	return auth, err
}

func (s *certificateBrowserStorage) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "certificate-browser."+strings.Repeat("a", 32)+".r2.cloudflarestorage.com" ||
		(r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path) || r.Header.Get("Authorization") == "" || r.Header.Get("Cookie") != "" {
		return nil, errors.New("local certificate storage destination refused")
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	response := func(code int, body []byte, headers http.Header) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: headers, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	}
	key := strings.TrimPrefix(r.URL.Path, "/")
	if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
		type item struct {
			Key  string
			Size int64
		}
		list := struct {
			XMLName     xml.Name `xml:"ListBucketResult"`
			IsTruncated bool
			Contents    []item
		}{}
		for name, object := range s.objects {
			if strings.HasPrefix(name, r.URL.Query().Get("prefix")) {
				list.Contents = append(list.Contents, item{name, int64(len(object.body))})
			}
		}
		sort.Slice(list.Contents, func(i, j int) bool { return list.Contents[i].Key < list.Contents[j].Key })
		body, err := xml.Marshal(list)
		if err != nil {
			return nil, err
		}
		return response(200, body, http.Header{"Content-Type": {"application/xml"}})
	}
	if key == "" || (!strings.HasPrefix(key, "certificates/") && !strings.HasPrefix(key, "certificate-receipts/")) {
		return nil, errors.New("local certificate object key refused")
	}
	object, exists := s.objects[key]
	switch r.Method {
	case http.MethodPut:
		if r.Header.Get("If-None-Match") != "*" {
			return response(412, nil, http.Header{})
		}
		if exists {
			return response(412, nil, http.Header{})
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, certificates.MaxPDFBytes+1))
		if err != nil || len(body) == 0 || len(body) > certificates.MaxPDFBytes {
			return nil, errors.New("local object bounds")
		}
		head := http.Header{"Content-Type": {r.Header.Get("Content-Type")}, "Content-Length": {strconv.Itoa(len(body))}, "ETag": {`"` + recovery.DigestBytes(body) + `"`}}
		for name, value := range r.Header {
			if strings.HasPrefix(strings.ToLower(name), "x-amz-meta-") {
				head[name] = append([]string(nil), value...)
			}
		}
		s.objects[key] = certificateBrowserObject{bytes.Clone(body), head}
		return response(200, nil, http.Header{"ETag": head.Values("ETag")})
	case http.MethodGet:
		if !exists {
			return response(404, []byte(`<Error><Code>NoSuchKey</Code></Error>`), http.Header{"Content-Type": {"application/xml"}})
		}
		return response(200, bytes.Clone(object.body), object.head.Clone())
	default:
		return nil, errors.New("local object operation refused")
	}
}

func TestDisposableCertificateBrowserRuntime(t *testing.T) {
	if os.Getenv("TEST_CERTIFICATE_BROWSER") != "1" {
		t.Skip("opt-in actual certificate browser runtime")
	}
	settings, err := loadProductBrowserRuntimeConfig(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	render := documentrender.Config{RuntimePath: os.Getenv("DOCUMENTRENDER_TEST_RUNTIME"), SocketPath: os.Getenv("DOCUMENTRENDER_TEST_SOCKET"), ImageID: os.Getenv("DOCUMENTRENDER_TEST_IMAGE"), ManifestSHA256: os.Getenv("DOCUMENTRENDER_TEST_MANIFEST"), SessionID: os.Getenv("AO_SESSION_ID")}
	if _, err = documentrender.New(render); err != nil {
		t.Fatal("real local renderer required", err)
	}
	previousOrigin := productBrowserOrigin
	productBrowserOrigin = settings.origin
	t.Cleanup(func() { productBrowserOrigin = previousOrigin })
	fixture, store, _, _ := certificateRecoveryActualFixture(t)
	f := fixture.f
	proofContext, cancelProof := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancelProof()
	adapter, request, approval := db.CertificateBrowserRecovery(t, proofContext, store)
	approval.ImageID, approval.ManifestSHA256 = render.ImageID, render.ManifestSHA256
	storage := &certificateBrowserStorage{objects: map[string]certificateBrowserObject{}}
	originalTransport := http.DefaultTransport
	http.DefaultTransport = storage
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	c := config.Certificates{Configured: true, ReleaseApproved: true, Renderer: render, Approval: approval, FilesOrigin: "https://files.example.test", PublicOrigin: "https://app.example.test",
		Storage: certificates.ObjectConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "local-test", SecretAccessKey: "local-test-only", Bucket: "certificate-browser"},
		Journal: recovery.R2Config{AccountID: strings.Repeat("a", 32), AccessKeyID: "local-test", SecretAccessKey: "local-test-only", Bucket: "certificate-browser", KeyID: "local-browser", EncryptionKey: bytes.Repeat([]byte{19}, 32)}}
	runtime, err := certificateruntime.New(c, certificateruntime.Dependencies{Pool: f.pool, Accounts: f.accounts, Payments: f.financeFixture.store, Live: f.store, InboxKey: bytes.Repeat([]byte{36}, 32), RateKey: bytes.Repeat([]byte{18}, 32), AppOrigins: []string{settings.origin}, ReleaseApproved: true, Recovery: adapter, Restore: request})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Deactivate)
	if err = runtime.Activate(proofContext); err != nil {
		t.Fatal("actual browser activation", err)
	}
	if err = f.accounts.CheckHistory(proofContext); err != nil {
		t.Fatal(err)
	}
	if err = f.financeFixture.store.CheckHistory(proofContext); err != nil {
		t.Fatal(err)
	}
	auth := certificateBrowserAuth{productBrowserAuth: productBrowserAuth{accounts: f.accounts, tokens: map[string]identity.Digest{}}, states: map[identity.Key]identity.SecurityState{}}
	sessions := map[string]identity.Session{"learner": f.session, "super": f.sa}
	tokens := map[string]string{}
	for role, session := range sessions {
		token := uuid.NewString()
		tokens[role] = token
		auth.tokens[token] = session.AccessHash
		auth.states[session.Key] = identity.SecurityState{Exists: true}
	}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: settings.origin}
	account.SetReady(true)
	payment := &api.PaymentOptions{Repository: f.financeFixture.store}
	payment.SetReady(true)
	handler := api.New(api.Options{Identity: account, Payments: payment, Certificates: runtime.API(), Origins: []string{settings.origin}, Ready: f.pool.Ping})
	ctx, cancel := context.WithTimeout(t.Context(), settings.lifetime)
	defer cancel()
	worker, err := runtime.Worker(nil)
	if err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	work.Add(2)
	go func() { defer work.Done(); _ = worker.Run(ctx) }()
	go func() {
		defer work.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = runtime.Reconcile(ctx)
			}
		}
	}()
	defer func() { runtime.Deactivate(); cancel(); work.Wait() }()
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", settings.port))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var stopOnce sync.Once
	stop := make(chan struct{})
	var lose atomic.Bool
	var losses atomic.Int32
	var retryMu sync.Mutex
	var originalBody, originalGeneration, originalKey string
	var attempts int
	identical := true
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/__test/") {
			if r.URL.RawQuery != "" || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != settings.origin {
				http.Error(w, "invalid local control", 400)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			switch {
			case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/session/"):
				role := strings.TrimPrefix(r.URL.Path, "/__test/session/")
				session, ok := sessions[role]
				if !ok {
					http.NotFound(w, r)
					return
				}
				cookie, err := account.Cookies.Session(tokens[role], session, time.Now())
				if err != nil {
					http.Error(w, "session expired", 503)
					return
				}
				http.SetCookie(w, cookie)
				path := "/learn/certificates"
				if role == "super" {
					path = "/staff/certificates"
				}
				http.Redirect(w, r, settings.origin+path, 303)
			case r.Method == "POST" && r.URL.Path == "/__test/response-loss":
				lose.Store(true)
				w.WriteHeader(204)
			case r.Method == "POST" && r.URL.Path == "/__test/recovery-hold":
				if _, err := f.owner.Exec(r.Context(), "UPDATE app.recovery_barrier SET held=true"); err != nil {
					http.Error(w, "hold unavailable", 503)
					return
				}
				runtime.Deactivate()
				w.WriteHeader(204)
			case r.Method == "GET" && r.URL.Path == "/__test/lost-responses":
				_, _ = io.WriteString(w, strconv.Itoa(int(losses.Load())))
			case r.Method == "GET" && r.URL.Path == "/__test/retry-proof":
				var finalizations int
				if err := f.owner.QueryRow(r.Context(), "SELECT count(*) FROM app.certificate_finalizations").Scan(&finalizations); err != nil {
					http.Error(w, "proof unavailable", 503)
					return
				}
				retryMu.Lock()
				defer retryMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"attempts": attempts, "identical": identical, "finalizations": finalizations, "lost_responses": losses.Load()})
			case r.Method == "POST" && r.URL.Path == "/__test/stop":
				stopOnce.Do(func() { close(stop) })
				w.WriteHeader(204)
			default:
				http.NotFound(w, r)
			}
			return
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/certificates/finalizations") {
			body, err := io.ReadAll(io.LimitReader(r.Body, (16<<10)+1))
			if err != nil || len(body) > 16<<10 {
				http.Error(w, "invalid local request", 413)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			retryMu.Lock()
			if attempts == 0 {
				originalBody, originalGeneration, originalKey = string(body), r.Header.Get("X-Command-Generation"), r.Header.Get("Idempotency-Key")
			} else {
				identical = identical && originalBody == string(body) && originalGeneration == r.Header.Get("X-Command-Generation") && originalKey == r.Header.Get("Idempotency-Key")
			}
			attempts++
			retryMu.Unlock()
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/certificates/finalizations") && lose.CompareAndSwap(true, false) {
			captured := httptest.NewRecorder()
			handler.ServeHTTP(captured, r)
			if captured.Code == 200 {
				losses.Add(1)
				w.Header().Set("Access-Control-Allow-Origin", settings.origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(503)
				_, _ = io.WriteString(w, `{"request_id":"local-response-loss","error":{"code":"resource_unavailable","message":"Local response lost after acceptance."}}`)
				return
			}
			for name, values := range captured.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(captured.Code)
			_, _ = w.Write(captured.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	})
	t.Logf("actual certificate browser ready on http://127.0.0.1:%s; initialized test sessions, real SQL/activation/renderer; external login and providers unverified", settings.port)
	if err = runProductBrowserRuntime(ctx, server, listener, stop); err != nil {
		t.Fatal(err)
	}
}
