package api

import (
	"crypto/sha256"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type cashfreeVerifierFixture struct {
	raw, timestamp string
	wrongHash      bool
}

func TestCashfreeCapabilityDoesNotEnableCourseCheckout(t *testing.T) {
	repo := &assessmentHTTPFixture{}
	account := assessmentTestAccount()
	payment := &PaymentOptions{Repository: &paymentRepoFixture{}, CashfreeEnabled: true}
	payment.SetReady(true)
	assessment := &AssessmentOptions{Repository: repo, Service: assessments.NewGatewayService(repo, nil), PaymentsEnabled: true}
	router := New(Options{Identity: account, Payments: payment, Assessments: assessment})
	read := func() string {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/v1/capabilities", nil))
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	if body := read(); !strings.Contains(body, `"assessment_checkout":true`) || !strings.Contains(body, `"checkout":false`) {
		t.Fatal("provider capabilities", body)
	}
	assessment.NewPurchasesDisabled = true
	if body := read(); !strings.Contains(body, `"assessment_checkout":false`) {
		t.Fatal("new-purchase gate", body)
	}
	assessment.NewPurchasesDisabled = false
	payment.SetReady(false)
	if body := read(); !strings.Contains(body, `"assessment_checkout":false`) {
		t.Fatal("recovery gate", body)
	}
	assessment.CheckoutAvailable = func(provider string) bool { return provider == "" }
	if assessment.checkoutAvailable(&checkout.CheckoutParameters{Provider: "cashfree"}) || !assessment.checkoutAvailable(&checkout.CheckoutParameters{}) {
		t.Fatal("per-provider checkout gate")
	}
}

func (v *cashfreeVerifierFixture) VerifyCashfreeWebhook(body []byte, signature, timestamp string) (payments.VerifiedWebhook, error) {
	v.raw, v.timestamp = string(body), timestamp
	if signature != "fixture-signature" || timestamp != "fixture-time" {
		return payments.VerifiedWebhook{}, payments.ErrInvalidSignature
	}
	e := payments.VerifiedWebhook{Binding: &payments.GatewayBinding{Provider: "cashfree"}, EventID: "signed_event_identity", BodySHA256: sha256.Sum256(body)}
	if v.wrongHash {
		e.BodySHA256 = [32]byte{}
	}
	return e, nil
}
func TestCashfreeWebhookBoundary(t *testing.T) {
	repo := &paymentRepoFixture{}
	v := &cashfreeVerifierFixture{}
	opts := &PaymentOptions{Repository: repo, CashfreeVerifier: v, CashfreeEnabled: true}
	router := New(Options{Payments: opts})
	request := func(body, signature, timestamp, content string) int {
		r := httptest.NewRequest("POST", "/webhooks/cashfree", strings.NewReader(body))
		r.Header.Set("Content-Type", content)
		r.Header.Set("x-webhook-signature", signature)
		r.Header.Set("x-webhook-timestamp", timestamp)
		r.Header.Set("x-idempotency-header", "untrusted-event-id")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w.Code
	}
	body := "{\n\"amount\":1500.00\n}"
	if status := request(body, "fixture-signature", "fixture-time", "application/json"); status != 200 || repo.intakes != 1 || v.raw != body || v.timestamp != "fixture-time" {
		t.Fatal("raw body authentication", status)
	}
	for _, tc := range []struct {
		signature, timestamp, content, body string
		status                              int
	}{
		{"wrong", "fixture-time", "application/json", body, 401},
		{"fixture-signature", "wrong", "application/json", body, 401},
		{"fixture-signature", "fixture-time", "text/plain", body, 415},
		{"fixture-signature", "fixture-time", "application/json", strings.Repeat("x", 256<<10+1), 413},
	} {
		if got := request(tc.body, tc.signature, tc.timestamp, tc.content); got != tc.status || repo.intakes != 1 {
			t.Fatal("rejected intake", got, tc.status)
		}
	}
	v.wrongHash = true
	if got := request(body, "fixture-signature", "fixture-time", "application/json"); got != 401 || repo.intakes != 1 {
		t.Fatal("raw hash mismatch", got)
	}
	opts.CashfreeEnabled = false
	if got := request(body, "fixture-signature", "fixture-time", "application/json"); got != 503 || repo.intakes != 1 {
		t.Fatal("release gate", got)
	}
}
