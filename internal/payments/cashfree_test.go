package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const cfLocalID = "63e0ede5-b758-4090-9955-621af5d7226d"
const cfOrderID = "a_63e0ede5b75840909955621af5d7226d"
const cfRefundID = "8a2d4d52-12f0-4491-8566-533bde19192a"
const cfOrder = `{"cf_order_id":"123456","order_id":"a_63e0ede5b75840909955621af5d7226d","entity":"order","order_amount":999.00,"order_currency":"INR","order_status":"ACTIVE","payment_session_id":"session_fixture_only","created_at":"2026-12-30T09:00:00Z","order_expiry_time":"2026-12-30T09:15:00Z","order_tags":{"local_order_id":"63e0ede5-b758-4090-9955-621af5d7226d","quote_id":"choice_fixture"},"customer_details":{"customer_id":"fixture_user","customer_phone":"1900000000"}}`
const cfPayment = `{"cf_payment_id":"1234567890123456789","order_id":"a_63e0ede5b75840909955621af5d7226d","entity":"payment","payment_amount":999.00,"payment_currency":"INR","order_amount":999.00,"order_currency":"INR","is_captured":true,"payment_status":"SUCCESS","payment_time":"2026-12-30T09:01:00Z","authorization":null,"payment_surcharge":{"payment_surcharge_service_charge":0,"payment_surcharge_service_tax":0}}`
const cfRefund = `{"cf_refund_id":"8880001","cf_payment_id":"1234567890123456789","refund_id":"8a2d4d52-12f0-4491-8566-533bde19192a","order_id":"a_63e0ede5b75840909955621af5d7226d","entity":"refund","refund_amount":9.00,"refund_currency":"INR","refund_status":"SUCCESS","created_at":"2026-12-30T09:03:00Z"}`

type cashfreeTransportFunc func(*http.Request) (*http.Response, error)

func (f cashfreeTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func cashfreeTestConfig() CashfreeConfig {
	return CashfreeConfig{Enabled: true, ClientID: "fixture_client", ClientSecret: "fixture_secret_only", MerchantAccountID: "fixture_merchant", Environment: "sandbox", APIVersion: CashfreeAPIVersion, ReturnURL: "https://bundles.example.test/assessments/checkout/{local_order_id}"}
}

func cashfreeFixture(t *testing.T, handler http.HandlerFunc) *Cashfree {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	local, _ := url.Parse(server.URL)
	transport := server.Client().Transport
	p, err := NewCashfree(cashfreeTestConfig(), cashfreeTransportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "sandbox.cashfree.com" {
			return nil, errors.New("fixture refused nonconfigured endpoint")
		}
		if r.Header.Get("x-client-id") != "fixture_client" || r.Header.Get("x-client-secret") != "fixture_secret_only" || r.Header.Get("x-api-version") != CashfreeAPIVersion {
			t.Error("credential/version headers do not match fixture")
		}
		clone := r.Clone(r.Context())
		u := *r.URL
		clone.URL = &u
		clone.URL.Scheme = local.Scheme
		clone.URL.Host = local.Host
		clone.Host = local.Host
		return transport.RoundTrip(clone)
	}))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func cashfreeRequest() CreateOrderRequest {
	expires, _ := time.Parse(time.RFC3339, "2026-12-30T09:15:00Z")
	return CreateOrderRequest{Total: Money{99900, "INR"}, Receipt: cfOrderID, LocalOrderID: cfLocalID, QuoteID: "choice_fixture", Customer: &Customer{ID: "fixture_user", Phone: "1900000000"}, ExpiresAt: expires, IdempotencyKey: cfLocalID}
}

func TestCashfreeConfigurationAndDisabledState(t *testing.T) {
	for _, change := range []func(*CashfreeConfig){
		func(c *CashfreeConfig) { c.ClientID = "" }, func(c *CashfreeConfig) { c.ClientSecret = "" },
		func(c *CashfreeConfig) { c.ClientSecret = "header\ninjection" }, func(c *CashfreeConfig) { c.ClientID = "has\ttab" },
		func(c *CashfreeConfig) { c.MerchantAccountID = "merchant:production" }, func(c *CashfreeConfig) { c.Environment = "live" },
		func(c *CashfreeConfig) { c.APIVersion = "2025-01-01" }, func(c *CashfreeConfig) { c.Timeout = -time.Second },
		func(c *CashfreeConfig) { c.Timeout = 2 * time.Minute }, func(c *CashfreeConfig) { c.MaxResponseBytes = 8 << 20 },
		func(c *CashfreeConfig) { c.ReturnURL = "http://example.test/{local_order_id}" },
		func(c *CashfreeConfig) { c.ReturnURL = "https://user:password@example.test/{local_order_id}" },
		func(c *CashfreeConfig) { c.ReturnURL = "https://example.test/{order_id}" },
	} {
		c := cashfreeTestConfig()
		change(&c)
		if _, err := NewCashfree(c, nil); err == nil {
			t.Fatal("invalid config accepted")
		}
	}
	c := cashfreeTestConfig()
	c.Environment = "production"
	p, err := NewCashfree(c, nil)
	if err != nil || p.baseURL != "https://api.cashfree.com/pg" || p.merchant != "cashfree:fixture_merchant:production:2026-01-01" {
		t.Fatal("incorrect production identity", err)
	}
	p, err = NewCashfree(CashfreeConfig{}, cashfreeTransportFunc(func(*http.Request) (*http.Response, error) {
		t.Error("disabled provider dispatched")
		return nil, errors.New("disabled")
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.CreateOrder(context.Background(), cashfreeRequest()); !errors.Is(err, ErrProviderDisabled) {
		t.Fatal("disabled creation allowed")
	}
	if _, err = p.VerifyCashfreeWebhook([]byte("{}"), "", ""); !errors.Is(err, ErrProviderDisabled) {
		t.Fatal("disabled webhook allowed")
	}
}

func TestCashfreeRejectsPartialResponses(t *testing.T) {
	for _, header := range []string{"status", "Content-Range", "Link"} {
		p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
			switch header {
			case "status":
				w.WriteHeader(206)
			case "Content-Range":
				w.Header().Set(header, "items 0-1/5")
			case "Link":
				w.Header().Set(header, `</next>; rel="next"`)
			}
			fmt.Fprint(w, cfOrder)
		})
		if _, err := p.FetchOrder(context.Background(), cfOrderID); err == nil {
			t.Fatal("partial provider response accepted")
		}
	}
}

func TestCashfreeCreateAndRecoverSameIdentity(t *testing.T) {
	var creates atomic.Int32
	p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			creates.Add(1)
			if r.URL.Path != "/pg/orders" || r.Header.Get("x-idempotency-key") != cfLocalID {
				t.Error("unstable order request identity")
			}
			raw, _ := io.ReadAll(r.Body)
			obj, err := cashfreeObject(raw)
			if err != nil {
				t.Error(err)
			}
			customer, _ := obj["customer_details"].(map[string]any)
			meta, _ := obj["order_meta"].(map[string]any)
			if obj["order_amount"] != json.Number("999.00") || str(obj, "order_id") != cfOrderID || str(customer, "customer_phone") != "1900000000" || str(meta, "return_url") != "https://bundles.example.test/assessments/checkout/"+cfLocalID {
				t.Error("incorrect authoritative order body")
			}
		} else if r.Method != "GET" || r.URL.Path != "/pg/orders/"+cfOrderID {
			t.Error("wrong recovery path")
		}
		fmt.Fprint(w, cfOrder)
	})
	got, err := p.CreateOrder(context.Background(), cashfreeRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != cfOrderID || got.Total.AmountPaise != 99900 || got.Binding == nil || got.MerchantContext != "cashfree:fixture_merchant:sandbox:2026-01-01" || got.PaymentSessionID == "" {
		t.Fatal("incorrect order binding")
	}
	page, err := p.FindOrdersByReceipt(context.Background(), ReceiptQuery{Receipt: cfOrderID, Page: PageQuery{Count: 100}})
	if err != nil || !page.Complete || page.HasMore || len(page.Items) != 1 || creates.Load() != 1 {
		t.Fatal("recovery did not use exact read", err)
	}
}

func TestCashfreeCreateValidationAndMismatches(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*CreateOrderRequest)
	}{
		{"missing customer", func(r *CreateOrderRequest) { r.Customer = nil }},
		{"missing phone", func(r *CreateOrderRequest) { r.Customer.Phone = "" }},
		{"bad phone", func(r *CreateOrderRequest) { r.Customer.Phone = "+not-a-phone" }},
		{"changed idempotency", func(r *CreateOrderRequest) { r.IdempotencyKey = cfRefundID }},
		{"invalid receipt", func(r *CreateOrderRequest) { r.Receipt = "../escape" }},
		{"fractional currency", func(r *CreateOrderRequest) { r.Total.Currency = "USD" }},
		{"below minimum", func(r *CreateOrderRequest) { r.Total.AmountPaise = 99 }},
		{"missing expiry", func(r *CreateOrderRequest) { r.ExpiresAt = time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := cashfreeFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid request reached provider") })
			r := cashfreeRequest()
			tc.change(&r)
			_, err := p.CreateOrder(context.Background(), r)
			var e *ProviderError
			if !errors.As(err, &e) || e.Kind != Unsent {
				t.Fatal("expected unsent", err)
			}
		})
	}
	for _, raw := range []string{strings.Replace(cfOrder, "999.00", "998.00", 1), strings.Replace(cfOrder, cfOrderID, "another_order", 1), strings.Replace(cfOrder, "fixture_user", "different_user", 1), strings.Replace(cfOrder, "09:15:00", "09:16:00", 1), cfOrder + `{}`, strings.Replace(cfOrder, `"order_amount":999.00`, `"order_amount":999.00,"order_amount":1`, 1)} {
		p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, raw) })
		_, err := p.CreateOrder(context.Background(), cashfreeRequest())
		var e *ProviderError
		if !errors.As(err, &e) || e.Kind != OutcomeUnknown {
			t.Fatal("mismatched mutation must remain uncertain", err)
		}
	}
}

func TestCashfreeExactMoney(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  int64
		valid bool
	}{
		{"999.00", 99900, true}, {"1500", 150000, true}, {"0.01", 1, true}, {"1e2", 10000, true}, {"90000000000000.00", 9000000000000000, true},
		{"0.001", 0, false}, {"-1", 0, false}, {"90000000000000.01", 0, false}, {"1e99", 0, false}, {"1e99999999", 0, false}, {"NaN", 0, false}, {"01", 0, false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			n, err := cashfreePaise(json.Number(tc.input))
			if (err == nil) != tc.valid || (tc.valid && n != tc.want) {
				t.Fatalf("amount %d error %v", n, err)
			}
			if tc.valid {
				round, err := cashfreePaise(cashfreeRupees(n))
				if err != nil || round != n {
					t.Fatal("round trip lost paise")
				}
			}
		})
	}
	if _, err := cashfreePaise(999.0); err == nil {
		t.Fatal("accepted floating point")
	}
	for _, raw := range []string{`{"a":1,"a":2}`, `{"x":{"a":1,"a":2}}`, `[1`, `{} {}`, `null`, strings.Repeat("[", 34) + strings.Repeat("]", 34)} {
		if _, err := cashfreeObject([]byte(raw)); err == nil {
			t.Fatal("accepted invalid object")
		}
	}
}

func TestCashfreeUncertainMutationsNeverRetry(t *testing.T) {
	for _, status := range []int{301, 302, 307, 408, 409, 422, 429, 500, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var hits atomic.Int32
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Location", "https://outside.invalid/stolen")
				w.WriteHeader(status)
				fmt.Fprint(w, `{"code":"request_failed","message":"fixture_sensitive"}`)
			})
			_, err := p.CreateOrder(context.Background(), cashfreeRequest())
			var e *ProviderError
			if !errors.As(err, &e) || e.Kind != OutcomeUnknown || hits.Load() != 1 || strings.Contains(err.Error(), "fixture_sensitive") {
				t.Fatal("unsafe mutation classification", err)
			}
		})
	}
	var hits atomic.Int32
	release := make(chan struct{})
	defer close(release)
	p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	p.config.Timeout = 20 * time.Millisecond
	_, err := p.CreateOrder(context.Background(), cashfreeRequest())
	var e *ProviderError
	if !errors.As(err, &e) || e.Kind != OutcomeUnknown || hits.Load() != 1 {
		t.Fatal("timeout was not uncertain", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.CreateOrder(ctx, cashfreeRequest())
	if !errors.As(err, &e) || e.Kind != Unsent || hits.Load() != 1 {
		t.Fatal("cancelled request dispatched")
	}
}

func TestCashfreeReadFailuresAndLimits(t *testing.T) {
	for _, tc := range []struct {
		status int
		raw    string
		empty  bool
	}{
		{404, `{"code":"order_not_found"}`, true}, {404, `{"code":"something_not_found"}`, false}, {401, `{"code":"request_failed"}`, false}, {429, `{}`, false}, {200, `[]`, false}, {200, strings.Repeat("x", 1100), false},
	} {
		p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); fmt.Fprint(w, tc.raw) })
		p.config.MaxResponseBytes = 1024
		page, err := p.FindOrdersByReceipt(context.Background(), ReceiptQuery{Receipt: cfOrderID, Page: PageQuery{Count: 100}})
		if tc.empty {
			if err != nil || !page.Complete || len(page.Items) != 0 {
				t.Fatal("exact absence not represented", err)
			}
		} else if err == nil || page.Complete {
			t.Fatal("incomplete read accepted")
		}
	}
}

func TestCashfreeCompletePaymentsAndRefunds(t *testing.T) {
	failed := strings.Replace(strings.Replace(cfPayment, "1234567890123456789", "2", 1), "SUCCESS", "FAILED", 1)
	for _, refundStatus := range []string{"SUCCESS", "PENDING", "PENDING_APPROVAL", "ONHOLD", "CANCELLED", "REJECTED"} {
		t.Run(refundStatus, func(t *testing.T) {
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/refunds") {
					fmt.Fprintf(w, "[%s]", strings.Replace(cfRefund, "SUCCESS", refundStatus, 1))
				} else if strings.HasSuffix(r.URL.Path, "/payments") {
					fmt.Fprintf(w, "[%s,%s]", failed, cfPayment)
				} else {
					fmt.Fprint(w, cfPayment)
				}
			})
			page, err := p.ListOrderPayments(context.Background(), cfOrderID, PageQuery{Count: 1})
			if err != nil {
				t.Fatal(err)
			}
			if !page.Complete || page.HasMore || len(page.Items) != 2 || page.Items[0].Captured || !page.Items[1].Captured {
				t.Fatal("lost attempts or false capture")
			}
			want := int64(0)
			if refundStatus == "SUCCESS" {
				want = 900
			}
			if page.Items[1].AmountRefundedPaise != want {
				t.Fatal("incorrect refund aggregate")
			}
			got, err := p.FetchOrderPayment(context.Background(), cfOrderID, "1234567890123456789")
			if err != nil || got.AmountRefundedPaise != want {
				t.Fatal("scoped payment read differs", err)
			}
			refunds, err := p.ListOrderPaymentRefunds(context.Background(), cfOrderID, "2", PageQuery{Count: 1})
			if err != nil || !refunds.Complete || len(refunds.Items) != 0 {
				t.Fatal("wrong payment refund leakage", err)
			}
		})
	}
}

func TestCashfreeRejectsIncompleteOrInconsistentCollections(t *testing.T) {
	for _, tc := range []struct{ name, payments, refunds string }{
		{"duplicate payment", "[" + cfPayment + "," + cfPayment + "]", "[]"},
		{"wrong order", "[" + strings.Replace(cfPayment, cfOrderID, "wrong_order", 1) + "]", "[]"},
		{"not captured", "[" + strings.Replace(cfPayment, `"is_captured":true`, `"is_captured":false`, 1) + "]", "[]"},
		{"preauth", "[" + strings.Replace(cfPayment, `"authorization":null`, `"authorization":{"status":"PENDING"}`, 1) + "]", "[]"},
		{"surcharge", "[" + strings.Replace(cfPayment, `"payment_surcharge_service_charge":0`, `"payment_surcharge_service_charge":1`, 1) + "]", "[]"},
		{"unknown payment status", "[" + strings.Replace(cfPayment, "SUCCESS", "NEW_STATUS", 1) + "]", "[]"},
		{"truncated payments", "[" + cfPayment, "[]"},
		{"truncated refunds", "[" + cfPayment + "]", "["},
		{"wrapped collection", "{\"items\":[" + cfPayment + "]}", "[]"},
		{"duplicate refund", "[" + cfPayment + "]", "[" + cfRefund + "," + cfRefund + "]"},
		{"wrong refund payment", "[" + cfPayment + "]", "[" + strings.Replace(cfRefund, "1234567890123456789", "555", 1) + "]"},
		{"excess refund", "[" + cfPayment + "]", "[" + strings.Replace(cfRefund, "9.00", "1000.00", 1) + "]"},
		{"unknown refund status", "[" + cfPayment + "]", "[" + strings.Replace(cfRefund, "SUCCESS", "NEW_STATUS", 1) + "]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/refunds") {
					fmt.Fprint(w, tc.refunds)
				} else {
					fmt.Fprint(w, tc.payments)
				}
			})
			page, err := p.ListOrderPayments(context.Background(), cfOrderID, PageQuery{Count: 100})
			if err == nil || page.Complete {
				t.Fatal("incomplete evidence accepted")
			}
		})
	}
}
