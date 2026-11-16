package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

const orderJSON = `{"id":"order_1","entity":"order","receipt":"receipt_1","amount":15000,"currency":"INR","amount_paid":15000,"amount_due":0,"status":"paid","attempts":1,"created_at":1700000000,"partial_payment":false}`
const paymentJSON = `{"id":"pay_1","entity":"payment","order_id":"order_1","amount":15000,"currency":"INR","captured":true,"status":"captured","amount_refunded":0,"refund_status":null,"created_at":1700000000}`
const refundJSON = `{"id":"rfnd_1","entity":"refund","payment_id":"pay_1","amount":5000,"currency":"INR","status":"processed","created_at":1700000010}`

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func providerConfig() RazorpayConfig {
	return RazorpayConfig{Enabled: true, KeyID: "rzp_test_local", KeySecret: "local-secret", MerchantAccountID: "acc_local", Mode: "test", WebhookSecrets: []string{"current-hook", "previous-hook"}, Timeout: time.Second, MaxResponseBytes: 4096}
}
func localProvider(t *testing.T, handler http.HandlerFunc) *Razorpay {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	target, _ := url.Parse(server.URL)
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.razorpay.com" {
			t.Errorf("unexpected production target %s", r.URL.Host)
		}
		r = r.Clone(r.Context())
		r.URL.Scheme = target.Scheme
		r.URL.Host = target.Host
		return server.Client().Transport.RoundTrip(r)
	})
	p, err := NewRazorpay(providerConfig(), transport)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRazorpaySDKOperationsUseTypedExactResponses(t *testing.T) {
	var calls atomic.Int32
	p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		key, secret, ok := r.BasicAuth()
		if !ok || key != "rzp_test_local" || secret != "local-secret" {
			t.Error("SDK authentication missing")
		}
		if r.Method == "POST" {
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if string(body["amount"]) != "15000" || string(body["receipt"]) != `"receipt_1"` || string(body["partial_payment"]) != "false" {
				t.Errorf("unexpected order data %s", body["amount"])
			}
			created := strings.NewReplacer(`"status":"paid"`, `"status":"created"`, `"amount_paid":15000`, `"amount_paid":0`, `"amount_due":0`, `"amount_due":15000`, `"attempts":1`, `"attempts":0`).Replace(orderJSON)
			fmt.Fprint(w, created)
			return
		}
		switch r.URL.Path {
		case "/v1/orders/order_1":
			fmt.Fprint(w, orderJSON)
		case "/v1/payments/pay_1":
			fmt.Fprint(w, paymentJSON)
		case "/v1/orders":
			if r.URL.Query().Get("receipt") != "receipt_1" || r.URL.Query().Get("count") != "2" || r.URL.Query().Get("skip") != "0" {
				t.Error("receipt pagination missing")
			}
			fmt.Fprintf(w, `{"entity":"collection","count":1,"items":[%s]}`, orderJSON)
		case "/v1/orders/order_1/payments":
			fmt.Fprintf(w, `{"entity":"collection","count":1,"items":[%s]}`, paymentJSON)
		case "/v1/payments/pay_1/refunds":
			fmt.Fprintf(w, `{"entity":"collection","count":1,"items":[%s]}`, refundJSON)
		default:
			t.Error("unexpected SDK path")
			w.WriteHeader(404)
		}
	})
	ctx := context.Background()
	o, err := p.CreateOrder(ctx, CreateOrderRequest{Total: Money{15000, "INR"}, Receipt: "receipt_1", LocalOrderID: "local_1", QuoteID: "quote_1"})
	if err != nil || o.ID != "order_1" || o.MerchantContext != "acc_local:test" || o.Total.AmountPaise != 15000 || o.Status != "created" || o.AmountPaidPaise != 0 {
		t.Fatalf("order=%+v err=%v", o, err)
	}
	if got, err := p.FetchOrder(ctx, "order_1"); err != nil || got.ID != o.ID {
		t.Fatalf("fetch order: %+v %v", got, err)
	}
	if got, err := p.FetchPayment(ctx, "pay_1"); err != nil || !got.Captured || got.OrderID != o.ID {
		t.Fatalf("fetch payment: %+v %v", got, err)
	}
	if got, err := p.FindOrdersByReceipt(ctx, ReceiptQuery{"receipt_1", PageQuery{2, 0}}); err != nil || !got.Complete || got.HasMore || len(got.Items) != 1 {
		t.Fatalf("orders: %+v %v", got, err)
	}
	if got, err := p.ListOrderPayments(ctx, "order_1", PageQuery{2, 0}); err != nil || !got.Complete || len(got.Items) != 1 {
		t.Fatalf("payments: %+v %v", got, err)
	}
	if got, err := p.ListPaymentRefunds(ctx, "pay_1", PageQuery{2, 0}); err != nil || !got.Complete || len(got.Items) != 1 || got.Items[0].Total.AmountPaise != 5000 {
		t.Fatalf("refunds: %+v %v", got, err)
	}
	if calls.Load() != 6 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestRazorpayNeverDispatchesInvalidOrDisabledRequests(t *testing.T) {
	var calls atomic.Int32
	transport := transportFunc(func(*http.Request) (*http.Response, error) { calls.Add(1); return nil, errors.New("must not dispatch") })
	p, err := NewRazorpay(RazorpayConfig{}, transport)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.FetchOrder(context.Background(), "order_1"); !errors.Is(err, ErrProviderDisabled) {
		t.Fatalf("disabled error=%v", err)
	}
	p, err = NewRazorpay(providerConfig(), transport)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = p.FetchOrder(ctx, "order_1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled error=%v", err)
	}
	for _, id := range []string{"", "order_1/other", "order_1?secret", "pay_1"} {
		if _, err = p.FetchOrder(context.Background(), id); !errors.Is(err, ErrInvalidProviderRequest) {
			t.Fatalf("unsafe ID %q error=%v", id, err)
		}
	}
	if _, err = p.CreateOrder(context.Background(), CreateOrderRequest{Total: Money{99, "INR"}, Receipt: "receipt_1", LocalOrderID: "local_1", QuoteID: "quote_1"}); !errors.Is(err, ErrInvalidProviderRequest) {
		t.Fatal("provider minimum not checked")
	}
	if _, err = p.FindOrdersByReceipt(context.Background(), ReceiptQuery{"receipt_1", PageQuery{101, 0}}); !errors.Is(err, ErrInvalidProviderRequest) {
		t.Fatal("unbounded pagination accepted")
	}
	if calls.Load() != 0 {
		t.Fatalf("dispatched %d invalid calls", calls.Load())
	}
	bad := providerConfig()
	bad.Mode = "live"
	if _, err = NewRazorpay(bad, transport); !errors.Is(err, ErrInvalidProviderConfig) {
		t.Fatal("key/mode mismatch accepted")
	}
}

func TestRazorpayMutationOutcomeAndReadRetryClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		kind   ProviderErrorKind
		retry  bool
	}{{"duplicate receipt", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"private provider payload"}}`, Rejected, false}, {"unauthorized", 401, `{}`, Rejected, false}, {"rate limited", 429, `{}`, OutcomeUnknown, true}, {"server error", 503, `{}`, OutcomeUnknown, true}, {"malformed success", 200, `{`, OutcomeUnknown, false}, {"empty success", 204, ``, OutcomeUnknown, false}, {"redirect", 302, `{}`, OutcomeUnknown, false}} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "https://other.example/")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			_, err := p.CreateOrder(context.Background(), CreateOrderRequest{Total: Money{15000, "INR"}, Receipt: "receipt_1", LocalOrderID: "local_1", QuoteID: "quote_1"})
			var pe *ProviderError
			if !errors.As(err, &pe) || pe.Kind != tc.kind || pe.HTTPStatus != tc.status || pe.RetryableRead {
				t.Fatalf("mutation error=%+v", err)
			}
			if strings.Contains(err.Error(), "private") {
				t.Fatal("raw payload exposed")
			}
			_, err = p.FetchOrder(context.Background(), "order_1")
			if !errors.As(err, &pe) || pe.RetryableRead != tc.retry {
				t.Fatalf("read retry=%+v", err)
			}
			if calls.Load() != 2 {
				t.Fatalf("unexpected retry calls=%d", calls.Load())
			}
		})
	}
}

func TestRazorpayContextTimeoutStopsActualHTTPAndDoesNotRetry(t *testing.T) {
	var calls atomic.Int32
	p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := p.CreateOrder(ctx, CreateOrderRequest{Total: Money{15000, "INR"}, Receipt: "receipt_1", LocalOrderID: "local_1", QuoteID: "quote_1"})
	var pe *ProviderError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &pe) || pe.Kind != OutcomeUnknown || calls.Load() != 1 || time.Since(start) > 300*time.Millisecond {
		t.Fatalf("timeout err=%v calls=%d", err, calls.Load())
	}
}

type trackedBody struct {
	io.Reader
	closed *atomic.Bool
}

func (b trackedBody) Close() error { b.closed.Store(true); return nil }
func TestRazorpayBoundsAndClosesEveryBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{{"oversized", 200, strings.Repeat("x", 4097)}, {"error body", 400, `{"error":{"code":"BAD_REQUEST_ERROR"}}`}, {"valid", 200, orderJSON}} {
		t.Run(tc.name, func(t *testing.T) {
			var closed atomic.Bool
			p, err := NewRazorpay(providerConfig(), transportFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: trackedBody{strings.NewReader(tc.body), &closed}, Request: r}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.FetchOrder(context.Background(), "order_1")
			if !closed.Load() {
				t.Fatal("original response body leaked")
			}
			if tc.name == "oversized" && !errors.Is(err, ErrInvalidProviderResponse) {
				t.Fatalf("oversized error=%v", err)
			}
			if tc.name == "valid" && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRazorpayExactIntegerAndEntityValidation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
		want       int64
	}{{"exact upper", strings.ReplaceAll(orderJSON, "15000", "9000000000000000"), true, 9000000000000000}, {"fraction", strings.Replace(orderJSON, `"amount":15000`, `"amount":15000.5`, 1), false, 0}, {"exponent", strings.Replace(orderJSON, `"amount":15000`, `"amount":15e3`, 1), false, 0}, {"quoted", strings.Replace(orderJSON, `"amount":15000`, `"amount":"15000"`, 1), false, 0}, {"overflow", strings.Replace(orderJSON, `"amount":15000`, `"amount":9223372036854775808`, 1), false, 0}, {"missing amount", strings.Replace(orderJSON, `"amount":15000,`, "", 1), false, 0}, {"wrong entity", strings.Replace(orderJSON, `"entity":"order"`, `"entity":"payment"`, 1), false, 0}, {"wrong ID", strings.Replace(orderJSON, `"id":"order_1"`, `"id":"order_other"`, 1), false, 0}, {"trailing JSON", orderJSON + `{}`, false, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			p := localProvider(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, tc.body) })
			got, err := p.FetchOrder(context.Background(), "order_1")
			if tc.valid {
				if err != nil || got.Total.AmountPaise != tc.want {
					t.Fatalf("order=%+v err=%v", got, err)
				}
			} else if !errors.Is(err, ErrInvalidProviderResponse) {
				t.Fatalf("invalid response error=%v", err)
			}
		})
	}
}

func TestRazorpayPageCompletenessCannotHideAdditionalMatches(t *testing.T) {
	p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("skip") == "0" {
			fmt.Fprintf(w, `{"entity":"collection","count":1,"items":[%s]}`, orderJSON)
		} else {
			fmt.Fprint(w, `{"entity":"collection","count":0,"items":[]}`)
		}
	})
	first, err := p.FindOrdersByReceipt(context.Background(), ReceiptQuery{"receipt", PageQuery{1, 0}})
	if err != nil || first.Complete || !first.HasMore || first.NextSkip != 1 || first.Items[0].Receipt != "receipt_1" {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	last, err := p.FindOrdersByReceipt(context.Background(), ReceiptQuery{"receipt", PageQuery{1, first.NextSkip}})
	if err != nil || !last.Complete || last.HasMore {
		t.Fatalf("last=%+v err=%v", last, err)
	}
	p = localProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"entity":"collection","count":2,"items":[%s]}`, orderJSON)
	})
	if _, err = p.FindOrdersByReceipt(context.Background(), ReceiptQuery{"receipt", PageQuery{2, 0}}); !errors.Is(err, ErrInvalidProviderResponse) {
		t.Fatal("inconsistent count accepted")
	}
}

func testSignature(body, secret string) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(body))
	return hex.EncodeToString(h.Sum(nil))
}
func TestRazorpaySDKSignaturesBindStoredOrderAndRawWebhook(t *testing.T) {
	p, err := NewRazorpay(providerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	sig := testSignature("order_1|pay_1", "local-secret")
	if err = p.VerifyCheckout("order_1", "pay_1", sig); err != nil {
		t.Fatal(err)
	}
	if err = p.VerifyCheckout("order_other", "pay_1", sig); !errors.Is(err, ErrInvalidSignature) {
		t.Fatal("signature accepted other stored order")
	}
	body := fmt.Sprintf(`{"account_id":"acc_local","event":"payment.captured","created_at":1700000010,"payload":{"payment":{"entity":%s}}}`, paymentJSON)
	for _, secret := range []string{"current-hook", "previous-hook"} {
		got, err := p.VerifyWebhook([]byte(body), testSignature(body, secret))
		if err != nil || got.Payment == nil || got.Payment.ID != "pay_1" || got.BodySHA256 != sha256.Sum256([]byte(body)) {
			t.Fatalf("webhook=%+v err=%v", got, err)
		}
	}
	if _, err = p.VerifyWebhook([]byte(body+" "), testSignature(body, "current-hook")); !errors.Is(err, ErrInvalidSignature) {
		t.Fatal("mutated raw body accepted")
	}
	wrong := strings.Replace(body, "acc_local", "acc_other", 1)
	if _, err = p.VerifyWebhook([]byte(wrong), testSignature(wrong, "current-hook")); !errors.Is(err, ErrInvalidProviderResponse) {
		t.Fatal("other merchant accepted")
	}
	if _, err = p.VerifyWebhook([]byte("{"), "invalid"); !errors.Is(err, ErrInvalidSignature) {
		t.Fatal("unverified body parsed")
	}
}
