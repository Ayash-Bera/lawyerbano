package db_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

const financeWireOrigin = "https://wire.lawyerbano.invalid"

type financeWireCase struct {
	ID       string              `json:"id"`
	Method   string              `json:"method"`
	Path     string              `json:"path"`
	Status   int                 `json:"status"`
	Body     string              `json:"body"`
	Consumer financeWireConsumer `json:"consumer"`
	Expect   financeWireExpect   `json:"expect"`
}

type financeWireConsumer struct {
	Method string `json:"method"`
	Args   []any  `json:"args"`
}

type financeWireExpect struct {
	Kind   string `json:"kind"`
	Code   string `json:"code,omitempty"`
	Status int    `json:"status,omitempty"`
}

type financeWireBundle struct {
	FormatVersion  int               `json:"format_version"`
	ProducerCommit string            `json:"producer_commit"`
	CaptureCommand string            `json:"capture_command"`
	Synthetic      bool              `json:"synthetic"`
	Cases          []financeWireCase `json:"cases"`
}

// Only the token-provider boundary is synthetic; sessions and authorization use PostgreSQL.
type financeWireAuth struct {
	api.AuthService
	accounts *db.IdentityStore
	session  identity.Session
}

func (a financeWireAuth) Authenticate(ctx context.Context, raw string) (identity.Authentication, error) {
	if raw != "wire-local-"+a.session.ID {
		return identity.Authentication{}, identity.ErrUnauthenticated
	}
	session, err := a.accounts.SessionByToken(ctx, a.session.AccessHash)
	return identity.Authentication{Session: session}, err
}

type financeWireTransport func(*http.Request) (*http.Response, error)

func (f financeWireTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type financeWireUnavailableReconciler struct{}

func (financeWireUnavailableReconciler) Reconcile(context.Context, string) error {
	return checkout.ErrUnavailable
}

func financeWireRouter(f financeFixture, session identity.Session, service api.RefundExecutor) http.Handler {
	return api.New(api.Options{
		Origins: []string{financeWireOrigin}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Identity:       &api.IdentityOptions{Service: financeWireAuth{accounts: f.accounts, session: session}, Accounts: f.accounts, FrontendOrigin: financeWireOrigin},
		Finance:        &api.FinanceOptions{Enabled: true, Repository: f.store, Service: service},
		FinanceReports: &api.FinanceReportOptions{Enabled: true, Repository: f.store},
		FinanceAssets:  &api.FinanceAssetOptions{Enabled: true, Repository: f.store},
	})
}

func (b *financeWireBundle) capture(t *testing.T, router http.Handler, session identity.Session, id, method, path, key string, body any, consumer financeWireConsumer, status int, code string) json.RawMessage {
	t.Helper()
	for _, prior := range b.Cases {
		if prior.ID == id {
			t.Fatal("duplicate capture case", id)
		}
	}
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, path, strings.NewReader(string(payload)))
	r.AddCookie(&http.Cookie{Name: "lb_session", Value: "wire-local-" + session.ID})
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Origin", financeWireOrigin)
	r.Header.Set("X-CSRF-Token", session.CSRFToken)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s status=%d want=%d body=%s", id, w.Code, status, w.Body.String())
	}
	var envelope struct {
		RequestID string          `json:"request_id"`
		Data      json.RawMessage `json:"data"`
		Error     *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(id, err)
	}
	if _, err := uuid.Parse(envelope.RequestID); err != nil || w.Header().Get("Content-Type") != "application/json" {
		t.Fatal(id, "missing JSON envelope/request identity")
	}
	expect := financeWireExpect{Kind: "success"}
	if code == "" {
		if envelope.Error != nil || len(envelope.Data) == 0 || string(envelope.Data) == "null" {
			t.Fatal(id, "missing success data")
		}
	} else {
		expect = financeWireExpect{Kind: "error", Code: code, Status: status}
		if envelope.Error == nil || envelope.Error.Code != code || len(envelope.Data) != 0 {
			t.Fatal(id, "wrong error envelope", w.Body.String())
		}
	}
	b.Cases = append(b.Cases, financeWireCase{id, method, path, w.Code, w.Body.String(), consumer, expect})
	return envelope.Data
}

func financeWireOperation(t *testing.T, data json.RawMessage, key, resource, status string) {
	t.Helper()
	var op finance.Operation
	if err := json.Unmarshal(data, &op); err != nil {
		t.Fatal(err)
	}
	if op.OperationID != key || op.ResourceID == nil || *op.ResourceID != resource || op.ResourceKind != "refund" || op.Status != status || op.ErrorCode != nil {
		t.Fatal("wrong operation receipt", op)
	}
}

func TestDisposableFinanceWireCapture(t *testing.T) {
	bundle := financeWireBundle{FormatVersion: 1, Synthetic: true, Cases: []financeWireCase{}}
	t.Run("confirmed_receipt_uncertain_refund", func(t *testing.T) {
		f := newFinanceFixture(t)
		sa, _, id, approval := f.approvedRefund(t, payments.RefundRetain)
		var calls atomic.Int32
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			payload, err := io.ReadAll(r.Body)
			want := fmt.Sprintf(`{"amount":5000,"receipt":"%s","speed":"normal"}`, id)
			if err != nil || r.Method != "POST" || r.URL.Path != "/v1/payments/pay_local/refund" || r.Header.Get("X-Refund-Idempotency") != approval || string(payload) != want {
				t.Error("SDK changed original refund request")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Another request with the same idempotency key is still in progress."}}`)
		}))
		t.Cleanup(server.Close)
		target, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		transport := financeWireTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Scheme != "https" || r.URL.Host != "api.razorpay.com" {
				return nil, fmt.Errorf("unexpected SDK target")
			}
			local := r.Clone(r.Context())
			local.URL.Scheme, local.URL.Host, local.Host = target.Scheme, target.Host, target.Host
			return server.Client().Transport.RoundTrip(local)
		})
		provider, err := payments.NewRazorpay(payments.RazorpayConfig{Enabled: true, KeyID: "rzp_test_local", KeySecret: "local-only", MerchantAccountID: "acc_test", Mode: "test", WebhookSecrets: []string{"local-only"}}, transport)
		if err != nil {
			t.Fatal(err)
		}
		// The local reconciler deliberately cannot settle the synthetic provider uncertainty.
		router := financeWireRouter(f, sa, finance.NewRefundService(f.store, provider, financeWireUnavailableReconciler{}))
		key := uuid.NewString()
		body := finance.RevisionRequest{ExpectedRevision: 2}
		consumer := financeWireConsumer{"refundAction", []any{sa.CSRFToken, id, "execute", body, key}}
		for _, name := range []string{"refund_execute_confirmed_202", "refund_execute_same_key_202"} {
			data := bundle.capture(t, router, sa, name, "POST", "/v1/staff/refunds/"+id+"/execute", key, body, consumer, 202, "")
			financeWireOperation(t, data, key, id, "confirmed")
		}
		view, err := f.store.Refund(f.ctx, sa, id)
		if err != nil || view.ExecutionStatus != "unknown" || view.EffectiveAccess != "unchanged" || view.Revision != 3 || calls.Load() != 1 {
			t.Fatal("uncertain refund changed identity/effect or retried", view, calls.Load(), err)
		}
	})
	t.Run("pending_request_recovery_and_conflict", func(t *testing.T) {
		f := newFinanceFixture(t)
		order := f.captured(t)
		router := financeWireRouter(f, f.session, nil)
		key := uuid.NewString()
		body := finance.RequestRefund{Reason: "Synthetic wire refund request"}
		consumer := financeWireConsumer{"requestRefund", []any{f.session.CSRFToken, order.Order.ID, body, key}}
		path := "/v1/orders/" + order.Order.ID + "/refunds"
		f.journal.failStage = "applied"
		data := bundle.capture(t, router, f.session, "refund_request_pending_202", "POST", path, key, body, consumer, 202, "")
		financeWireOperation(t, data, key, key, "pending")
		view, err := f.store.Refund(f.ctx, f.session, key)
		if err != nil || view.OperationStatus != "pending" || view.ExecutionStatus != "not_submitted" {
			t.Fatal("pending request projected as settled", view, err)
		}
		f.journal.failStage = ""
		if err = f.store.ReconcileFinancial(f.ctx); err != nil {
			t.Fatal(err)
		}
		data = bundle.capture(t, router, f.session, "refund_request_recovered_201", "POST", path, key, body, consumer, 201, "")
		financeWireOperation(t, data, key, key, "confirmed")
		changed := finance.RequestRefund{Reason: "Changed synthetic request meaning"}
		bundle.capture(t, router, f.session, "refund_request_payload_conflict_409", "POST", path, key, changed, financeWireConsumer{"requestRefund", []any{f.session.CSRFToken, order.Order.ID, changed, key}}, 409, "operation_conflict")
		var count int
		if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_cases WHERE order_id=$1", order.Order.ID).Scan(&count); err != nil || count != 1 {
			t.Fatal("recovery/conflict duplicated request", count, err)
		}
	})
	if t.Failed() {
		return
	}
	bundle.write(t)
}

func (b *financeWireBundle) write(t *testing.T) {
	t.Helper()
	path := os.Getenv("FINANCE_WIRE_CAPTURE")
	if path == "" {
		return
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil || !filepath.IsAbs(path) || !strings.HasPrefix(parent+"/", "/tmp/") {
		t.Fatal("capture output must have an existing /tmp parent")
	}
	for _, command := range []string{"git status --porcelain=v1", "git rev-parse HEAD"} {
		out, err := exec.Command("fish", "--no-config", "-c", command).Output()
		if err != nil {
			t.Fatal(err)
		}
		if command == "git status --porcelain=v1" {
			if len(out) != 0 {
				t.Fatal("capture requires clean saved source")
			}
		} else {
			b.ProducerCommit = strings.TrimSpace(string(out))
		}
	}
	b.CaptureCommand = os.Getenv("FINANCE_WIRE_CAPTURE_COMMAND")
	if b.CaptureCommand == "" {
		quoted := "'" + strings.ReplaceAll(path, "'", "'\\''") + "'"
		b.CaptureCommand = "FINANCE_WIRE_CAPTURE=" + quoted + " GOFLAGS=-run=TestDisposableFinanceWireCapture fish --no-config scripts/test-db.fish"
	}
	payload, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(parent, ".finance-wire-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(append(payload, '\n')); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(file.Name(), filepath.Join(parent, filepath.Base(path))); err != nil {
		t.Fatal(err)
	}
}
