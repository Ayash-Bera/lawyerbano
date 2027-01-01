package db_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

type commercialPreviewProvider struct {
	*cashfreeFixtureProvider
	details map[string]payments.RefundDetails
}

func (p *commercialPreviewProvider) CreateRefund(_ context.Context, r payments.RefundRequest) (payments.RefundDetails, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d, ok := p.details[r.Receipt]; ok {
		return d, nil
	}
	b := fixtureCashfreeBinding
	d := payments.RefundDetails{Receipt: r.Receipt, MerchantContext: b.MerchantContext, Refund: payments.ProviderRefund{ID: "fixture-refund-" + r.Receipt, PaymentID: r.PaymentID, Total: r.Total, Status: "pending", Binding: &b}}
	p.details[r.Receipt] = d
	return d, nil
}
func (p *commercialPreviewProvider) FetchRefund(_ context.Context, id, _ string) (payments.RefundDetails, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.details {
		if d.Refund.ID == id {
			return d, nil
		}
	}
	return payments.RefundDetails{}, payments.ErrInvalidProviderResponse
}
func (p *commercialPreviewProvider) ListRefunds(_ context.Context, payment string, _ payments.PageQuery) (payments.RefundDetailPage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := payments.RefundDetailPage{Items: []payments.RefundDetails{}, Complete: true}
	for _, d := range p.details {
		if d.Refund.PaymentID == payment {
			out.Items = append(out.Items, d)
		}
	}
	return out, nil
}

type commercialPreviewObjects struct{ attachments.ObjectStore }

func (commercialPreviewObjects) Read(context.Context, attachments.ObjectRef) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("The deed is recorded.\n")), nil
}

type commercialPreviewScenario struct {
	SessionPath string `json:"session_path"`
	OrderID     string `json:"order_id"`
	ChoiceID    string `json:"choice_id"`
	OfferID     string `json:"offer_id"`
	session     identity.Session
}
type commercialPreviewNotification struct {
	DocumentID string `json:"document_id"`
	AccountID  string `json:"account_id"`
	Key        string `json:"key"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	ActionURL  string `json:"action_url"`
	State      string `json:"state"`
}
type commercialPreviewSender struct {
	mu       sync.Mutex
	document string
	fail     bool
	events   []commercialPreviewNotification
}

func (*commercialPreviewSender) Binding() string { return "nonproduction-recording-invoice-email" }
func (s *commercialPreviewSender) Send(_ context.Context, r announcements.SendRequest) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := "sent"
	if s.fail {
		state = "failed"
	}
	link := ""
	for _, line := range strings.Split(r.Notice.Body, "\n") {
		if strings.HasPrefix(line, "Open your account to download: ") {
			link = strings.TrimPrefix(line, "Open your account to download: ")
		}
	}
	s.events = append(s.events, commercialPreviewNotification{DocumentID: s.document, AccountID: r.AccountID, Key: r.IdempotencyKey, Title: r.Notice.Title, Body: r.Notice.Body, ActionURL: link, State: state})
	if s.fail {
		return "", announcements.ErrDelivery
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(r.IdempotencyKey)).String(), nil
}

func (s *commercialPreviewSender) notifications() []commercialPreviewNotification {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]commercialPreviewNotification{}, s.events...)
}

func assessmentCommercialPreview(t *testing.T, f assessmentFixture, origin, address string, stop chan struct{}, renderer finance.DocumentRenderer, image, manifest string) http.Handler {
	t.Helper()
	f = cashfreeFixtureStore(f)
	policy := attachments.ScanPolicy{ConfigVersion: "download-fixture", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 24 * time.Hour, Formats: []string{"text/plain"}}
	files := db.NewAttachmentStore(f.pool, db.NewCourseworkStore(f.pool, f.accounts, f.store), policy)
	f.api.SetResourceStore(files)
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	fileService, e := attachments.NewService(files, commercialPreviewObjects{}, downloadWaitScanner{}, attachments.Options{TempDir: dir, FilesOrigin: "https://files.example.test", GrantKey: bytes.Repeat([]byte{49}, 32), GrantTTL: time.Minute, TransferTimeout: 4 * time.Second, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 2, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: policy})
	if e != nil {
		t.Fatal(e)
	}
	certificate := f.choice
	certificate.ID = uuid.NewString()
	certificate.Title = "NONPRODUCTION assessment only"
	certificate.TotalPaise = 29900
	certificate.Commercial = &assessments.Commercial{Version: 1, Tier: "certificate", Resources: []assessments.ResourceInclusion{}}
	if e = f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &certificate}); e != nil {
		t.Fatal(e)
	}
	if e = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: certificate.ID, Published: true, ApprovalRef: "NONPRODUCTION 299 fixture"}); e != nil {
		t.Fatal(e)
	}
	provider := &commercialPreviewProvider{cashfreeFixtureProvider: newCashfreeFixtureProvider(), details: map[string]payments.RefundDetails{}}
	registry, e := payments.NewGatewayRegistry(payments.GatewayEntry{Binding: fixtureCashfreeBinding, Provider: provider})
	if e != nil {
		t.Fatal(e)
	}
	service := assessments.NewGatewayService(f.api, registry)
	auth := certificateBrowserAuth{productBrowserAuth: productBrowserAuth{accounts: f.accounts, tokens: map[string]identity.Digest{}}, states: map[identity.Key]identity.SecurityState{}}
	scenarios := map[string]commercialPreviewScenario{}
	tokens := map[string]string{}
	for _, name := range []string{"single", "resources", "pending_refund", "started", "expired_refund", "missing_time", "delivery_failure", "outsider"} {
		session := f.actor(t, "student")
		token := uuid.NewString()
		tokens[name] = token
		auth.tokens[token] = session.AccessHash
		auth.states[session.Key] = identity.SecurityState{Exists: true}
		choice := f.choice
		if name == "single" {
			choice = certificate
		}
		scenario := commercialPreviewScenario{SessionPath: "/__test/commercial/session/" + name, ChoiceID: choice.ID, OfferID: choice.Items[0].OfferID, session: session}
		if name != "outsider" {
			order, e := service.Create(f.ctx, session, uuid.NewString(), assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true, CustomerPhone: "9876543210"})
			if e != nil {
				t.Fatal("commercial order", name, e)
			}
			if e = provider.setState(order.ID, "success"); e != nil {
				t.Fatal(e)
			}
			provider.mu.Lock()
			record := provider.orders["a_"+strings.ReplaceAll(order.ID, "-", "")]
			at := time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)
			if name == "expired_refund" {
				at = at.Add(-8 * 24 * time.Hour)
			}
			if name != "missing_time" {
				record.payment.CapturedAt = &at
			}
			provider.mu.Unlock()
			if _, e = service.ReconcileAccount(f.ctx, session, order.ID); e != nil {
				t.Fatal("commercial capture", e)
			}
			scenario.OrderID = order.ID
			if name == "started" {
				if _, e = f.api.Start(f.ctx, session, uuid.NewString(), assessments.Start{OfferID: scenario.OfferID, Name: "NONPRODUCTION started learner"}); e != nil {
					t.Fatal(e)
				}
			}
			if name == "resources" || name == "pending_refund" || name == "delivery_failure" {
				local := f
				local.session = session
				local.choice = choice
				billing := invoiceApprovalFixture(t, local, fixtureCashfreeBinding.MerchantContext)
				f.api.SetInvoiceOptions(db.AssessmentInvoiceOptions{ImageID: image, ManifestSHA256: manifest, AppOrigin: origin, DeliveryEnabled: true})
				if e = f.api.ApproveBilling(f.ctx, f.staff, order.ID, uuid.NewString(), billing); e != nil {
					t.Fatal("commercial billing", e)
				}
			}
		}
		scenarios[name] = scenario
	}
	outsider := scenarios["outsider"]
	outsider.OrderID = scenarios["resources"].OrderID
	scenarios["outsider"] = outsider
	f.api.SetInvoiceOptions(db.AssessmentInvoiceOptions{ImageID: image, ManifestSHA256: manifest, AppOrigin: origin, DeliveryEnabled: true})
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: origin}
	account.SetReady(true)
	objects := newPipelineObjects(t)
	sender := &commercialPreviewSender{events: []commercialPreviewNotification{}}
	documentService := finance.NewDocumentService(f.api, renderer, objects.store, image, manifest)
	// Browser work outlives the fixture's 90-second setup context.
	control := newPreviewDocumentControl(t.Context(), 3*time.Minute, func(ctx context.Context, name, delivery string) ([]assessments.Invoice, error) {
		s := scenarios[name]
		if e := f.api.SyncAssessmentDocuments(ctx); e != nil {
			return nil, &previewDocumentFailure{"sync", e}
		}
		invoices, e := f.api.Invoices(ctx, s.session, s.OrderID)
		if e != nil {
			return nil, &previewDocumentFailure{"invoices", e}
		}
		for _, v := range invoices {
			if _, e = f.api.RequestInvoiceDelivery(ctx, s.session, v.ID, uuid.NewString()); e != nil {
				return nil, &previewDocumentFailure{"request_delivery", e}
			}
		}
		queue := db.NewStore(f.pool, []byte("commercial-document-fixture-key"))
		for range 20 {
			msg, e := queue.Next(ctx)
			if e != nil {
				return nil, &previewDocumentFailure{"queue_read", e}
			}
			if msg == nil {
				break
			}
			id, found, e := f.api.AssessmentDocumentTask(ctx, *msg)
			if e != nil {
				return nil, &previewDocumentFailure{"task_lookup", e}
			}
			if !found {
				return nil, &previewDocumentFailure{"task_lookup", errors.New("unexpected fixture task")}
			}
			workCtx, e := f.store.BeginPaymentDelivery(ctx, *msg)
			if e != nil {
				return nil, &previewDocumentFailure{"delivery_fence", e}
			}
			work, e := f.api.LoadDocumentWork(workCtx, id)
			if e != nil {
				return nil, &previewDocumentFailure{"load_work", e}
			}
			key := "finance/documents/" + id + ".pdf"
			objects.mu.Lock()
			if objects.objects[key] == nil {
				objects.objects[key] = &pipelineObject{}
			}
			objects.mu.Unlock()
			ready, e := f.api.AssessmentDocumentReady(workCtx, id)
			if e == nil && !ready {
				e = documentService.Process(workCtx, id)
			}
			if e != nil {
				return nil, &previewDocumentFailure{"render", e}
			}
			sender.document = id
			sender.fail = work.OrderID == scenarios["delivery_failure"].OrderID
			if work.OrderID == s.OrderID {
				sender.fail = delivery == "failed"
			}
			e = f.api.DeliverAssessmentDocument(workCtx, id, sender)
			if e != nil && !errors.Is(e, announcements.ErrDelivery) {
				return nil, &previewDocumentFailure{"delivery", e}
			}
			if e == nil {
				if e = f.store.CompletePaymentDelivery(workCtx); e == nil {
					e = queue.Archive(ctx, *msg)
				}
			} else {
				e = queue.Fail(ctx, *msg, "handler_failed", false)
			}
			if e != nil {
				return nil, &previewDocumentFailure{"queue_result", e}
			}
		}
		invoices, e = f.api.Invoices(ctx, s.session, s.OrderID)
		if e != nil {
			return nil, &previewDocumentFailure{"final_invoices", e}
		}
		return invoices, nil
	})
	t.Cleanup(control.close)
	handler := api.New(api.Options{Identity: account, Origins: []string{origin}, Ready: f.pool.Ping, Assessments: &api.AssessmentOptions{Repository: f.api, Service: service, PaymentsEnabled: true, RateLimiter: db.NewStore(f.pool, bytes.Repeat([]byte{49}, 32)), Resources: f.api, ResourceFiles: fileService, Refunds: f.api, RefundsEnabled: true, Invoices: f.api, InvoiceObjects: objects.store, InvoicesEnabled: true}})
	var mu sync.Mutex
	var stopped sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Host != address {
			http.Error(w, "Loopback fixture host required", 403)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/__test/") {
			handler.ServeHTTP(w, r)
			return
		}
		if r.URL.RawQuery != "" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != origin) || (r.Method == "POST" && r.Header.Get("Origin") != origin) {
			http.Error(w, "Invalid local control", 403)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		write := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
		switch {
		case r.Method == "GET" && r.URL.Path == "/__test/commercial/fixture":
			write(map[string]any{"nonproduction": true, "offers": f.offers, "choices": map[string]assessments.Choice{"certificate": certificate, "resources": f.choice}, "scenarios": scenarios, "provider": "local recording only"})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/commercial/session/"):
			name := strings.TrimPrefix(r.URL.Path, "/__test/commercial/session/")
			s, ok := scenarios[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			cookie, e := account.Cookies.Session(tokens[name], s.session, time.Now())
			if e != nil {
				http.Error(w, "Session unavailable", 503)
				return
			}
			http.SetCookie(w, cookie)
			http.Redirect(w, r, origin+"/account", 303)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/__test/commercial/refund/"):
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__test/commercial/refund/"), "/processed")
			s, ok := scenarios[name]
			if !ok || !strings.HasSuffix(r.URL.Path, "/processed") {
				http.NotFound(w, r)
				return
			}
			current, e := f.api.Refund(r.Context(), s.session, s.OrderID)
			if e != nil || current.ID == "" {
				http.Error(w, "Existing refund required", 409)
				return
			}
			provider.mu.Lock()
			d, ok := provider.details[current.ID]
			if ok {
				d.Refund.Status = "processed"
				provider.details[current.ID] = d
				record := provider.orders["a_"+strings.ReplaceAll(s.OrderID, "-", "")]
				record.refunds = []payments.ProviderRefund{d.Refund}
				record.payment.AmountRefundedPaise = d.Refund.Total.AmountPaise
			}
			provider.mu.Unlock()
			if !ok {
				http.Error(w, "Provider intent required", 409)
				return
			}
			w.WriteHeader(204)
		case (r.Method == "POST" || r.Method == "GET") && strings.HasPrefix(r.URL.Path, "/__test/commercial/documents/"):
			name := strings.TrimPrefix(r.URL.Path, "/__test/commercial/documents/")
			_, ok := scenarios[name]
			if !ok || renderer == nil {
				http.Error(w, "Pinned renderer required", 503)
				return
			}
			control.serve(w, r, name)
		case r.Method == "GET" && r.URL.Path == "/__test/commercial/notifications":
			write(map[string]any{"notifications": sender.notifications()})
		case r.Method == "POST" && r.URL.Path == "/__test/stop":
			stopped.Do(func() { control.cancel(); close(stop) })
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	})
}
