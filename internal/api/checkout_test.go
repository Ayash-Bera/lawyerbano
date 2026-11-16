package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

type paymentRepoFixture struct {
	checkout.Repository
	calls, intakes int
	err            error
	quote          checkout.Quote
	operation      checkout.Operation
}

func (p *paymentRepoFixture) CreateQuote(_ context.Context, _ identity.Session, id string, _ checkout.QuoteRequest) (checkout.Quote, error) {
	p.calls++
	p.quote.ID = id
	return p.quote, p.err
}
func (p *paymentRepoFixture) Operation(context.Context, identity.Session, string) (checkout.Operation, error) {
	return p.operation, p.err
}
func (p *paymentRepoFixture) CheckHistory(context.Context) error { return p.err }
func (p *paymentRepoFixture) Intake(_ context.Context, _ string, _ payments.VerifiedWebhook) (bool, error) {
	p.intakes++
	return false, p.err
}

type paymentServiceFixture struct {
	PaymentService
	order   checkout.Order
	err     error
	viewErr error
	creates int
}

func (s *paymentServiceFixture) Create(context.Context, identity.Session, string, checkout.CreateRequest) (checkout.Order, error) {
	s.creates++
	return s.order, s.err
}
func (s *paymentServiceFixture) View(context.Context, identity.Session, string) (checkout.Order, error) {
	return s.order, s.viewErr
}
func (s *paymentServiceFixture) Verify(context.Context, identity.Session, string, checkout.Verification) (checkout.Order, error) {
	return s.order, s.err
}

func TestPurchaseResponsePropagatesFinalReadDenial(t *testing.T) {
	for _, path := range []string{"/v1/checkouts", "/v1/orders/" + uuid.NewString() + "/verify"} {
		for _, tc := range []struct {
			name   string
			err    error
			status int
		}{
			{"expired", identity.ErrUnauthenticated, 401},
			{"rotated", identity.ErrSessionStale, 401},
			{"blocked", identity.ErrForbidden, 403},
			{"not owned", checkout.ErrNotFound, 404},
			{"unknown read", errors.New("database unavailable"), 503},
		} {
			t.Run(path+tc.name, func(t *testing.T) {
				auth := &authFixture{session: identity.Session{CSRFToken: "csrf"}}
				accounts := &accountsFixture{account: models.Account{Role: "student", ProfileComplete: true, EmailVerified: true}}
				service := &paymentServiceFixture{order: checkout.Order{ID: uuid.NewString()}, viewErr: tc.err}
				router := New(Options{Origins: []string{"http://127.0.0.1:3104"}, Identity: &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: "http://127.0.0.1:3104"}, Payments: &PaymentOptions{Enabled: true, Repository: &paymentRepoFixture{}, Service: service}})
				body := `{"quote_id":"` + uuid.NewString() + `","accept_terms":true}`
				if strings.HasSuffix(path, "/verify") {
					body = `{"razorpay_order_id":"order_local","razorpay_payment_id":"pay_local","razorpay_signature":"test"}`
				}
				r := httptest.NewRequest("POST", path, strings.NewReader(body))
				r.Header.Set("Origin", "http://127.0.0.1:3104")
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-CSRF-Token", "csrf")
				r.Header.Set("Idempotency-Key", uuid.NewString())
				r.AddCookie(&http.Cookie{Name: "lb_session", Value: "local-test"})
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)
				if w.Code != tc.status || strings.Contains(w.Body.String(), `"order":`) || strings.Contains(w.Body.String(), service.order.ID) {
					t.Fatalf("final read denial bypassed: %d %s", w.Code, w.Body.String())
				}
			})
		}
	}
}

type paymentVerifierFixture struct {
	checkout.Provider
	raw string
	err error
}

func (p *paymentVerifierFixture) VerifyWebhook(b []byte, signature string) (payments.VerifiedWebhook, error) {
	p.raw = string(b)
	if signature != "local-signature" {
		return payments.VerifiedWebhook{}, payments.ErrInvalidSignature
	}
	return payments.VerifiedWebhook{BodySHA256: sha256.Sum256(b)}, p.err
}

func TestCheckoutRouteAuthorityAndPendingEnvelope(t *testing.T) {
	auth := &authFixture{session: identity.Session{CSRFToken: "csrf"}}
	accounts := &accountsFixture{account: models.Account{Role: "student", ProfileComplete: true, EmailVerified: true}}
	repo := &paymentRepoFixture{}
	service := &paymentServiceFixture{order: checkout.Order{ID: uuid.NewString(), ReconciliationState: "pending"}, err: checkout.ErrPending}
	options := &PaymentOptions{Enabled: true, Repository: repo, Service: service}
	router := New(Options{Origins: []string{"http://127.0.0.1:3104"}, Identity: &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: "http://127.0.0.1:3104"}, Payments: options})
	request := func(path, csrf, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Origin", "http://127.0.0.1:3104")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", key)
		r.AddCookie(&http.Cookie{Name: "lb_session", Value: "local-test"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	body := `{"batch_id":"` + uuid.NewString() + `","price_version_id":"` + uuid.NewString() + `","policy_version_id":"` + uuid.NewString() + `"}`
	if w := request("/v1/checkout-quotes", "wrong", uuid.NewString(), body); w.Code != 403 || repo.calls != 0 {
		t.Fatal("CSRF reached quote persistence", w.Code)
	}
	accounts.account.ProfileComplete = false
	if w := request("/v1/checkout-quotes", "csrf", uuid.NewString(), body); w.Code != 403 || repo.calls != 0 {
		t.Fatal("incomplete profile purchased", w.Code)
	}
	accounts.account.ProfileComplete = true
	accounts.account.Role = "super_admin"
	if w := request("/v1/checkout-quotes", "csrf", uuid.NewString(), body); w.Code != 403 || repo.calls != 0 {
		t.Fatal("nonstudent purchased", w.Code)
	}
	accounts.account.Role = "student"
	if w := request("/v1/checkout-quotes", "csrf", "urn:uuid:"+uuid.NewString(), body); w.Code != 422 || repo.calls != 0 {
		t.Fatal("noncanonical operation reached persistence", w.Code)
	}
	if w := request("/v1/checkout-quotes", "csrf", uuid.NewString(), body); w.Code != 201 || repo.calls != 1 {
		t.Fatal("live quote denied", w.Code, w.Body.String())
	}
	options.Enabled = false
	if w := request("/v1/checkouts", "csrf", uuid.NewString(), `{"quote_id":"`+uuid.NewString()+`","accept_terms":true}`); w.Code != 503 || service.creates != 0 {
		t.Fatal("disabled provider invoked", w.Code)
	}
	options.Enabled = true
	if w := request("/v1/checkouts", "csrf", service.order.ID, `{"quote_id":"`+uuid.NewString()+`","accept_terms":true}`); w.Code != 202 || !strings.Contains(w.Body.String(), `"order":{"id":"`+service.order.ID+`"`) || strings.Contains(w.Body.String(), `"error"`) {
		t.Fatal("pending order lost identity", w.Code, w.Body.String())
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{{checkout.ErrConflict, 409, "operation_conflict"}, {checkout.ErrQuoteExpired, 409, "quote_expired"}, {checkout.ErrNotFound, 404, "not_found"}, {checkout.ErrRecovery, 503, "recovery_unavailable"}} {
		service.err = tc.err
		w := request("/v1/checkouts", "csrf", uuid.NewString(), `{"quote_id":"`+uuid.NewString()+`","accept_terms":true}`)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) {
			t.Fatal("checkout error contract", w.Code, w.Body.String())
		}
	}
}

func TestPaymentWebhookAuthenticatesExactBoundedBodyBeforeIntake(t *testing.T) {
	repo := &paymentRepoFixture{}
	provider := &paymentVerifierFixture{}
	router := New(Options{Payments: &PaymentOptions{Enabled: true, Repository: repo, Provider: provider}})
	request := func(body, signature string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/webhooks/razorpay", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Razorpay-Signature", signature)
		r.Header.Set("X-Razorpay-Event-Id", "evt_local")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	raw := "{ \n\"event\":\"payment.captured\" }"
	if w := request(raw, "wrong"); w.Code != 401 || repo.intakes != 0 {
		t.Fatal("unsigned intake", w.Code)
	}
	if w := request(raw, "local-signature"); w.Code != 200 || repo.intakes != 1 || provider.raw != raw {
		t.Fatal("raw body or durable acknowledgement", w.Code, w.Body.String())
	}
	repo.err = errors.New("durable intake unavailable")
	if w := request(raw, "local-signature"); w.Code != 503 {
		t.Fatal("failed intake acknowledged", w.Code)
	}
	repo.err = checkout.ErrConflict
	if w := request(raw, "local-signature"); w.Code != 409 {
		t.Fatal("event collision acknowledged", w.Code)
	}
	before := repo.intakes
	if w := request(strings.Repeat("x", 256<<10+1), "local-signature"); w.Code != 413 || repo.intakes != before {
		t.Fatal("oversized webhook reached persistence", w.Code)
	}
}

func TestIncompleteProfileKeepsValidatedPurchaseContinuation(t *testing.T) {
	id := uuid.NewString()
	for _, path := range []string{"/checkout?batch=" + id, "/orders/" + id} {
		want := "/account/complete-profile?return_to=" + url.QueryEscape(path)
		if got := identity.ProfileContinuation(path); got != want {
			t.Fatal("purchase continuation lost", got, want)
		}
		if got := identity.ProfileContinuation(want); got != want {
			t.Fatal("nested existing continuation", got)
		}
	}
	for _, path := range []string{"https://outside.test/", "/checkout?batch=" + id + "&token=secret", "/orders/../staff", "/account/complete-profile?return_to=%2Faccount%2Fcomplete-profile"} {
		if got := identity.ProfileContinuation(path); got != "/account/complete-profile" {
			t.Fatal("unsafe continuation", got)
		}
	}
}
