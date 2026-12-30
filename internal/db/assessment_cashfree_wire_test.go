package db_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestCashfreeAssessmentHTTPWire(t *testing.T) {
	f := cashfreeFixtureStore(newAssessmentFixture(t))
	var mu sync.Mutex
	var order map[string]any
	var paid, refunded, refundReadFailure bool
	creates := 0
	now := time.Now().UTC().Format(time.RFC3339)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("x-client-id") != "local-client" || r.Header.Get("x-client-secret") != "local-secret" || r.Header.Get("x-api-version") != "2026-01-01" {
			http.Error(w, "Invalid fixture credentials", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" && r.URL.Path == "/pg/orders" {
			var request map[string]any
			decoder := json.NewDecoder(r.Body)
			decoder.UseNumber()
			if decoder.Decode(&request) != nil {
				http.Error(w, "Invalid fixture request", 400)
				return
			}
			tags, ok := request["order_tags"].(map[string]any)
			if !ok || tags["local_order_id"] != r.Header.Get("x-idempotency-key") {
				http.Error(w, "Missing original identity", 400)
				return
			}
			creates++
			order = map[string]any{"entity": "order", "cf_order_id": "1001", "order_id": request["order_id"], "order_amount": request["order_amount"], "order_currency": request["order_currency"], "order_tags": request["order_tags"], "customer_details": request["customer_details"], "order_expiry_time": request["order_expiry_time"], "created_at": now, "payment_session_id": "local_session_only", "order_status": "ACTIVE"}
			// Persist the simulated provider order, then lose its response body.
			_, _ = w.Write([]byte(`{"truncated":`))
			return
		}
		if order == nil || r.Method != "GET" {
			http.NotFound(w, r)
			return
		}
		path := "/pg/orders/" + order["order_id"].(string)
		switch r.URL.Path {
		case path:
			if paid {
				order["order_status"] = "PAID"
			}
			_ = json.NewEncoder(w).Encode(order)
		case path + "/payments":
			items := []any{}
			if paid {
				items = append(items, map[string]any{"entity": "payment", "cf_payment_id": "2001", "order_id": order["order_id"], "order_amount": order["order_amount"], "order_currency": "INR", "payment_amount": order["order_amount"], "payment_currency": "INR", "payment_time": now, "payment_status": "SUCCESS", "is_captured": true})
			}
			_ = json.NewEncoder(w).Encode(items)
		case path + "/refunds":
			if refundReadFailure {
				http.Error(w, "Fixture refund read unavailable", 503)
				return
			}
			items := []any{}
			if refunded {
				items = append(items, map[string]any{"entity": "refund", "cf_refund_id": "3001", "cf_payment_id": "2001", "order_id": order["order_id"], "refund_id": "local-refund", "refund_amount": json.Number("1.00"), "refund_currency": "INR", "refund_status": "SUCCESS", "created_at": now})
			}
			_ = json.NewEncoder(w).Encode(items)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	endpoint, e := url.Parse(server.URL)
	if e != nil {
		t.Fatal(e)
	}
	transport := financeWireTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "sandbox.cashfree.com" {
			return nil, errors.New("fixture rejects non-sandbox authority")
		}
		copy := r.Clone(r.Context())
		u := *r.URL
		u.Scheme, u.Host = endpoint.Scheme, endpoint.Host
		copy.URL = &u
		return server.Client().Transport.RoundTrip(copy)
	})
	provider, e := payments.NewCashfree(payments.CashfreeConfig{Enabled: true, ClientID: "local-client", ClientSecret: "local-secret", MerchantAccountID: "fixture", Environment: "sandbox", APIVersion: "2026-01-01", ReturnURL: "https://fixture.example/assessments/checkout/{local_order_id}"}, transport)
	if e != nil {
		t.Fatal(e)
	}
	registry, e := payments.NewGatewayRegistry(payments.GatewayEntry{Binding: fixtureCashfreeBinding, Provider: provider})
	if e != nil {
		t.Fatal(e)
	}
	service := assessments.NewGatewayService(f.api, registry)
	id := uuid.NewString()
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true}
	o, e := service.Create(f.ctx, f.session, id, in)
	if e != nil || o.Checkout == nil || o.Checkout.Provider != "cashfree" {
		t.Fatal("real adapter create recovery", e)
	}
	if _, e = service.Create(f.ctx, f.session, id, in); e != nil {
		t.Fatal(e)
	}
	mu.Lock()
	count := creates
	paid = true
	mu.Unlock()
	if count != 1 {
		t.Fatal("repeated provider create", count)
	}
	o, e = service.ReconcileAccount(f.ctx, f.session, id)
	if e != nil || o.Status != "paid" {
		t.Fatal("real adapter capture", o.Status, e)
	}
	mu.Lock()
	raw, e := json.Marshal(map[string]any{"type": "PAYMENT_SUCCESS_WEBHOOK", "event_time": now, "data": map[string]any{"order": map[string]any{"order_id": order["order_id"], "order_amount": order["order_amount"], "order_currency": "INR"}, "payment": map[string]any{"cf_payment_id": "2001", "payment_amount": order["order_amount"], "payment_currency": "INR", "payment_time": now, "payment_status": "SUCCESS"}}})
	mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	timestamp := fmt.Sprint(time.Now().UnixMilli())
	mac := hmac.New(sha256.New, []byte("local-secret"))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write(raw)
	event, e := provider.VerifyCashfreeWebhook(raw, base64.StdEncoding.EncodeToString(mac.Sum(nil)), timestamp)
	if e != nil {
		t.Fatal("real raw signature", e)
	}
	for n := 0; n < 2; n++ {
		duplicate, e := f.store.Intake(f.ctx, event.EventID, event)
		if e != nil || duplicate != (n == 1) {
			t.Fatal("real event intake", e)
		}
	}
	var eventID string
	if e = f.pool.QueryRow(f.ctx, "SELECT id FROM app.payment_events WHERE event_id=$1", event.EventID).Scan(&eventID); e != nil {
		t.Fatal(e)
	}
	if got, e := f.store.EventOrder(f.ctx, eventID); e != nil || got != id {
		t.Fatal("real event routing", got, e)
	}
	legacyStore := db.NewPaymentStore(f.pool, f.accounts, f.journal, db.PaymentOptions{MerchantContext: "acc_test:test"})
	if e = legacyStore.CompleteEvent(f.ctx, eventID); !errors.Is(e, checkout.ErrConflict) {
		t.Fatal("foreign provider completed event", e)
	}
	if e = f.store.CompleteEvent(f.ctx, eventID); e != nil {
		t.Fatal("real event completion", e)
	}
	var completed bool
	if e = f.pool.QueryRow(f.ctx, "SELECT processed_at IS NOT NULL FROM app.payment_events WHERE id=$1", eventID).Scan(&completed); e != nil || !completed {
		t.Fatal("event completion not persisted", e)
	}
	mu.Lock()
	refundReadFailure = true
	mu.Unlock()
	if e = service.Reconcile(f.ctx, id); e == nil {
		t.Fatal("missing refund evidence accepted")
	}
	held, e := f.api.Order(f.ctx, f.session, id)
	if e != nil || held.Status != "held" {
		t.Fatal("refund read did not hold prior paid access", held.Status, e)
	}
	mu.Lock()
	refundReadFailure = false
	refunded = true
	mu.Unlock()
	o, e = service.ReconcileAccount(f.ctx, f.session, id)
	if e != nil || o.PaymentState != "refunded" {
		t.Fatal("real adapter refund", o.Status, e)
	}
	if strings.Contains(string(raw), "local-secret") {
		t.Fatal("fixture secret in webhook")
	}
}
