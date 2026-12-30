package payments

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestGatewayRegistryExactBinding(t *testing.T) {
	legacy, err := LegacyRazorpayBinding("acc_fixture:test")
	if err != nil {
		t.Fatal(err)
	}
	cashfree := GatewayBinding{"cashfree", "2026-01-01", "sandbox", "cashfree:fixture:sandbox:2026-01-01"}
	p := &Razorpay{}
	r, err := NewGatewayRegistry(GatewayEntry{legacy, p}, GatewayEntry{cashfree, p})
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range []GatewayBinding{legacy, cashfree} {
		if got, err := r.Resolve(binding); err != nil || got != p {
			t.Fatal("original binding", err)
		}
	}
	for _, binding := range []GatewayBinding{
		{"cashfree", "2026-01-01", "production", "cashfree:fixture:production:2026-01-01"},
		{"cashfree", "2026-01-01", "sandbox", "cashfree:other:sandbox:2026-01-01"},
		{"cashfree", "2025-01-01", "sandbox", "cashfree:fixture:sandbox:2025-01-01"},
		{"razorpay", "v1", "live", "acc_fixture:live"}, {},
	} {
		if _, err := r.Resolve(binding); !errors.Is(err, ErrProviderDisabled) {
			t.Fatal("binding fallback", binding, err)
		}
	}
	if SameGateway(nil, &cashfree) || SameGateway(&cashfree, nil) || !SameGateway(nil, nil) {
		t.Fatal("legacy binding semantics")
	}
	if _, err := NewGatewayRegistry(GatewayEntry{legacy, p}, GatewayEntry{legacy, p}); err == nil {
		t.Fatal("duplicate binding")
	}
}

func TestGatewayHistoricalJSON(t *testing.T) {
	for _, value := range []any{ProviderOrder{}, ProviderPayment{}, ProviderRefund{}, VerifiedWebhook{}} {
		body, err := json.Marshal(value)
		if err != nil || strings.Contains(string(body), "Binding") || strings.Contains(string(body), "PaymentSessionID") || strings.Contains(string(body), "EventID") || strings.Contains(string(body), "CheckoutIdentity") {
			t.Fatal("historical evidence shape changed", string(body), err)
		}
	}
	request, err := json.Marshal(CreateOrderRequest{})
	if err != nil || string(request) != `{"Total":{"AmountPaise":0,"Currency":""},"Receipt":"","LocalOrderID":"","QuoteID":""}` {
		t.Fatal("historical dispatch request changed", string(request), err)
	}
}

func TestGatewayPhone(t *testing.T) {
	for _, tc := range []struct {
		phone string
		valid bool
	}{{"9876543210", true}, {"6000000000", true}, {"+919876543210", false}, {"1234567890", false}, {"", false}, {"9876543210 ", false}} {
		if ValidCustomerPhone(tc.phone) != tc.valid {
			t.Fatal(tc)
		}
	}
}
