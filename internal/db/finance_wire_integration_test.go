package db_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// Local fixture cookies resolve to persisted sessions without a token-provider call.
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

type financeWireNoArtifacts struct{ t *testing.T }

func (s financeWireNoArtifacts) Put(context.Context, string, []byte) (finance.Artifact, error) {
	s.t.Error("wire capture must not write object storage")
	return finance.Artifact{}, finance.ErrArtifactUnavailable
}

func (s financeWireNoArtifacts) Get(context.Context, finance.Artifact) ([]byte, error) {
	s.t.Error("wire capture must not read object storage")
	return nil, finance.ErrArtifactUnavailable
}

func financeWireRouter(t *testing.T, f financeFixture, session identity.Session, service api.RefundExecutor) http.Handler {
	return api.New(api.Options{
		Origins: []string{financeWireOrigin}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Identity:       &api.IdentityOptions{Service: financeWireAuth{accounts: f.accounts, session: session}, Accounts: f.accounts, FrontendOrigin: financeWireOrigin},
		Finance:        &api.FinanceOptions{Enabled: true, Repository: f.store, Service: service},
		FinanceReports: &api.FinanceReportOptions{Enabled: true, Repository: f.store},
		FinanceAssets:  &api.FinanceAssetOptions{Enabled: true, Repository: f.store, Service: finance.NewDownloadService(f.store, financeWireNoArtifacts{t})},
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

func financeWireOperation(t *testing.T, data json.RawMessage, key, kind, resource, status string) {
	t.Helper()
	var op finance.Operation
	if err := json.Unmarshal(data, &op); err != nil {
		t.Fatal(err)
	}
	if op.OperationID != key || op.ResourceID == nil || *op.ResourceID != resource || op.ResourceKind != kind || op.Status != status || op.ErrorCode != nil {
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
		router := financeWireRouter(t, f, sa, finance.NewRefundService(f.store, provider, financeWireUnavailableReconciler{}))
		key := uuid.NewString()
		body := finance.RevisionRequest{ExpectedRevision: 2}
		consumer := financeWireConsumer{"refundAction", []any{sa.CSRFToken, id, "execute", body, key}}
		for _, name := range []string{"refund_execute_confirmed_202", "refund_execute_same_key_202"} {
			data := bundle.capture(t, router, sa, name, "POST", "/v1/staff/refunds/"+id+"/execute", key, body, consumer, 202, "")
			financeWireOperation(t, data, key, "refund", id, "confirmed")
		}
		view, err := f.store.Refund(f.ctx, sa, id)
		if err != nil || view.ExecutionStatus != "unknown" || view.EffectiveAccess != "unchanged" || view.Revision != 3 || calls.Load() != 1 {
			t.Fatal("uncertain refund changed identity/effect or retried", view, calls.Load(), err)
		}
	})
	t.Run("pending_request_recovery_and_conflict", func(t *testing.T) {
		f := newFinanceFixture(t)
		order := f.captured(t)
		router := financeWireRouter(t, f, f.session, nil)
		key := uuid.NewString()
		body := finance.RequestRefund{Reason: "Synthetic wire refund request"}
		consumer := financeWireConsumer{"requestRefund", []any{f.session.CSRFToken, order.Order.ID, body, key}}
		path := "/v1/orders/" + order.Order.ID + "/refunds"
		f.journal.failStage = "applied"
		data := bundle.capture(t, router, f.session, "refund_request_pending_202", "POST", path, key, body, consumer, 202, "")
		financeWireOperation(t, data, key, "refund", key, "pending")
		view, err := f.store.Refund(f.ctx, f.session, key)
		if err != nil || view.OperationStatus != "pending" || view.ExecutionStatus != "not_submitted" {
			t.Fatal("pending request projected as settled", view, err)
		}
		f.journal.failStage = ""
		if err = f.store.ReconcileFinancial(f.ctx); err != nil {
			t.Fatal(err)
		}
		data = bundle.capture(t, router, f.session, "refund_request_recovered_201", "POST", path, key, body, consumer, 201, "")
		financeWireOperation(t, data, key, "refund", key, "confirmed")
		changed := finance.RequestRefund{Reason: "Changed synthetic request meaning"}
		bundle.capture(t, router, f.session, "refund_request_payload_conflict_409", "POST", path, key, changed, financeWireConsumer{"requestRefund", []any{f.session.CSRFToken, order.Order.ID, changed, key}}, 409, "operation_conflict")
		var count int
		if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_cases WHERE order_id=$1", order.Order.ID).Scan(&count); err != nil || count != 1 {
			t.Fatal("recovery/conflict duplicated request", count, err)
		}
	})
	t.Run("report_review_and_exact_amounts", bundle.reports)
	t.Run("documents_and_linked_credit", bundle.documents)
	t.Run("owned_exports_and_grants", bundle.exports)
	if t.Failed() {
		return
	}
	bundle.write(t)
}

func financeWireValue[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func financeWireFields(t *testing.T, raw json.RawMessage, want map[string]string) {
	t.Helper()
	fields := financeWireValue[map[string]json.RawMessage](t, raw)
	for name, expected := range want {
		if got := string(fields[name]); got != expected {
			t.Errorf("wire %s=%s want=%s", name, got, expected)
		}
	}
}

func (b *financeWireBundle) reports(t *testing.T) {
	f, sa := reportFixture(t)
	router := financeWireRouter(t, f, sa, nil)
	key := uuid.NewString()
	in := finance.ReconciliationRequest{Date: "2027-01-01"}
	data := b.capture(t, router, sa, "report_request", "POST", "/v1/staff/finance/reconciliation", key, in, financeWireConsumer{"reconcileFinance", []any{sa.CSRFToken, in.Date, key}}, 200, "")
	financeWireOperation(t, data, key, "reconciliation", key, "confirmed")
	collection := reportCollection()
	collection.Settlements[0].FeesPaise, collection.Settlements[0].FeeTaxPaise = math.MaxInt64, math.MaxInt64
	if err := f.store.RecordReconciliation(f.ctx, key, collection); err != nil {
		t.Fatal(err)
	}
	data = b.capture(t, router, sa, "reconciliation_held", "GET", "/v1/staff/finance/reconciliation?date=2027-01-01", "", nil, financeWireConsumer{"reconciliation", []any{in.Date}}, 200, "")
	report := financeWireValue[finance.Reconciliation](t, data)
	if report.Status != "held" || report.OperationStatus != "confirmed" || report.Date != in.Date || report.Timezone != "Asia/Kolkata" || len(report.Exceptions) == 0 {
		t.Fatal("source uncertainty lost", report)
	}
	data = b.capture(t, router, sa, "settlement_exact_unknowns", "GET", "/v1/staff/finance/settlements?limit=20", "", nil, financeWireConsumer{"settlements", []any{}}, 200, "")
	settlements := financeWireValue[struct {
		Settlements []json.RawMessage `json:"settlements"`
	}](t, data)
	if len(settlements.Settlements) != 1 {
		t.Fatal("settlement count", len(settlements.Settlements))
	}
	financeWireFields(t, settlements.Settlements[0], map[string]string{"reconciliation_status": `"pending"`, "fees_paise": `"9223372036854775807"`, "fee_tax_paise": `"9223372036854775807"`, "currency": "null", "gross_paise": "null", "net_paise": "null", "bank_reference": "null", "settled_at": "null"})
	page, err := f.store.Disputes(f.ctx, sa, 20, "")
	if err != nil || len(page.Disputes) != 1 {
		t.Fatal(page, err)
	}
	dispute := page.Disputes[0]
	reviewKey := uuid.NewString()
	review := finance.ReasonRequest{ExpectedRevision: dispute.Revision, Reason: "Synthetic source review, no access change"}
	for _, stage := range []struct{ name, status, operation, reason string }{
		{"initial", `"open"`, `"confirmed"`, "null"},
		{"pending_applied", `"open"`, `"pending"`, "null"},
		{"confirmed", `"reviewed"`, `"confirmed"`, `"Synthetic source review, no access change"`},
	} {
		if stage.name != "initial" {
			status := 200
			operation := "confirmed"
			if stage.name == "pending_applied" {
				f.journal.failStage, status, operation = "applied", 202, "pending"
			} else {
				f.journal.failStage = ""
				if err := f.store.ReconcileFinancial(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			data = b.capture(t, router, sa, "dispute_review_"+stage.name, "POST", "/v1/staff/disputes/"+dispute.ID+"/review", reviewKey, review, financeWireConsumer{"disputeAction", []any{sa.CSRFToken, dispute.ID, "review", review, reviewKey}}, status, "")
			financeWireOperation(t, data, reviewKey, "dispute", dispute.ID, operation)
		}
		data = b.capture(t, router, sa, "disputes_"+stage.name, "GET", "/v1/staff/disputes?limit=20", "", nil, financeWireConsumer{"disputes", []any{}}, 200, "")
		list := financeWireValue[struct {
			Disputes []json.RawMessage `json:"disputes"`
		}](t, data)
		if len(list.Disputes) != 1 {
			t.Fatal("dispute count", len(list.Disputes))
		}
		data = b.capture(t, router, sa, "dispute_"+stage.name, "GET", "/v1/staff/disputes/"+dispute.ID, "", nil, financeWireConsumer{"dispute", []any{dispute.ID}}, 200, "")
		detail := financeWireValue[struct {
			Dispute json.RawMessage `json:"dispute"`
		}](t, data)
		for _, raw := range []json.RawMessage{list.Disputes[0], detail.Dispute} {
			financeWireFields(t, raw, map[string]string{"review_status": stage.status, "review_reason": stage.reason, "operation_status": stage.operation, "amount_paise": `"9223372036854775807"`, "currency": `"USD"`, "order_id": "null", "access_suspended": "false"})
			value := financeWireValue[finance.Dispute](t, raw)
			if value.ID != dispute.ID || value.ProviderStatus != "open" || value.Evidence.PurchaseConsent || value.Evidence.DocumentIDs == nil || len(value.Evidence.DocumentIDs) != 0 {
				t.Fatal("invented dispute association or effect", value)
			}
		}
	}
}

func (b *financeWireBundle) documents(t *testing.T) {
	f := newFinanceFixture(t)
	sa, order, refund, _ := f.approvedRefund(t, payments.RefundRetain)
	invoice := f.invoiceDocument(t, order.Order.ID)
	staff, owner := financeWireRouter(t, f, sa, nil), financeWireRouter(t, f, f.session, nil)
	data := b.capture(t, owner, f.session, "documents_awaiting_approval", "GET", "/v1/orders/"+order.Order.ID+"/documents", "", nil, financeWireConsumer{"orderDocuments", []any{order.Order.ID}}, 200, "")
	page := financeWireValue[finance.DocumentPage](t, data)
	if len(page.Documents) != 1 || page.Documents[0].ID != invoice.ID || page.Documents[0].Status != "awaiting_approval" || page.Documents[0].Number != nil {
		t.Fatal("unapproved document was allocated", page)
	}
	unallocated := financeWireValue[struct {
		Documents []json.RawMessage `json:"documents"`
	}](t, data)
	financeWireFields(t, unallocated.Documents[0], map[string]string{"number": "null", "financial_period": "null", "issued_at": "null", "original_document_id": "null", "sha256": "null"})
	f.approveDocument(t, invoice.ID, f.documentSeries(t, "invoice"), order.Order.Quote.TotalPaise)
	request := uuid.NewString()
	in := finance.RevisionRequest{ExpectedRevision: invoice.Revision}
	data = b.capture(t, staff, sa, "invoice_render_operation", "POST", "/v1/staff/documents/"+invoice.ID+"/render", request, in, financeWireConsumer{"renderDocument", []any{sa.CSRFToken, invoice.ID, in.ExpectedRevision, request}}, 200, "")
	financeWireOperation(t, data, request, "document", invoice.ID, "confirmed")
	work, err := f.store.LoadDocumentWork(f.ctx, invoice.ID)
	if err != nil || work.OperationID != request {
		t.Fatal(work, err)
	}
	// Descriptor fixtures establish JSON projection only; no PDF or stored bytes are asserted.
	artifact := documentFixtureArtifact(invoice.ID)
	if err = f.store.RecordDocumentResult(f.ctx, invoice.ID, request, finance.DocumentResult{Artifact: &artifact}); err != nil {
		t.Fatal(err)
	}
	data = b.capture(t, owner, f.session, "invoice_ready_detail", "GET", "/v1/documents/"+invoice.ID, "", nil, financeWireConsumer{"financeDocument", []any{invoice.ID}}, 200, "")
	ready := financeWireValue[struct {
		Document finance.Document `json:"document"`
	}](t, data).Document
	if ready.Status != "ready" || ready.Number == nil || *ready.Number != "TEST-0001" || ready.IssuedAt == nil || ready.SHA256 == nil || *ready.SHA256 != strings.Repeat("a", 64) || !ready.AllowedActions.Download || ready.AllowedActions.Render {
		t.Fatal("ready document projection", ready)
	}
	b.grants(t, f, owner, f.session, "document", ready.ID, ready.Revision)
	claim := uuid.NewString()
	if _, err = f.store.ClaimRefundDispatch(f.ctx, sa, refund, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, refund, claim)
	if err != nil {
		t.Fatal(err)
	}
	detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_wire_credit", PaymentID: dispatch.Request.PaymentID, Status: "processed", Total: dispatch.Request.Total}, Receipt: refund, MerchantContext: dispatch.MerchantContext}
	observation := capturedObservation(order)
	observation.Refunds = []payments.ProviderRefund{detail.Refund}
	observation.ProcessedRefundPaise, observation.Payment.AmountRefundedPaise = 5000, 5000
	if err = f.store.ObserveRefunds(f.ctx, order.Order.ID, observation, []payments.RefundDetails{detail}); err != nil {
		t.Fatal(err)
	}
	if err = f.store.SyncDocuments(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	page, err = f.store.Documents(f.ctx, f.session, order.Order.ID, 20, "")
	if err != nil || len(page.Documents) != 2 {
		t.Fatal(page, err)
	}
	var credit finance.Document
	for _, item := range page.Documents {
		if item.Kind == "credit_note" {
			credit = item
		}
	}
	if credit.ID == "" || credit.OriginalDocumentID == nil || *credit.OriginalDocumentID != invoice.ID {
		t.Fatal("credit source link", credit)
	}
	f.approveDocument(t, credit.ID, f.documentSeries(t, "credit_note"), 5000)
	creditRequest := uuid.NewString()
	in = finance.RevisionRequest{ExpectedRevision: credit.Revision}
	data = b.capture(t, staff, sa, "credit_render_operation", "POST", "/v1/staff/documents/"+credit.ID+"/render", creditRequest, in, financeWireConsumer{"renderDocument", []any{sa.CSRFToken, credit.ID, in.ExpectedRevision, creditRequest}}, 200, "")
	financeWireOperation(t, data, creditRequest, "document", credit.ID, "confirmed")
	creditWork, err := f.store.LoadDocumentWork(f.ctx, credit.ID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := financeWireValue[finance.DocumentSnapshot](t, creditWork.Snapshot)
	if snapshot.TotalPaise != 5000 || snapshot.OriginalDocument == nil || snapshot.OriginalDocument.DocumentID != invoice.ID || snapshot.OriginalDocument.Number != *ready.Number || snapshot.OriginalDocument.IssuedAt != ready.IssuedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatal("credit lost exact approved original", snapshot.OriginalDocument)
	}
	data = b.capture(t, owner, f.session, "credit_linked_detail", "GET", "/v1/documents/"+credit.ID, "", nil, financeWireConsumer{"financeDocument", []any{credit.ID}}, 200, "")
	linked := financeWireValue[struct {
		Document finance.Document `json:"document"`
	}](t, data).Document
	if linked.Kind != "credit_note" || linked.Status != "render_pending" || linked.OriginalDocumentID == nil || *linked.OriginalDocumentID != invoice.ID || linked.SHA256 != nil {
		t.Fatal("linked credit projection", linked)
	}
	data = b.capture(t, owner, f.session, "documents_linked_list", "GET", "/v1/orders/"+order.Order.ID+"/documents", "", nil, financeWireConsumer{"orderDocuments", []any{order.Order.ID}}, 200, "")
	if got := financeWireValue[finance.DocumentPage](t, data); len(got.Documents) != 2 {
		t.Fatal("linked list count", got)
	}
	data = b.capture(t, staff, sa, "staff_documents_linked_list", "GET", "/v1/staff/documents?limit=20", "", nil, financeWireConsumer{"staffDocuments", []any{}}, 200, "")
	if got := financeWireValue[finance.DocumentPage](t, data); len(got.Documents) != 2 || got.NextCursor != nil {
		t.Fatal("staff linked list", got)
	}
}

func (b *financeWireBundle) exports(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "admin")
	scope := finance.ExportScope{Kind: "batch", ID: f.request.BatchID}
	exportGrant(t, f, actor, scope, nil)
	router := financeWireRouter(t, f, actor, nil)
	data := b.capture(t, router, actor, "export_owned_scopes", "GET", "/v1/finance/export-scopes", "", nil, financeWireConsumer{"exportScopes", []any{}}, 200, "")
	scopes := financeWireValue[finance.ExportScopes](t, data)
	if len(scopes.Scopes) != 1 || scopes.Scopes[0] != scope || scopes.MaxRows != 10000 || scopes.MaxDays != 31 || strings.Join(scopes.Datasets, ",") != "payments,refunds" {
		t.Fatal("owned export scope", scopes)
	}
	in := finance.ExportRequest{Dataset: "payments", Scope: scope, From: "2026-01-01", To: "2026-01-02"}
	attemptPath := "/v1/finance/export-attempt?dataset=payments&scope_kind=batch&scope_id=" + scope.ID + "&from=2026-01-01&to=2026-01-02"
	data = b.capture(t, router, actor, "export_attempt_empty", "GET", attemptPath, "", nil, financeWireConsumer{"exportAttempt", []any{in}}, 200, "")
	attempt := financeWireValue[finance.ExportAttempt](t, data)
	if attempt.Attempt != nil || !attempt.AllowedActions.CreateNew {
		t.Fatal("empty attempt", attempt)
	}
	key := uuid.NewString()
	data = b.capture(t, router, actor, "export_create_confirmed", "POST", "/v1/finance/exports", key, in, financeWireConsumer{"createExport", []any{actor.CSRFToken, in, key}}, 201, "")
	financeWireOperation(t, data, key, "export", key, "confirmed")
	data = b.capture(t, router, actor, "export_attempt_current", "GET", attemptPath, "", nil, financeWireConsumer{"exportAttempt", []any{in}}, 200, "")
	attempt = financeWireValue[finance.ExportAttempt](t, data)
	if attempt.Attempt == nil || attempt.Attempt.OperationID != key || attempt.AllowedActions.CreateNew {
		t.Fatal("current export lost", attempt)
	}
	if _, err := f.store.LoadExportWork(f.ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordExportResult(f.ctx, key, key, exportResult(key)); err != nil {
		t.Fatal(err)
	}
	data = b.capture(t, router, actor, "exports_ready_list", "GET", "/v1/finance/exports?limit=20", "", nil, financeWireConsumer{"exports", []any{}}, 200, "")
	page := financeWireValue[finance.ExportPage](t, data)
	if len(page.Exports) != 1 || page.Exports[0].ID != key || page.Exports[0].Status != "ready" || page.NextCursor != nil {
		t.Fatal("owned export list", page)
	}
	data = b.capture(t, router, actor, "export_ready_detail", "GET", "/v1/finance/exports/"+key, "", nil, financeWireConsumer{"financeExport", []any{key}}, 200, "")
	view := financeWireValue[struct {
		Export finance.Export `json:"export"`
	}](t, data).Export
	if view.ID != key || view.Scope != scope || view.Status != "ready" || view.RowCount == nil || *view.RowCount != 0 || view.ExpiresAt == nil || !view.AllowedActions.Download || view.ErrorCode != nil {
		t.Fatal("ready export projection", view)
	}
	b.grants(t, f, router, actor, "export", key, 0)
}

func (b *financeWireBundle) grants(t *testing.T, f financeFixture, router http.Handler, actor identity.Session, kind, id string, revision uint64) {
	t.Helper()
	key := uuid.NewString()
	path := "/v1/finance/exports/" + id + "/download"
	var body any = map[string]any{}
	consumer := financeWireConsumer{"exportDownload", []any{actor.CSRFToken, id, key}}
	if kind == "document" {
		path = "/v1/documents/" + id + "/download"
		body = finance.RevisionRequest{ExpectedRevision: revision}
		consumer = financeWireConsumer{"documentDownload", []any{actor.CSRFToken, id, revision, key}}
	}
	var first finance.DownloadGrant
	for _, suffix := range []string{"create", "same_key"} {
		data := b.capture(t, router, actor, kind+"_grant_"+suffix, "POST", path, key, body, consumer, 200, "")
		grant := financeWireValue[finance.DownloadGrant](t, data)
		if grant.DownloadID != key || grant.ContentPath != "/v1/downloads/"+key || grant.ExpiresAt.IsZero() {
			t.Fatal("grant identity", grant)
		}
		if suffix == "create" {
			first = grant
		} else if grant != first {
			t.Fatal("same key renewed grant", first, grant)
		}
	}
	var storedActor, storedResource string
	var lifetime bool
	if err := f.pool.QueryRow(f.ctx, "SELECT actor_id::text,resource_id::text,expires_at=created_at+interval '120 seconds' FROM app.finance_downloads WHERE id=$1", key).Scan(&storedActor, &storedResource, &lifetime); err != nil || storedActor != actor.Account.ID || storedResource != id || !lifetime {
		t.Fatal("immutable grant binding/lifetime", storedActor, storedResource, lifetime, err)
	}
}

func TestFinanceWireCaptureRequiresDatabase(t *testing.T) {
	for _, present := range []string{"neither", "TEST_DATABASE_URL", "TEST_MIGRATION_DATABASE_URL"} {
		t.Run(present, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "capture.json")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, "fish", "--no-config", "-c", `exec "$argv[1]" -test.run '^TestDisposableFinanceWireCapture$' -test.count=1`, "--", binary)
			for _, value := range os.Environ() {
				if !strings.HasPrefix(value, "TEST_DATABASE_URL=") && !strings.HasPrefix(value, "TEST_MIGRATION_DATABASE_URL=") && !strings.HasPrefix(value, "FINANCE_WIRE_CAPTURE=") && !strings.HasPrefix(value, "FINANCE_WIRE_CAPTURE_COMMAND=") {
					command.Env = append(command.Env, value)
				}
			}
			command.Env = append(command.Env, "FINANCE_WIRE_CAPTURE="+path)
			if present != "neither" {
				command.Env = append(command.Env, present+"=postgres://unused@127.0.0.1:1/lawyerbano_test?sslmode=disable")
			}
			out, runErr := command.CombinedOutput()
			if runErr == nil || ctx.Err() != nil || !bytes.Contains(out, []byte("capture missing required case")) {
				t.Fatalf("skipped setup did not fail capture completeness: err=%v output=%s", runErr, out)
			}
			if _, err = os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("skipped setup produced capture output", err)
			}
		})
	}
}

func (b *financeWireBundle) write(t *testing.T) {
	t.Helper()
	path := os.Getenv("FINANCE_WIRE_CAPTURE")
	if path == "" {
		return
	}
	required := []string{
		"refund_execute_confirmed_202", "refund_execute_same_key_202", "refund_request_pending_202", "refund_request_recovered_201", "refund_request_payload_conflict_409",
		"report_request", "reconciliation_held", "settlement_exact_unknowns",
		"disputes_initial", "dispute_initial", "dispute_review_pending_applied", "disputes_pending_applied", "dispute_pending_applied", "dispute_review_confirmed", "disputes_confirmed", "dispute_confirmed",
		"documents_awaiting_approval", "invoice_render_operation", "invoice_ready_detail", "document_grant_create", "document_grant_same_key", "credit_render_operation", "credit_linked_detail", "documents_linked_list", "staff_documents_linked_list",
		"export_owned_scopes", "export_attempt_empty", "export_create_confirmed", "export_attempt_current", "exports_ready_list", "export_ready_detail", "export_grant_create", "export_grant_same_key",
	}
	observed := make(map[string]bool, len(b.Cases))
	for _, item := range b.Cases {
		if observed[item.ID] || !json.Valid([]byte(item.Body)) {
			t.Fatal("capture requires unique observed cases with raw JSON bodies")
		}
		observed[item.ID] = true
	}
	for _, id := range required {
		if !observed[id] {
			t.Fatal("capture missing required case", id)
		}
	}
	if len(observed) != len(required) {
		t.Fatal("capture contains an unrecognized case")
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
