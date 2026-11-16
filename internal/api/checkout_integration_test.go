package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type localPaymentTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (p localPaymentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "api.razorpay.com" {
		return nil, fmt.Errorf("unexpected fixture origin")
	}
	clone := r.Clone(r.Context())
	address := *r.URL
	address.Scheme = p.target.Scheme
	address.Host = p.target.Host
	clone.URL = &address
	clone.Host = address.Host
	return p.base.RoundTrip(clone)
}
func signedPayment(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func runPurchaseHTTPJourney(t *testing.T, ctx context.Context, ownerURL string, pool *pgxpool.Pool, accounts *db.IdentityStore, securityJournal *diskTestJournal, identityOptions *IdentityOptions, cookie *http.Cookie, csrf, student string) {
	t.Helper()
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE app.recovery_barrier SET held=false")
	defer exec("UPDATE app.recovery_barrier SET held=true")
	journal := &diskTestJournal{directory: t.TempDir()}
	repository := db.NewPaymentStore(pool, accounts, journal, db.PaymentOptions{MerchantContext: "acc_local:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})
	var mu sync.Mutex
	orders := map[string]map[string]any{}
	byReceipt := map[string]string{}
	paid := map[string]bool{}
	created := 0
	var delayedOrder string
	var cutoff, fetchStarted time.Time
	orderJSON := func(id string) map[string]any {
		base := orders[id]
		copy := map[string]any{}
		for k, v := range base {
			copy[k] = v
		}
		if paid[id] {
			copy["status"] = "paid"
			copy["amount_paid"] = int64(11800)
			copy["amount_due"] = 0
			copy["attempts"] = 1
		}
		return copy
	}
	paymentJSON := func(id string) map[string]any {
		return map[string]any{"id": "pay_" + strings.TrimPrefix(id, "order_"), "entity": "payment", "order_id": id, "status": "captured", "amount": 11800, "currency": "INR", "captured": true, "amount_refunded": 0, "created_at": time.Now().Unix()}
	}
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "rzp_test_local" || password != "local-key-secret" {
			http.Error(w, "credential mismatch", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "POST" && r.URL.Path == "/v1/orders" {
			var in struct {
				Amount            int64 `json:"amount"`
				Currency, Receipt string
				Partial           bool `json:"partial_payment"`
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || in.Amount != 11800 || in.Currency != "INR" || in.Partial {
				http.Error(w, "bad immutable request", 400)
				return
			}
			created++
			if byReceipt[in.Receipt] != "" {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "BAD_REQUEST_ERROR", "description": "duplicate receipt"}})
				return
			}
			id := "order_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			orders[id] = map[string]any{"id": id, "entity": "order", "receipt": in.Receipt, "amount": in.Amount, "currency": in.Currency, "status": "created", "amount_paid": 0, "amount_due": in.Amount, "attempts": 0, "partial_payment": false, "created_at": time.Now().Unix()}
			byReceipt[in.Receipt] = id
			json.NewEncoder(w).Encode(orderJSON(id))
			return
		}
		if r.URL.Path == "/v1/orders" {
			items := []any{}
			if id := byReceipt[r.URL.Query().Get("receipt")]; id != "" {
				items = append(items, orderJSON(id))
			}
			json.NewEncoder(w).Encode(map[string]any{"entity": "collection", "count": len(items), "items": items})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/orders/") {
			id := strings.TrimPrefix(r.URL.Path, "/v1/orders/")
			if strings.HasSuffix(id, "/payments") {
				id = strings.TrimSuffix(id, "/payments")
				items := []any{}
				if paid[id] {
					items = append(items, paymentJSON(id))
				}
				json.NewEncoder(w).Encode(map[string]any{"entity": "collection", "count": len(items), "items": items})
				return
			}
			json.NewEncoder(w).Encode(orderJSON(id))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/payments/") {
			id := strings.TrimPrefix(r.URL.Path, "/v1/payments/")
			if strings.HasSuffix(id, "/refunds") {
				json.NewEncoder(w).Encode(map[string]any{"entity": "collection", "count": 0, "items": []any{}})
				return
			}
			order := "order_" + strings.TrimPrefix(id, "pay_")
			if order == delayedOrder {
				fetchStarted = time.Now()
				timer := time.NewTimer(time.Until(cutoff.Add(20 * time.Millisecond)))
				defer timer.Stop()
				select {
				case <-r.Context().Done():
					return
				case <-timer.C:
				}
			}
			json.NewEncoder(w).Encode(paymentJSON(order))
			return
		}
		http.NotFound(w, r)
	}))
	defer fixture.Close()
	target, _ := url.Parse(fixture.URL)
	provider, err := payments.NewRazorpay(payments.RazorpayConfig{Enabled: true, KeyID: "rzp_test_local", KeySecret: "local-key-secret", MerchantAccountID: "acc_local", Mode: "test", WebhookSecrets: []string{"local-webhook-secret"}}, localPaymentTransport{target, fixture.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	service := checkout.NewService(repository, provider)
	paymentOptions := &PaymentOptions{Enabled: true, Repository: repository, Provider: provider, Service: service}
	router := New(Options{Catalog: db.NewStore(pool, []byte(strings.Repeat("y", 32))), Origins: []string{"http://127.0.0.1:3104"}, Identity: identityOptions, Payments: paymentOptions})
	request := func(method, path, key, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Origin", "http://127.0.0.1:3104")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", key)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	seed := func(start time.Time) checkout.QuoteRequest {
		t.Helper()
		course, batch, price, policy, instructor, assignment := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
		for _, id := range []string{price, policy, assignment} {
			intent, result := []byte(`{"epoch":1}`), []byte(`{}`)
			exec("INSERT INTO app.security_operations(id,kind,request_hash,intent_body,result_body,state) VALUES($1,'local_test',$2,$3,$4,'confirmed')", id, make([]byte, 32), intent, result)
			receipt, _ := json.Marshal(map[string]any{"epoch": int64(1), "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(intent)), "result": json.RawMessage(result)})
			for _, e := range []recovery.Evidence{{OperationID: id, Kind: "local_test", Stage: "intent", Body: intent}, {OperationID: id, Kind: "local_test", Stage: "applied", Body: receipt}} {
				if err := securityJournal.Record(ctx, e); err != nil {
					t.Fatal(err)
				}
			}
		}
		exec("INSERT INTO app.courses(id,slug,title,summary,description,published,content_approval_ref) VALUES($1,$2,'Local HTTP payment','Local fixture','Local fixture only',true,'test-only')", course, "local-payment-"+course)
		exec("INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at,published,schedule_disclosure,schedule_approval_ref) VALUES($1,$2,'Local batch',$3,clock_timestamp()-interval '1 hour',$3,true,'Local fixture schedule','test-only')", batch, course, start)
		exec("INSERT INTO app.catalog_price_versions(id,batch_id,total_paise,currency,tax_inclusive,tax_approval_ref) VALUES($1,$2,11800,'INR',true,'test-only')", price, batch)
		exec("INSERT INTO app.catalog_policy_versions(id,course_id,terms,approval_ref) VALUES($1,$2,'Local fixture terms','test-only')", policy, course)
		exec("UPDATE app.batches SET price_version_id=$2,policy_version_id=$3 WHERE id=$1", batch, price, policy)
		exec("INSERT INTO app.accounts(id,provider_subject,role,name) VALUES($1,$2,'instructor','Local fixture instructor')", instructor, "test|"+instructor)
		exec("INSERT INTO app.instructor_assignments(id,course_id,batch_id,account_id,grantor_id,starts_at,operation_id) VALUES($1,$2,$3,$4,$5,clock_timestamp(),$1)", assignment, course, batch, instructor, student)
		exec(`INSERT INTO app.tax_profile_versions(id,price_version_id,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components) VALUES($1,$2,'test-only','test-only',11800,10000,1800,'[{"label":"Local component","amount_paise":1800}]')`, uuid.NewString(), price)
		return checkout.QuoteRequest{BatchID: batch, PriceVersionID: price, PolicyVersionID: policy}
	}
	for _, late := range []bool{false, true} {
		start := time.Now().Add(time.Hour)
		if late {
			start = time.Now().Add(4 * time.Second)
		}
		input := seed(start)
		raw, _ := json.Marshal(input)
		quoteID, orderID := uuid.NewString(), uuid.NewString()
		w := request("POST", "/v1/checkout-quotes", quoteID, string(raw))
		var q struct {
			Data struct {
				Quote checkout.Quote `json:"quote"`
			} `json:"data"`
		}
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &q) != nil {
			t.Fatal("HTTP quote", w.Code, w.Body.String())
		}
		if w = request("GET", "/v1/checkout-quotes/"+quoteID, "", ""); w.Code != 200 {
			t.Fatal("owned quote recovery", w.Code, w.Body.String())
		}
		body := fmt.Sprintf(`{"quote_id":%q,"accept_terms":true}`, quoteID)
		w = request("POST", "/v1/checkouts", orderID, body)
		var order struct {
			Data struct {
				Order checkout.Order `json:"order"`
			} `json:"data"`
		}
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &order) != nil || order.Data.Order.ProviderOrderID == nil || order.Data.Order.Checkout == nil {
			t.Fatal("HTTP create", w.Code, w.Body.String())
		}
		providerID := *order.Data.Order.ProviderOrderID
		mu.Lock()
		before := created
		paid[providerID] = true
		if late {
			delayedOrder = providerID
			cutoff = q.Data.Quote.ExpiresAt
		}
		mu.Unlock()
		if w = request("POST", "/v1/checkouts", orderID, body); w.Code != 201 {
			t.Fatal("original order recovery", w.Code, w.Body.String())
		}
		mu.Lock()
		after := created
		mu.Unlock()
		if before != after {
			t.Fatal("recovery created replacement provider order")
		}
		if w = request("POST", "/v1/checkouts", uuid.NewString(), body); w.Code != 409 {
			t.Fatal("new key bypassed owned attempt", w.Code, w.Body.String())
		}
		paymentID := "pay_" + strings.TrimPrefix(providerID, "order_")
		verification, _ := json.Marshal(checkout.Verification{OrderID: providerID, PaymentID: paymentID, Signature: signedPayment("local-key-secret", providerID+"|"+paymentID)})
		w = request("POST", "/v1/orders/"+orderID+"/verify", uuid.NewString(), string(verification))
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &order) != nil || order.Data.Order.PaymentStatus != "captured" || order.Data.Order.PurchaseConfirmedAt == nil {
			t.Fatal("HTTP capture", w.Code, w.Body.String())
		}
		if late {
			mu.Lock()
			began := fetchStarted
			mu.Unlock()
			if !began.Before(q.Data.Quote.ExpiresAt) || order.Data.Order.EnrollmentState == nil || *order.Data.Order.EnrollmentState != "pending_admission" || order.Data.Order.ReconciliationState != "review_required" {
				t.Fatal("late response used request-start capture proof", began, order.Data.Order)
			}
		} else if order.Data.Order.EnrollmentState == nil || *order.Data.Order.EnrollmentState != "active" || order.Data.Order.ReconciliationState != "complete" {
			t.Fatal("timely capture inactive", order.Data.Order)
		}
		if w = request("GET", "/v1/me/orders", "", ""); w.Code != 200 {
			t.Fatal("owned purchase list", w.Code, w.Body.String())
		}
		if w = request("GET", "/v1/orders/"+uuid.NewString(), "", ""); w.Code != 404 {
			t.Fatal("unknown purchase read", w.Code)
		}
		if w = request("POST", "/v1/orders/"+orderID+"/reconcile", uuid.NewString(), `{}`); w.Code != 202 {
			t.Fatal("explicit reconciliation", w.Code, w.Body.String())
		}
		mu.Lock()
		eventBody, _ := json.Marshal(map[string]any{"account_id": "acc_local", "event": "payment.captured", "created_at": time.Now().Unix(), "payload": map[string]any{"payment": map[string]any{"entity": paymentJSON(providerID)}}})
		mu.Unlock()
		eventID := "evt_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		webhook := func(raw []byte) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", "/webhooks/razorpay", strings.NewReader(string(raw)))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Razorpay-Event-Id", eventID)
			r.Header.Set("X-Razorpay-Signature", signedPayment("local-webhook-secret", string(raw)))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			return w
		}
		for range 2 {
			if w = webhook(eventBody); w.Code != 200 {
				t.Fatal("signed durable intake", w.Code, w.Body.String())
			}
		}
		var events, queued int
		if err = owner.QueryRow(ctx, `SELECT count(*),(SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE message->>'kind'='payment_event' AND message->>'operation_key'=(SELECT id::text FROM app.payment_events WHERE event_id=$1)) FROM app.payment_events WHERE event_id=$1`, eventID).Scan(&events, &queued); err != nil || events != 1 || queued != 1 {
			t.Fatal("webhook ACK without durable binding/job", events, queued, err)
		}
		if err = service.Reconcile(ctx, orderID); err != nil {
			t.Fatal("SDK collection reconciliation", err)
		}
		if late {
			changed := append([]byte(" "), eventBody...)
			if w = webhook(changed); w.Code != 409 {
				t.Fatal("event hash conflict acknowledged", w.Code)
			}
			if err = repository.CheckHistory(ctx); err == nil {
				t.Fatal("event collision did not hold effects")
			}
		}
	}
}
