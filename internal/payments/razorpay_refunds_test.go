package payments

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const refundOperationID = "550e8400-e29b-41d4-a716-446655440000"

func refundRequest() RefundRequest {
	return RefundRequest{PaymentID: "pay_1", IdempotencyKey: refundOperationID, Receipt: refundOperationID, Total: Money{5000, "INR"}}
}
func refundResponse() string {
	return strings.TrimSuffix(refundJSON, "}") + `,"receipt":"` + refundOperationID + `","speed_requested":"normal"}`
}

func TestRefundPayloadAndSDKUseIdenticalFrozenBytes(t *testing.T) {
	for _, amount := range []int64{100, 5000, 9000000000000000} {
		t.Run(fmt.Sprint(amount), func(t *testing.T) {
			r := refundRequest()
			r.Total.AmountPaise = amount
			payload, err := RefundPayload(r)
			want := fmt.Sprintf(`{"amount":%d,"receipt":"%s","speed":"normal"}`, amount, refundOperationID)
			if err != nil || string(payload) != want {
				t.Fatalf("payload=%s err=%v", payload, err)
			}
			var calls atomic.Int32
			p := localProvider(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(req.Body)
				if err != nil || string(body) != string(payload) || req.Header.Get("X-Refund-Idempotency") != refundOperationID || req.URL.Path != "/v1/payments/pay_1/refund" || req.Method != http.MethodPost {
					t.Errorf("wrong SDK refund request")
				}
				key, secret, ok := req.BasicAuth()
				if !ok || key != "rzp_test_local" || secret != "local-secret" {
					t.Error("SDK credentials missing")
				}
				fmt.Fprint(w, strings.Replace(refundResponse(), `"amount":5000`, fmt.Sprintf(`"amount":%d`, amount), 1))
			})
			for range 2 {
				got, err := p.CreateRefund(context.Background(), r)
				if err != nil || got.Refund.Total != r.Total || got.Receipt != refundOperationID || got.MerchantContext != "acc_local:test" || got.Refund.ID != "rfnd_1" {
					t.Fatalf("refund=%+v err=%v", got, err)
				}
			}
			if calls.Load() != 2 {
				t.Fatalf("adapter retried: calls=%d", calls.Load())
			}
		})
	}
}

func TestRefundRejectsInvalidRequestWithoutDispatch(t *testing.T) {
	var calls atomic.Int32
	p, err := NewRazorpay(providerConfig(), transportFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected dispatch")
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*RefundRequest)
	}{
		{"minimum", func(r *RefundRequest) { r.Total.AmountPaise = 99 }},
		{"zero", func(r *RefundRequest) { r.Total.AmountPaise = 0 }},
		{"negative", func(r *RefundRequest) { r.Total.AmountPaise = -1 }},
		{"maximum", func(r *RefundRequest) { r.Total.AmountPaise = 9000000000000001 }},
		{"currency", func(r *RefundRequest) { r.Total.Currency = "USD" }},
		{"payment path", func(r *RefundRequest) { r.PaymentID = "pay_1/extra" }},
		{"nil key", func(r *RefundRequest) { r.IdempotencyKey = "00000000-0000-0000-0000-000000000000" }},
		{"uppercase key", func(r *RefundRequest) { r.IdempotencyKey = strings.ToUpper(refundOperationID) }},
		{"noncanonical key", func(r *RefundRequest) { r.IdempotencyKey = strings.ReplaceAll(refundOperationID, "-", "") }},
		{"receipt", func(r *RefundRequest) { r.Receipt = "receipt_1" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := refundRequest()
			tc.change(&r)
			if body, err := RefundPayload(r); !errors.Is(err, ErrInvalidProviderRequest) || body != nil {
				t.Fatalf("invalid payload=%s err=%v", body, err)
			}
			_, err := p.CreateRefund(context.Background(), r)
			var pe *ProviderError
			if !errors.Is(err, ErrInvalidProviderRequest) || !errors.As(err, &pe) || pe.Kind != Unsent {
				t.Fatalf("error=%v", err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.CreateRefund(ctx, refundRequest()); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel=%v", err)
	}
	if _, err := p.CreateRefund(nil, refundRequest()); !errors.Is(err, ErrInvalidProviderRequest) {
		t.Fatalf("nil context=%v", err)
	}
	disabled, _ := NewRazorpay(RazorpayConfig{}, nil)
	if _, err := disabled.CreateRefund(context.Background(), refundRequest()); !errors.Is(err, ErrProviderDisabled) {
		t.Fatalf("disabled=%v", err)
	}
	if _, err := p.FetchRefund(context.Background(), "pay_1", "rfnd_1/extra"); !errors.Is(err, ErrInvalidProviderRequest) {
		t.Fatal("unsafe refund ID accepted")
	}
	if _, err := p.ListRefunds(context.Background(), "pay_1", PageQuery{101, 0}); !errors.Is(err, ErrInvalidProviderRequest) {
		t.Fatal("unbounded page accepted")
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected calls=%d", calls.Load())
	}
}

func TestRefundOutcomePreservesAmbiguityWithoutMutationRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		kind   ProviderErrorKind
	}{
		{"in progress", 409, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Another request with the same idempotency key is still in progress."}}`, OutcomeUnknown},
		{"payload conflict", 409, `{"error":{"code":"BAD_REQUEST_ERROR","description":"Different request with the same idempotency key has already been processed."}}`, OutcomeUnknown},
		{"rejected request", 400, `{"error":{"code":"BAD_REQUEST_ERROR","description":"private details"}}`, Rejected},
		{"unauthorized", 401, `{}`, Rejected},
		{"rate limit", 429, `{}`, OutcomeUnknown},
		{"timeout status", 408, `{}`, OutcomeUnknown},
		{"server error", 500, `{}`, OutcomeUnknown},
		{"redirect", 307, `{}`, OutcomeUnknown},
		{"malformed success", 200, `{`, OutcomeUnknown},
		{"missing response", 204, ``, OutcomeUnknown},
		{"wrong payment", 200, strings.Replace(refundResponse(), `"pay_1"`, `"pay_other"`, 1), OutcomeUnknown},
		{"wrong receipt", 200, strings.Replace(refundResponse(), refundOperationID, "other", 1), OutcomeUnknown},
		{"wrong amount", 200, strings.Replace(refundResponse(), `"amount":5000`, `"amount":5001`, 1), OutcomeUnknown},
		{"fractional amount", 200, strings.Replace(refundResponse(), `"amount":5000`, `"amount":5000.5`, 1), OutcomeUnknown},
		{"exponent amount", 200, strings.Replace(refundResponse(), `"amount":5000`, `"amount":5e3`, 1), OutcomeUnknown},
		{"overflow amount", 200, strings.Replace(refundResponse(), `"amount":5000`, `"amount":9223372036854775808`, 1), OutcomeUnknown},
		{"wrong speed", 200, strings.Replace(refundResponse(), `"speed_requested":"normal"`, `"speed_requested":"optimum"`, 1), OutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "https://other.example/")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			got, err := p.CreateRefund(context.Background(), refundRequest())
			var pe *ProviderError
			if !errors.As(err, &pe) || pe.Kind != tc.kind || pe.HTTPStatus != tc.status || pe.RetryableRead || got != (RefundDetails{}) {
				t.Fatalf("got=%+v error=%+v", got, err)
			}
			if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "Different request") {
				t.Fatal("provider body exposed")
			}
			if calls.Load() != 1 {
				t.Fatalf("calls=%d", calls.Load())
			}
		})
	}
}

func TestRefundReadsBindPaymentAndRetainTerminalPageEvidence(t *testing.T) {
	var calls atomic.Int32
	p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("X-Refund-Idempotency") != "" {
			t.Error("read mutation header or method")
		}
		switch r.URL.Path {
		case "/v1/payments/pay_1/refunds/rfnd_1":
			fmt.Fprint(w, refundResponse())
		case "/v1/payments/pay_1/refunds":
			if r.URL.Query().Get("count") != "1" {
				t.Error("wrong page size")
			}
			if r.URL.Query().Get("skip") == "0" {
				fmt.Fprintf(w, `{"entity":"collection","count":1,"items":[%s]}`, refundResponse())
			} else if r.URL.Query().Get("skip") == "1" {
				fmt.Fprint(w, `{"entity":"collection","count":0,"items":[]}`)
			} else {
				t.Error("wrong offset")
			}
		default:
			t.Error("wrong SDK refund read path")
			w.WriteHeader(404)
		}
	})
	got, err := p.FetchRefund(context.Background(), "pay_1", "rfnd_1")
	if err != nil || got.Receipt != refundOperationID || got.MerchantContext != "acc_local:test" {
		t.Fatalf("refund=%+v err=%v", got, err)
	}
	first, err := p.ListRefunds(context.Background(), "pay_1", PageQuery{1, 0})
	if err != nil || first.Complete || !first.HasMore || first.NextSkip != 1 || len(first.Items) != 1 || first.Items[0] != got {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	last, err := p.ListRefunds(context.Background(), "pay_1", PageQuery{1, 1})
	if err != nil || !last.Complete || last.HasMore || last.NextSkip != 1 || len(last.Items) != 0 {
		t.Fatalf("last=%+v err=%v", last, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls=%d", calls.Load())
	}
}

func TestRefundReadsRejectWrongBindingsAndBadCollections(t *testing.T) {
	for _, body := range []string{
		strings.Replace(refundResponse(), `"pay_1"`, `"pay_other"`, 1),
		strings.Replace(refundResponse(), `"rfnd_1"`, `"rfnd_other"`, 1),
		strings.Replace(refundResponse(), `"receipt":"`+refundOperationID+`"`, `"receipt":23`, 1),
	} {
		p := localProvider(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if _, err := p.FetchRefund(context.Background(), "pay_1", "rfnd_1"); !errors.Is(err, ErrInvalidProviderResponse) {
			t.Fatalf("wrong binding accepted: %v", err)
		}
	}
	for _, body := range []string{
		`{"entity":"collection","count":2,"items":[]}`,
		fmt.Sprintf(`{"entity":"collection","count":1,"items":[%s]}`, strings.Replace(refundResponse(), `"pay_1"`, `"pay_other"`, 1)),
	} {
		p := localProvider(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if _, err := p.ListRefunds(context.Background(), "pay_1", PageQuery{1, 0}); !errors.Is(err, ErrInvalidProviderResponse) {
			t.Fatalf("invalid page accepted: %v", err)
		}
	}
	for _, receipt := range []string{`null`, `"external receipt"`} {
		body := strings.Replace(refundResponse(), `"receipt":"`+refundOperationID+`"`, `"receipt":`+receipt, 1)
		body = strings.Replace(body, `"amount":5000`, `"amount":1`, 1)
		p := localProvider(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if got, err := p.FetchRefund(context.Background(), "pay_1", "rfnd_1"); err != nil || got.Refund.Total.AmountPaise != 1 {
			t.Fatalf("historical refund lost: %+v %v", got, err)
		}
	}
}

func TestRefundDispatchUsesDeadline(t *testing.T) {
	var calls atomic.Int32
	config := providerConfig()
	config.Timeout = 10 * time.Millisecond
	p, err := NewRazorpay(config, transportFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		<-r.Context().Done()
		return nil, r.Context().Err()
	}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.CreateRefund(context.Background(), refundRequest())
	var pe *ProviderError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &pe) || pe.Kind != OutcomeUnknown || calls.Load() != 1 {
		t.Fatalf("timeout=%v calls=%d", err, calls.Load())
	}
}

func TestRefundClosesBoundedBodiesAndClassifiesReadBackoff(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		kind   ProviderErrorKind
		retry  bool
	}{
		{"success", 200, refundResponse(), "", false},
		{"oversized", 200, strings.Repeat("x", 4097), OutcomeUnknown, false},
		{"error", 400, `{"error":{"code":"BAD_REQUEST_ERROR"}}`, Rejected, false},
		{"rate limit", 429, `{}`, OutcomeUnknown, true},
		{"server", 503, `{}`, OutcomeUnknown, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var closed atomic.Bool
			p, err := NewRazorpay(providerConfig(), transportFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: trackedBody{strings.NewReader(tc.body), &closed}, Request: r}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.CreateRefund(context.Background(), refundRequest())
			if !closed.Load() {
				t.Fatal("refund response body leaked")
			}
			if tc.kind == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var pe *ProviderError
				if !errors.As(err, &pe) || pe.Kind != tc.kind {
					t.Fatalf("error=%v", err)
				}
			}
			closed.Store(false)
			_, err = p.FetchRefund(context.Background(), "pay_1", "rfnd_1")
			if !closed.Load() {
				t.Fatal("read response body leaked")
			}
			if tc.kind != "" {
				var pe *ProviderError
				if !errors.As(err, &pe) || pe.RetryableRead != tc.retry {
					t.Fatalf("read=%v", err)
				}
			}
		})
	}
}
