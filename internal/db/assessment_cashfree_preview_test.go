package db_test

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func assessmentCashfreePreview(t *testing.T, legacyFixture assessmentFixture, origin, address string, stop chan struct{}) http.Handler {
	return assessmentCashfreePreviewMode(t, legacyFixture, origin, address, stop, false)
}

func assessmentCashfreePreviewMode(t *testing.T, legacyFixture assessmentFixture, origin, address string, stop chan struct{}, workbook bool) http.Handler {
	return assessmentCashfreePreviewContent(t, legacyFixture, origin, address, stop, workbook, nil)
}

func assessmentCashfreePreviewContent(t *testing.T, legacyFixture assessmentFixture, origin, address string, stop chan struct{}, workbook bool, content *quizQAContent) http.Handler {
	t.Helper()
	legacy := assessmentPaidPreview(t, legacyFixture, origin, address, stop)
	f := legacyFixture
	var choices []assessments.Choice
	var qa *quizQAInfo
	if workbook {
		f, choices, qa = seedQuizPreview(t, f, content)
	} else {
		f = seedAssessmentCheckoutFixture(t, legacyFixture.financeFixture, 120, false)
	}
	f = cashfreeFixtureStore(f)
	p := newCashfreeFixtureProvider()
	service := cashfreeFixtureService(t, f, p)
	auth := certificateBrowserAuth{productBrowserAuth: productBrowserAuth{accounts: f.accounts, tokens: map[string]identity.Digest{}}, states: map[identity.Key]identity.SecurityState{}}
	sessions := map[string]identity.Session{}
	tokens := map[string]string{}
	sessionPaths := map[string]string{}
	for _, scenario := range []string{"success", "pending", "failed", "cancel", "create-lost", "reconcile-lost"} {
		session := f.actor(t, "student")
		token := uuid.NewString()
		sessions[scenario] = session
		tokens[scenario] = token
		auth.tokens[token] = session.AccessHash
		auth.states[session.Key] = identity.SecurityState{Exists: true}
		sessionPaths[scenario] = "/__test/session/cashfree-" + scenario
	}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: origin}
	account.SetReady(true)
	paymentOptions := &api.PaymentOptions{Repository: f.store, CashfreeEnabled: true}
	paymentOptions.SetReady(true)
	handler := api.New(api.Options{Identity: account, Payments: paymentOptions, Origins: []string{origin}, Ready: f.pool.Ping, Assessments: &api.AssessmentOptions{Repository: f.api, Service: service, PaymentsEnabled: true, RateLimiter: db.NewStore(f.pool, []byte("cashfree-loopback-fixture-rate-key"))}})
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Host != address {
			http.Error(w, "Loopback fixture host required", 403)
			return
		}
		isCashfree := strings.HasPrefix(r.URL.Path, "/__test/cashfree/") || strings.HasPrefix(r.URL.Path, "/__test/session/cashfree-")
		if c, e := r.Cookie("lb_session"); e == nil {
			for _, token := range tokens {
				isCashfree = isCashfree || c.Value == token
			}
		}
		if !isCashfree {
			legacy.ServeHTTP(w, r)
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
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/session/cashfree-"):
			scenario := strings.TrimPrefix(r.URL.Path, "/__test/session/cashfree-")
			session, ok := sessions[scenario]
			if !ok {
				http.NotFound(w, r)
				return
			}
			cookie, e := account.Cookies.Session(tokens[scenario], session, time.Now())
			if e != nil {
				http.Error(w, "Fixture session expired", 503)
				return
			}
			http.SetCookie(w, cookie)
			http.Redirect(w, r, origin+"/", 303)
		case r.Method == "GET" && r.URL.Path == "/__test/cashfree/fixture":
			write(map[string]any{"nonproduction": true, "workbook": workbook, "qa": qa, "offers": f.offers, "choice": f.choice, "choices": choices, "sessions": sessionPaths, "historical_session": "/__test/session/learner", "customer_phone": "9876543210", "provider": "local fixture, no merchant calls"})
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/__test/cashfree/payment/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/__test/cashfree/payment/"), "/")
			if len(parts) != 2 || !assessments.ID(parts[0]) {
				http.Error(w, "Invalid fixture payment", 422)
				return
			}
			if e := p.setState(parts[0], parts[1]); e != nil {
				http.Error(w, "Original fixture order required", 409)
				return
			}
			w.WriteHeader(204)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/__test/cashfree/event/"):
			id := strings.TrimPrefix(r.URL.Path, "/__test/cashfree/event/")
			if !assessments.ID(id) {
				http.Error(w, "Invalid fixture order", 422)
				return
			}
			p.mu.Lock()
			record := p.orders["a_"+strings.ReplaceAll(id, "-", "")]
			var event payments.VerifiedWebhook
			if record != nil && record.payment.ID != "" {
				b := fixtureCashfreeBinding
				pay := record.payment
				event = payments.VerifiedWebhook{AccountID: "fixture", Binding: &b, OrderID: record.order.ID, EventID: "cf_fixture_" + id, Type: "payment.captured", Payment: &pay, BodySHA256: sha256.Sum256([]byte("signed local fixture:" + id))}
			}
			p.mu.Unlock()
			if event.EventID == "" {
				http.Error(w, "Fixture payment required", 409)
				return
			}
			duplicate, e := f.store.Intake(r.Context(), event.EventID, event)
			if e != nil {
				http.Error(w, "Fixture event rejected", 409)
				return
			}
			write(map[string]bool{"duplicate": duplicate})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/cashfree/counters/"):
			id := strings.TrimPrefix(r.URL.Path, "/__test/cashfree/counters/")
			if !assessments.ID(id) {
				http.Error(w, "Invalid fixture order", 422)
				return
			}
			var orders, items, events int
			var status string
			e := f.pool.QueryRow(r.Context(), `SELECT (SELECT count(*) FROM app.assessment_orders WHERE id=$1),(SELECT count(*) FROM app.assessment_order_items WHERE order_id=$1),(SELECT count(*) FROM app.payment_events WHERE event_id=$2),coalesce((SELECT status FROM app.assessment_orders WHERE id=$1),'missing')`, id, "cf_fixture_"+id).Scan(&orders, &items, &events, &status)
			if e != nil {
				http.Error(w, "Fixture counters unavailable", 503)
				return
			}
			p.mu.Lock()
			creates := 0
			if record := p.orders["a_"+strings.ReplaceAll(id, "-", "")]; record != nil {
				creates = record.creates
			}
			p.mu.Unlock()
			write(map[string]any{"nonproduction": true, "provider_creates": creates, "local_orders": orders, "items": items, "events": events, "status": status})
		default:
			legacy.ServeHTTP(w, r)
		}
	})
}

func TestCashfreeAssessmentPreviewRoutes(t *testing.T) {
	f := newAssessmentFixture(t)
	const origin = "http://127.0.0.1:3002"
	const address = "127.0.0.1:19193"
	handler := assessmentCashfreePreview(t, f, origin, address, make(chan struct{}))
	var cookie *http.Cookie
	request := func(method, path, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+address+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", "local")
		r.Header.Set("Idempotency-Key", key)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	w := request("GET", "/__test/cashfree/fixture", "", "")
	var fixture struct {
		Nonproduction bool
		Choice        assessments.Choice
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &fixture) != nil || !fixture.Nonproduction || fixture.Choice.Nonproduction {
		t.Fatal("marked checkout fixture", w.Code, w.Body.String())
	}
	w = request("GET", "/__test/session/cashfree-success", "", "")
	if w.Code != 303 || len(w.Result().Cookies()) != 1 {
		t.Fatal("cashfree session", w.Code)
	}
	cookie = w.Result().Cookies()[0]
	id := uuid.NewString()
	body := `{"choice_id":"` + fixture.Choice.ID + `","accept_terms":true,"customer_phone":"9876543210"}`
	w = request("POST", "/v1/assessment-orders", id, body)
	var created struct {
		Data struct{ Order assessments.Order }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &created) != nil || created.Data.Order.Checkout == nil || created.Data.Order.Checkout.Provider != "cashfree" {
		t.Fatal("mounted cashfree create", w.Code, w.Body.String())
	}
	if w = request("POST", "/__test/cashfree/payment/"+id+"/success", "", ""); w.Code != 204 {
		t.Fatal("provider state", w.Code)
	}
	if w = request("POST", "/v1/assessment-orders/"+id+"/reconcile", "", "{}"); w.Code != 200 {
		t.Fatal("mounted reconcile", w.Code, w.Body.String())
	}
	for n := 0; n < 2; n++ {
		if w = request("POST", "/__test/cashfree/event/"+id, "", ""); w.Code != 200 {
			t.Fatal("event replay", w.Code)
		}
	}
	w = request("GET", "/__test/cashfree/counters/"+id, "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"events":1`) || !strings.Contains(w.Body.String(), `"provider_creates":1`) || !strings.Contains(w.Body.String(), `"status":"paid"`) {
		t.Fatal("counter proof", w.Code, w.Body.String())
	}
}
