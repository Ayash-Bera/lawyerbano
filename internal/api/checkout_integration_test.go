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

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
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

func newCheckoutHTTPActor(t *testing.T, ctx context.Context, accounts *db.IdentityStore) (*IdentityOptions, *http.Cookie, identity.Session) {
	t.Helper()
	id := uuid.NewString()
	subject := "auth0|checkout-" + id
	fixture := newManagedTLSFixtureIdentity(t, nil, subject, id+"@example.test")
	issuer := fixture.server.URL + "/"
	provider, err := identity.NewAuth0(ctx, identity.ProviderConfig{Issuer: issuer, ClientID: "local-client", ClientSecret: "local-secret", Audience: "local-api", RedirectURL: "http://127.0.0.1:8080/auth/callback", ManagementClientID: "management", ManagementClientSecret: "local-management-secret", ManagementAudience: "https://canonical.auth0.com/api/v2/"}, fixture.server.Client())
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := identity.NewTokenCipher([]byte(strings.Repeat("x", 32)))
	if err != nil {
		t.Fatal(err)
	}
	service, err := identity.NewService(identity.Config{Issuer: issuer, AllowedOrigin: "http://127.0.0.1:3104"}, provider, accounts, cipher)
	if err != nil {
		t.Fatal(err)
	}
	options := &IdentityOptions{Service: service, Accounts: accounts, Catalogue: accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	if err := accounts.CheckHistory(ctx); err != nil {
		t.Fatal("checkout actor startup history", err)
	}
	options.SetReady(true)
	router := New(Options{Identity: options, Origins: []string{"http://127.0.0.1:3104"}})
	start := httptest.NewRecorder()
	router.ServeHTTP(start, httptest.NewRequest("GET", "/auth/login?return_to=/account", nil).WithContext(ctx))
	if start.Code != 303 || len(start.Result().Cookies()) != 1 {
		t.Fatal("checkout actor login", start.Code)
	}
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	fixture.nonce.Store(location.Query().Get("nonce"))
	fixture.challenge.Store(location.Query().Get("code_challenge"))
	r := httptest.NewRequest("GET", "/auth/callback?state="+url.QueryEscape(location.Query().Get("state"))+"&code=local-code", nil).WithContext(ctx)
	r.AddCookie(start.Result().Cookies()[0])
	callback := httptest.NewRecorder()
	router.ServeHTTP(callback, r)
	if callback.Code != 303 {
		t.Fatal("checkout actor callback", callback.Code)
	}
	var cookie *http.Cookie
	for _, c := range callback.Result().Cookies() {
		if c.Name == "lb_session" && c.HttpOnly && c.MaxAge >= 0 {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("checkout actor session cookie absent")
	}
	auth, err := service.Authenticate(ctx, cookie.Value)
	if err != nil || auth.Session.Key != (identity.Key{Issuer: issuer, Subject: subject}) {
		t.Fatal("checkout actor identity binding", err)
	}
	account, _, err := accounts.AccountView(ctx, auth.Session)
	if err != nil || account.Role != "student" {
		t.Fatal("checkout actor initial authority", err)
	}
	if _, err := accounts.Change(ctx, auth.Session, models.SecurityChange{OperationID: uuid.NewString(), Kind: "profile", TargetID: auth.Session.Account.ID, ExpectedRevision: account.Revision, Name: "Local checkout account", Phone: "+919876543214"}); err != nil {
		t.Fatal("checkout actor profile", err)
	}
	session, err := accounts.SessionByToken(ctx, auth.Session.AccessHash)
	if err != nil || !session.Account.ProfileComplete {
		t.Fatal("checkout actor current profile", err)
	}
	return options, cookie, session
}

func runPurchaseHTTPJourney(t *testing.T, ctx context.Context, ownerURL string, pool *pgxpool.Pool, accounts *db.IdentityStore, identityOptions *IdentityOptions, cookie *http.Cookie) {
	t.Helper()
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := owner.Close(cleanup); err != nil {
			t.Error("close checkout fixture owner", err)
		}
	}()
	var fixtureHeld bool
	if err := owner.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&fixtureHeld); err != nil || fixtureHeld {
		t.Fatal("checkout fixture requires verified parent recovery state", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := owner.Exec(cleanup, "UPDATE app.recovery_barrier SET held=$1 WHERE singleton", fixtureHeld); err != nil {
			t.Error("restore checkout fixture recovery hold", err)
		}
	}()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	journal := &diskTestJournal{directory: t.TempDir()}
	repository := db.NewPaymentStore(pool, accounts, journal, db.PaymentOptions{MerchantContext: "acc_local:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})
	liveStore := db.NewLiveStore(pool, accounts, repository, &diskTestJournal{directory: t.TempDir()}, db.LiveOptions{ProviderAccountID: "checkout-local"})
	quotes, err := db.NewDefaultQuoteRepository(repository, liveStore)
	if err != nil {
		t.Fatal(err)
	}
	staff, err := identityOptions.Service.Authenticate(ctx, cookie.Value)
	if err != nil {
		t.Fatal("checkout fixture needs bootstrapped staff", err)
	}
	staffAccount, _, err := accounts.AccountView(ctx, staff.Session)
	if err != nil || staffAccount.Role != "super_admin" {
		t.Fatal("checkout fixture staff authority", err)
	}
	identityOptions, cookie, student := newCheckoutHTTPActor(t, ctx, accounts)
	_, _, instructor := newCheckoutHTTPActor(t, ctx, accounts)
	if student.Account.ID == staff.Session.Account.ID || instructor.Account.ID == staff.Session.Account.ID || student.Account.ID == instructor.Account.ID || student.Key == staff.Session.Key || student.Key == instructor.Key {
		t.Fatal("checkout fixture identities overlap")
	}
	instructorAccount, _, err := accounts.AccountView(ctx, instructor)
	if err != nil {
		t.Fatal("checkout instructor authority", err)
	}
	if _, err := accounts.Change(ctx, staff.Session, models.SecurityChange{OperationID: uuid.NewString(), Kind: "role", TargetID: instructor.Account.ID, ExpectedRevision: instructorAccount.Revision, Role: "instructor", Reason: "Local checkout instructor"}); err != nil {
		t.Fatal("checkout instructor role", err)
	}
	csrf := student.CSRFToken
	host := func(account string) string {
		t.Helper()
		id, request, user := uuid.NewString(), uuid.NewString(), uuid.NewString()
		if _, err := liveStore.ChangeHost(ctx, staff.Session, request, id, scheduling.HostChange{AccountID: account, ProviderUserID: user, Label: "Local checkout host", Enabled: true, Reason: "Local checkout fixture"}); err != nil {
			t.Fatal("checkout host", err)
		}
		yes, capacity := true, 100
		if err := liveStore.RecordHostFacts(ctx, request, live.HostFacts{UserID: user, AccountID: "checkout-local", Email: user + "@example.test", Active: true, Licensed: true, Capacity: &capacity, CloudRecording: &yes, AutomaticCloudRecording: &yes, ParticipantNotice: &yes, HostConfirmation: &yes, VoiceNotice: &yes, ObservedAt: time.Now().UTC()}); err != nil {
			t.Fatal("checkout host facts", err)
		}
		if _, err := liveStore.SetHostReadiness(ctx, staff.Session, uuid.NewString(), id, scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "test-only", Reason: "Local checkout fixture"}); err != nil {
			t.Fatal("checkout host readiness", err)
		}
		return id
	}
	ownerHost := host(staff.Session.Account.ID)
	host(instructor.Account.ID)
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
	service := checkout.NewService(quotes, provider)
	paymentOptions := &PaymentOptions{Enabled: true, Repository: quotes, Provider: provider, Service: service}
	if err := repository.CheckHistory(ctx); err != nil {
		t.Fatal("checkout startup history", err)
	}
	paymentOptions.SetReady(true)
	router := New(Options{Catalog: db.NewStore(pool, []byte(strings.Repeat("y", 32))), Origins: []string{"http://127.0.0.1:3104"}, Identity: identityOptions, Payments: paymentOptions})
	request := func(method, path, key, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		r.Header.Set("Origin", "http://127.0.0.1:3104")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", key)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	seed := func(start time.Time, late bool) checkout.QuoteRequest {
		t.Helper()
		change := func(c catalog.Change) string {
			t.Helper()
			c.OperationID, c.Reason = uuid.NewString(), "Local HTTP checkout offer"
			if c.CourseID != "" {
				course, err := accounts.CatalogueCourse(ctx, staff.Session, c.CourseID, false)
				if err != nil {
					t.Fatal(err)
				}
				c.ExpectedRevision = course.Revision
			}
			if c.BatchID != "" {
				batch, err := accounts.CatalogueBatch(ctx, staff.Session, c.BatchID)
				if err != nil {
					t.Fatal(err)
				}
				c.ExpectedRevision = batch.Revision
			}
			op, err := accounts.CatalogueChange(ctx, staff.Session, c)
			if err != nil {
				t.Fatalf("checkout offer %s: %v", c.Kind, err)
			}
			return op.ResourceID
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		course := change(catalog.Change{Kind: "course_create", Course: catalog.StaffCourse{Slug: "local-payment-" + uuid.NewString(), Title: "Local HTTP payment", Summary: "Local fixture", Description: "Local fixture only", ContentApprovalRef: "test-only"}})
		b := catalog.StaffBatch{Title: "Local batch", StartsAt: start, SalesOpenAt: now.Add(-time.Hour), SalesCloseAt: now.Add(time.Hour), ScheduleDisclosure: "Local fixture schedule", ScheduleApprovalRef: "test-only"}
		batch := change(catalog.Change{Kind: "batch_create", CourseID: course, Batch: b})
		price := change(catalog.Change{Kind: "price_create", CourseID: course, BatchID: batch, Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "test-only"}})
		policy := change(catalog.Change{Kind: "policy_create", CourseID: course, Policy: catalog.PolicyVersion{Terms: "Local fixture terms", ApprovalRef: "test-only"}})
		end := start.Add(24 * time.Hour)
		change(catalog.Change{Kind: "assignment_create", CourseID: course, Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "course", ID: course}, StartsAt: now.Add(-time.Hour), ExpiresAt: &end}})
		b.PriceVersionID, b.PolicyVersionID = &price, &policy
		change(catalog.Change{Kind: "batch_edit", CourseID: course, BatchID: batch, Batch: b})
		change(catalog.Change{Kind: "course_publication", CourseID: course, Published: true})
		change(catalog.Change{Kind: "batch_publication", CourseID: course, BatchID: batch, Published: true})
		exec(`INSERT INTO app.tax_profile_versions(id,price_version_id,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components) VALUES($1,$2,'test-only','test-only',11800,10000,1800,'[{"label":"Local component","amount_paise":1800}]')`, uuid.NewString(), price)
		class := uuid.NewString()
		if _, err := liveStore.ScheduleChange(ctx, staff.Session, scheduling.Change{OperationID: class, Kind: "create", BatchID: batch, Reason: "Local checkout fixture", Proposal: scheduling.Proposal{Title: "Local HTTP class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: ownerHost, InstructorID: instructor.Account.ID}}); err != nil {
			t.Fatal("checkout schedule", err)
		}
		work, won, err := liveStore.ClaimScheduleDispatch(ctx, class)
		if err != nil || !won {
			t.Fatal("checkout schedule dispatch", won, err)
		}
		no, approval, cloud := false, 1, "cloud"
		observed := time.Now().UTC()
		meetingID := "123456789"
		if late {
			meetingID = "123456790"
		}
		if err := liveStore.RecordScheduleResult(ctx, class, scheduling.Result{Outcome: "scheduled", ObservedAt: observed, Meeting: live.MeetingSnapshot{ID: meetingID, OwnerID: work.ProviderOwnerID, Topic: work.Proposal.Title, Correlation: work.CorrelationID, Status: "waiting", Timezone: "UTC", Type: 2, StartsAt: start, DurationMinutes: 60, ObservedAt: observed, Settings: live.MeetingSettings{UsePMI: &no, JoinBeforeHost: &no, ApprovalType: &approval, AutoRecording: &cloud, AlternativeHosts: []string{work.ProviderInstructorEmail}, RegistrantNotifications: &no, RegistrantConfirmation: &no, AlternativeHostNotifications: &no}}}); err != nil {
			t.Fatal("checkout schedule result", err)
		}
		if late {
			change(catalog.Change{Kind: "batch_publication", CourseID: course, BatchID: batch, Published: false})
			b, err = accounts.CatalogueBatch(ctx, staff.Session, batch)
			if err != nil {
				t.Fatal(err)
			}
			b.SalesCloseAt = time.Now().UTC().Truncate(time.Microsecond).Add(6 * time.Second)
			change(catalog.Change{Kind: "batch_edit", CourseID: course, BatchID: batch, Batch: b})
			change(catalog.Change{Kind: "batch_publication", CourseID: course, BatchID: batch, Published: true})
		}
		return checkout.QuoteRequest{BatchID: batch, PriceVersionID: price, PolicyVersionID: policy}
	}
	for _, late := range []bool{false, true} {
		start := time.Now().UTC().Truncate(time.Minute).Add(24 * time.Hour)
		if late {
			start = start.Add(24 * time.Hour)
		}
		input := seed(start, late)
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
