package certificateruntime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5/pgxpool"
)

func constructorFixture(t *testing.T) (config.Certificates, Dependencies) {
	t.Helper()
	executable, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	socket := filepath.Join(t.TempDir(), "runtime.sock")
	listener, e := net.Listen("unix", socket)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = listener.Close() })
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	c := config.Certificates{Configured: true, Storage: certificates.ObjectConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "fixture-object", SecretAccessKey: "fixture-secret", Bucket: "certificate-test"}, Journal: recovery.R2Config{AccountID: strings.Repeat("b", 32), AccessKeyID: "fixture-journal", SecretAccessKey: "fixture-secret", Bucket: "receipt-test", KeyID: "fixture-key", EncryptionKey: make([]byte, 32)}, Renderer: documentrender.Config{RuntimePath: executable, SocketPath: socket, ImageID: "sha256:" + strings.Repeat("1", 64), ManifestSHA256: strings.Repeat("2", 64), SessionID: "constructor-fixture"}, FilesOrigin: "https://files.example.test", PublicOrigin: "https://app.example.test"}
	c.Approval = certificates.Approval{Version: "fixture", Operator: "TEST ONLY Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY participation", CompletionConvention: "approved_calendar_date", RetentionPolicy: "fixture-policy", RecordUntil: until, DocumentUntil: until, PublicUntil: until, ImageID: c.Renderer.ImageID, ManifestSHA256: c.Renderer.ManifestSHA256}
	security, e := recovery.NewR2Journal(c.Journal)
	if e != nil {
		t.Fatal(e)
	}
	finance, e := recovery.NewFinancialR2Journal(c.Journal)
	if e != nil {
		t.Fatal(e)
	}
	live, e := recovery.NewLiveR2Journal(c.Journal)
	if e != nil {
		t.Fatal(e)
	}
	pool := &pgxpool.Pool{}
	accounts := db.NewIdentityStore(pool, security)
	payments := db.NewPaymentStore(pool, accounts, finance, db.PaymentOptions{})
	return c, Dependencies{Pool: pool, Accounts: accounts, Payments: payments, Live: db.NewLiveStore(pool, accounts, payments, live, db.LiveOptions{}), InboxKey: make([]byte, 32), RateKey: make([]byte, 32), AppOrigins: []string{"https://app.example.test"}}
}

func TestCertificateConcreteConstructorAndClosedActivation(t *testing.T) {
	if r, e := New(config.Certificates{}, Dependencies{}); r != nil || e != nil {
		t.Fatal(r, e)
	}
	c, d := constructorFixture(t)
	r, e := New(c, d)
	if e != nil {
		t.Fatal(e)
	}
	if r.store == nil || r.executor.Repository != r.store || r.download.Repository != r.store || r.options.Repository != r.store || r.options.RateLimiter != r.store {
		t.Fatal("different repository instances")
	}
	if _, ok := r.executor.Renderer.(*documentrender.Runner); !ok {
		t.Fatal("real runner not composed")
	}
	objects, ok := r.executor.Objects.(*certificates.Objects)
	if !ok || r.download.Objects != objects {
		t.Fatal("real object adapter not shared")
	}
	if !errors.Is(r.ActivationError(), ErrCoverageUnavailable) || r.API() != nil {
		t.Fatal("configuration supplied authority")
	}
	w, e := r.Worker(nil)
	if !errors.Is(e, ErrCoverageUnavailable) || w.Queue != nil || w.Handle != nil {
		t.Fatal("held runtime exposed polling", e)
	}
	if e := r.Reconcile(context.Background()); !errors.Is(e, ErrCoverageUnavailable) {
		t.Fatal("held runtime accessed SQL", e)
	}
	for _, missing := range []string{"pool", "accounts", "payments", "live", "cipher", "rate", "runtime", "journal", "pin"} {
		t.Run(missing, func(t *testing.T) {
			cc, dd := c, d
			switch missing {
			case "pool":
				dd.Pool = nil
			case "accounts":
				dd.Accounts = nil
			case "payments":
				dd.Payments = nil
			case "live":
				dd.Live = nil
			case "cipher":
				dd.InboxKey = nil
			case "rate":
				dd.RateKey = nil
			case "runtime":
				cc.Renderer.RuntimePath = "/missing-certificate-runtime"
			case "journal":
				cc.Journal.EncryptionKey = nil
			case "pin":
				cc.Approval.ManifestSHA256 = strings.Repeat("3", 64)
			}
			if got, e := New(cc, dd); got != nil || e == nil {
				t.Fatal("incomplete runtime", got, e)
			}
		})
	}
	if _, e := New(c, d); e != nil {
		t.Fatal("restored constructor", e)
	}
}

func TestCertificateHeldMountAndFilesHost(t *testing.T) {
	c, d := constructorFixture(t)
	runtime, e := New(c, d)
	if e != nil {
		t.Fatal(e)
	}
	app := api.New(api.Options{Certificates: runtime.API()})
	capabilities := httptest.NewRecorder()
	app.ServeHTTP(capabilities, httptest.NewRequest(http.MethodGet, "/v1/capabilities", nil))
	var capabilityBody struct {
		Data map[string]bool `json:"data"`
	}
	if capabilities.Code != http.StatusOK || json.Unmarshal(capabilities.Body.Bytes(), &capabilityBody) != nil {
		t.Fatal("capability response", capabilities.Code)
	}
	if value, present := capabilityBody.Data["certificates"]; !present || value {
		t.Fatal("held certificate capability", capabilityBody.Data)
	}
	for _, path := range []string{"/v1/certificates", "/v1/certificate-batches", "/v1/public/certificates/" + strings.Repeat("a", 32)} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 503 {
			t.Fatalf("held %s: %d", path, w.Code)
		}
	}
	appCalls := 0
	handler := runtime.FilesHost(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { appCalls++; w.WriteHeader(204) }))
	request := httptest.NewRequest(http.MethodGet, "https://files.example.test/v1/certificate-files/"+strings.Repeat("a", 43), nil)
	request.Header.Set("Cookie", "fixture=not-authority")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request)
	if w.Code != 503 || appCalls != 0 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("files crossed app boundary", w.Code, appCalls)
	}
	for _, host := range []string{"FILES.EXAMPLE.TEST", "files.example.test:443", "files.example.test.", "files.example.test:8443"} {
		request = httptest.NewRequest(http.MethodGet, "https://files.example.test/v1/certificate-files/"+strings.Repeat("a", 43), nil)
		request.Host = host
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		if w.Code != 503 || appCalls != 0 {
			t.Fatal("file-host alias reached app", host, w.Code, appCalls)
		}
	}
	request = httptest.NewRequest(http.MethodGet, "https://app.example.test/health/live", nil)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, request)
	if w.Code != 204 || appCalls != 1 {
		t.Fatal("app route changed")
	}
}

type deliveryProbe struct {
	message         jobs.Message
	cancel          context.CancelFunc
	archive, failed *jobs.Message
	terminal        bool
}

func (q *deliveryProbe) Next(context.Context) (*jobs.Message, error) { m := q.message; return &m, nil }
func (q *deliveryProbe) Archive(_ context.Context, m jobs.Message) error {
	q.archive = &m
	q.cancel()
	return nil
}
func (q *deliveryProbe) Fail(_ context.Context, m jobs.Message, _ string, terminal bool) error {
	q.failed = &m
	q.terminal = terminal
	q.cancel()
	return nil
}

func TestCertificateWorkerBindingPreservesDeliveryAndDeadline(t *testing.T) {
	for _, kind := range []string{"certificate_evaluate", "certificate_render"} {
		for _, outcome := range []string{"complete", "handler_error", "exhausted"} {
			t.Run(kind+"/"+outcome, func(t *testing.T) {
				deadline := time.Now().Add(90 * time.Second)
				ctx, cancel := context.WithDeadline(context.Background(), deadline)
				defer cancel()
				msg := jobs.Message{ID: 9321, ReadCount: 3, Kind: kind, OperationKey: "5120b388-c557-4b01-9889-fcc8b2b54814"}
				if outcome == "exhausted" {
					msg.ReadCount = jobs.MaxDeliveries + 1
				}
				probe := &deliveryProbe{message: msg, cancel: cancel}
				calls := 0
				worker := bindWorker(probe, func(gotContext context.Context, got jobs.Message) error {
					calls++
					if got != msg {
						t.Fatal("delivery replaced", got)
					}
					gotDeadline, ok := gotContext.Deadline()
					if !ok || !gotDeadline.Equal(deadline) {
						t.Fatal("dispatch renewed or clipped original context")
					}
					if outcome == "handler_error" {
						return certificates.ErrRecovery
					}
					return nil
				}, nil)
				if e := worker.Run(ctx); !errors.Is(e, context.Canceled) {
					t.Fatal(e)
				}
				expectedCalls := 1
				if outcome == "exhausted" {
					expectedCalls = 0
				}
				if outcome == "complete" {
					if calls != expectedCalls || probe.archive == nil || *probe.archive != msg || probe.failed != nil {
						t.Fatal("archive association")
					}
				} else if probe.archive != nil || probe.failed == nil || *probe.failed != msg || probe.terminal != (outcome == "exhausted") || calls != expectedCalls {
					t.Fatal("failure association", calls, probe.terminal)
				}
			})
		}
	}
}
