package db_test

import (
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

func assessmentPaidPreview(t *testing.T, f assessmentFixture, origin, address string, stop chan struct{}) http.Handler {
	t.Helper()
	sessions := map[string]identity.Session{"learner": f.session, "outsider": f.actor(t, "student")}
	for _, scenario := range []string{"legacy-checkout", "submit", "expiry", "start-abort", "start-pending", "start-lost-response"} {
		sessions["recovery-"+scenario] = f.actor(t, "student")
	}
	auth := certificateBrowserAuth{productBrowserAuth: productBrowserAuth{accounts: f.accounts, tokens: map[string]identity.Digest{}}, states: map[identity.Key]identity.SecurityState{}}
	tokens := map[string]string{}
	for role, session := range sessions {
		token := uuid.NewString()
		tokens[role] = token
		auth.tokens[token] = session.AccessHash
		auth.states[session.Key] = identity.SecurityState{Exists: true}
	}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: origin}
	account.SetReady(true)
	provider := &assessmentPreviewProvider{orders: map[string]*assessmentProvider{}}
	service := assessments.NewService(f.api, provider)
	recoveries := map[string]assessmentRecoveryPreview{}
	starts := map[string]assessmentStartPreview{}
	limiter := db.NewStore(f.pool, []byte("nonproduction-paid-preview-rate-key"))
	handler := api.New(api.Options{Identity: account, Origins: []string{origin}, Ready: f.pool.Ping, Assessments: &api.AssessmentOptions{Repository: f.api, Service: service, PaymentsEnabled: true, RateLimiter: limiter}})
	var mu sync.Mutex
	var stopped sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Local provider state is serialized; concurrency evidence comes from SQL tests.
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
		w.Header().Set("Cache-Control", "private, no-store")
		if r.URL.RawQuery != "" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != origin) || (r.Method == "POST" && r.Header.Get("Origin") != origin) {
			http.Error(w, "Invalid local control", 403)
			return
		}
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/session/"):
			role := strings.TrimPrefix(r.URL.Path, "/__test/session/")
			session, ok := sessions[role]
			if !ok {
				http.NotFound(w, r)
				return
			}
			cookie, e := account.Cookies.Session(tokens[role], session, time.Now())
			if e != nil {
				http.Error(w, "Fixture session expired", 503)
				return
			}
			http.SetCookie(w, cookie)
			http.Redirect(w, r, origin+"/", 303)
		case r.Method == "GET" && r.URL.Path == "/__test/fixture":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"nonproduction": true, "offers": f.offers, "choice": f.choice, "session_expires_at": f.session.AccessExpiresAt, "provider": "local fixture, no real payment"})
		case r.Method == "POST" && r.URL.Path == "/__test/recovery/start-pending/restore":
			fixture, exists := starts["start-pending"]
			if !exists {
				http.NotFound(w, r)
				return
			}
			f.journal.mu.Lock()
			if f.journal.failID == fixture.IdempotencyKey {
				f.journal.failStage, f.journal.failID = "", ""
			}
			f.journal.mu.Unlock()
			w.WriteHeader(204)
		case (r.Method == "POST" || r.Method == "GET") && strings.HasPrefix(r.URL.Path, "/__test/recovery/start-"):
			scenario := strings.TrimPrefix(r.URL.Path, "/__test/recovery/")
			session, ok := sessions["recovery-"+scenario]
			if !ok {
				http.NotFound(w, r)
				return
			}
			local := f
			local.ctx, local.session = r.Context(), session
			fixture, exists := starts[scenario]
			if !exists {
				if r.Method != "POST" {
					http.NotFound(w, r)
					return
				}
				var e error
				fixture, e = seedAssessmentStartPreview(local, scenario, provider, service)
				if e != nil {
					http.Error(w, "Fixture start setup unavailable", 503)
					return
				}
				starts[scenario] = fixture
			}
			if e := fixture.refresh(local, provider); e != nil {
				http.Error(w, "Fixture start evidence unavailable", 503)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(fixture)
		case (r.Method == "POST" || r.Method == "GET") && strings.HasPrefix(r.URL.Path, "/__test/recovery/"):
			scenario := strings.TrimPrefix(r.URL.Path, "/__test/recovery/")
			session, ok := sessions["recovery-"+scenario]
			if !ok {
				http.NotFound(w, r)
				return
			}
			local := f
			local.ctx, local.session = r.Context(), session
			fixture, exists := recoveries[scenario]
			if !exists {
				if r.Method != "POST" {
					http.NotFound(w, r)
					return
				}
				var e error
				fixture, e = seedAssessmentRecoveryPreview(local, scenario, provider, service)
				if e != nil {
					http.Error(w, "Fixture recovery setup unavailable", 503)
					return
				}
				recoveries[scenario] = fixture
			}
			if e := fixture.refresh(local, provider); e != nil {
				http.Error(w, "Fixture recovery evidence unavailable", 503)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(fixture)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/__test/offer/withdraw/"):
			id := strings.TrimPrefix(r.URL.Path, "/__test/offer/withdraw/")
			found := false
			for _, offer := range f.offers {
				found = found || (offer.ID == id && offer.Nonproduction)
			}
			if !found {
				http.NotFound(w, r)
				return
			}
			if e := f.api.Publish(r.Context(), f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: id, Published: false, ApprovalRef: "nonproduction browser withdrawal"}); e != nil {
				http.Error(w, "Fixture withdrawal unavailable", 503)
				return
			}
			w.WriteHeader(204)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/__test/payment/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/__test/payment/"), "/")
			if len(parts) != 2 || !assessments.ID(parts[1]) {
				http.Error(w, "Invalid fixture payment", 422)
				return
			}
			o, e := f.api.Order(r.Context(), f.session, parts[1])
			local := provider.orders[parts[1]]
			if e != nil || local == nil || local.order.ID == "" {
				http.Error(w, "Original order unavailable", 409)
				return
			}
			if o.ID != parts[1] || !o.Choice.Nonproduction {
				http.Error(w, "Original fixture choice required", 409)
				return
			}
			switch parts[0] {
			case "capture":
				local.badRefund = false
				local.refunds = nil
				local.payment = payments.ProviderPayment{ID: "payment_preview_" + o.ID, OrderID: local.order.ID, MerchantContext: local.order.MerchantContext, Total: local.order.Total, Captured: true, Status: "captured"}
			case "fail":
				local.payment = payments.ProviderPayment{ID: "payment_preview_" + o.ID, OrderID: local.order.ID, MerchantContext: local.order.MerchantContext, Total: local.order.Total, Status: "failed"}
			case "hold":
				local.badRefund = true
			case "refund":
				if !local.payment.Captured {
					http.Error(w, "Capture required", 409)
					return
				}
				local.badRefund = false
				local.payment.AmountRefundedPaise = 100
				local.refunds = []payments.ProviderRefund{{ID: "refund_preview_" + o.ID, PaymentID: local.payment.ID, Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}}
			default:
				http.NotFound(w, r)
				return
			}
			result, e := service.ReconcileAccount(r.Context(), f.session, o.ID)
			if e != nil && parts[0] != "hold" {
				http.Error(w, "Fixture reconciliation unavailable", 503)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(result)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/certificate/"):
			id := strings.TrimPrefix(r.URL.Path, "/__test/certificate/")
			if !assessments.ID(id) {
				http.NotFound(w, r)
				return
			}
			request := r.Clone(r.Context())
			request.URL.Path = "/v1/assessment-certificates/" + id + "/download"
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			for k, v := range response.Header() {
				if k != "Content-Disposition" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(response.Code)
			_, _ = w.Write(response.Body.Bytes())
		case r.Method == "POST" && r.URL.Path == "/__test/stop":
			stopped.Do(func() { close(stop) })
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	})
}

func TestAssessmentPaidPreviewRoutes(t *testing.T) {
	f := newAssessmentFixture(t)
	const origin = "http://127.0.0.1:3002"
	const address = "127.0.0.1:19193"
	stop := make(chan struct{})
	handler := assessmentPaidPreview(t, f, origin, address, stop)
	var cookie *http.Cookie
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+address+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", f.session.CSRFToken)
		r.Header.Set("Idempotency-Key", uuid.NewString())
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/v1/assessment-attempts/"+uuid.NewString(), ""); w.Code != 401 {
		t.Fatal("guest preview questions", w.Code)
	}
	w := request("GET", "/__test/session/learner", "")
	if w.Code != 303 || len(w.Result().Cookies()) != 1 || w.Header().Get("Location") != origin+"/" {
		t.Fatal("fixture navigation", w.Code)
	}
	cookie = w.Result().Cookies()[0]
	if !cookie.HttpOnly {
		t.Fatal("fixture cookie protection")
	}
	start := `{"offer_id":"` + f.offers[0].ID + `","name":"Preview Learner"}`
	if w = request("POST", "/v1/assessment-attempts", start); w.Code != 403 {
		t.Fatal("unpaid preview", w.Code, w.Body.String())
	}
	w = request("POST", "/v1/assessment-orders", `{"choice_id":"`+f.choice.ID+`","accept_terms":true}`)
	var order struct {
		Data struct {
			Order assessments.Order `json:"order"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &order) != nil || order.Data.Order.ID == "" {
		t.Fatal("actual checkout route", w.Code, w.Body.String())
	}
	if w = request("POST", "/__test/payment/capture/"+order.Data.Order.ID, ""); w.Code != 200 {
		t.Fatal("fixture observation", w.Code, w.Body.String())
	}
	withdraw := "/__test/offer/withdraw/" + f.offers[0].ID
	bad := httptest.NewRequest("POST", "http://"+address+withdraw, nil)
	bad.Header.Set("Origin", "http://external.test")
	denied := httptest.NewRecorder()
	handler.ServeHTTP(denied, bad)
	if denied.Code != 403 {
		t.Fatal("foreign withdrawal control", denied.Code)
	}
	if w = request("POST", "/__test/offer/withdraw/"+uuid.NewString(), ""); w.Code != 404 {
		t.Fatal("unknown fixture withdrawal", w.Code)
	}
	if w = request("GET", "/v1/assessment-offers/"+f.offers[0].ID, ""); w.Code != 200 {
		t.Fatal("denied withdrawal changed publication", w.Code)
	}
	if w = request("POST", withdraw, ""); w.Code != 204 {
		t.Fatal("fixture withdrawal", w.Code, w.Body.String())
	}
	if w = request("GET", "/v1/assessment-offers/"+f.offers[0].ID, ""); w.Code != 404 {
		t.Fatal("withdrawn public route", w.Code)
	}
	if w = request("GET", "/v1/me/assessment-offers/"+f.offers[0].ID, ""); w.Code != 200 || strings.Contains(w.Body.String(), "correct_option_id") || strings.Contains(w.Body.String(), "questions") {
		t.Fatal("purchased metadata route", w.Code, w.Body.String())
	}
	w = request("POST", "/v1/assessment-attempts", start)
	var attempt struct {
		Data struct {
			Attempt assessments.Attempt `json:"attempt"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &attempt) != nil || len(attempt.Data.Attempt.Questions) != 3 {
		t.Fatal("paid questions", w.Code, w.Body.String())
	}
	id := attempt.Data.Attempt.ID
	w = request("PUT", "/v1/assessment-attempts/"+id+"/answers", `{"revision":1,"answers":[{"question_id":"q1","option_id":"a"},{"question_id":"q2","option_id":"a"},{"question_id":"q3","option_id":"a"}]}`)
	if w.Code != 200 {
		t.Fatal("saved answers", w.Code, w.Body.String())
	}
	if w = request("POST", "/v1/assessment-attempts/"+id+"/submit", `{"revision":2}`); w.Code != 200 {
		t.Fatal("submit", w.Code, w.Body.String())
	}
	w = request("POST", "/v1/assessment-offers/"+f.offers[0].ID+"/certificate", `{}`)
	var cert struct {
		Data struct {
			Certificate assessments.Certificate `json:"certificate"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cert) != nil || cert.Data.Certificate.ID == "" {
		t.Fatal("issuance", w.Code, w.Body.String())
	}
	w = request("GET", "/__test/certificate/"+cert.Data.Certificate.ID, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Preview Learner") || !strings.Contains(w.Body.String(), "Certificate ID") || w.Header().Get("Content-Disposition") != "" {
		t.Fatal("actual renderer preview", w.Code)
	}
	if w = request("POST", "/__test/payment/refund/"+order.Data.Order.ID, ""); w.Code != 200 {
		t.Fatal("fixture refund", w.Code, w.Body.String())
	}
	if w = request("GET", "/v1/assessment-attempts/"+id, ""); w.Code != 403 {
		t.Fatal("refunded result exposed", w.Code, w.Body.String())
	}
	if w = request("GET", "/__test/certificate/"+cert.Data.Certificate.ID, ""); w.Code != 409 {
		t.Fatal("refunded download exposed", w.Code)
	}
	if w = request("POST", "/__test/stop", ""); w.Code != 204 {
		t.Fatal("stop", w.Code)
	}
	select {
	case <-stop:
	default:
		t.Fatal("stop signal missing")
	}
}
