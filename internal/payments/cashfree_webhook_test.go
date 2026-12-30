package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func cashfreeSign(raw []byte, timestamp, secret string) string {
	h := hmac.New(sha256.New, []byte(secret))
	_, _ = h.Write([]byte(timestamp))
	_, _ = h.Write(raw)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func TestCashfreeWebhookAuthenticationAndReplay(t *testing.T) {
	p, err := NewCashfree(cashfreeTestConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"data":{"order":{"order_id":"` + cfOrderID + `","order_amount":999.00,"order_currency":"INR"},"payment":` + cfPayment + `},"event_time":"2026-12-30T09:01:01Z","type":"PAYMENT_SUCCESS_WEBHOOK"}`)
	timestamp := "1798621261000"
	signature := cashfreeSign(raw, timestamp, p.config.ClientSecret)
	v, err := p.VerifyCashfreeWebhook(raw, signature, timestamp)
	if err != nil || v.Payment == nil || !v.Payment.Captured || v.Type != "payment.captured" || v.OrderID != cfOrderID || v.BodySHA256 != sha256.Sum256(raw) || v.Binding == nil || v.AccountID != p.config.MerchantAccountID || v.EventID == "" {
		t.Fatal("valid webhook rejected or misbound", err)
	}
	replay, err := p.VerifyCashfreeWebhook(raw, signature, timestamp)
	if err != nil || replay.BodySHA256 != v.BodySHA256 {
		t.Fatal("duplicate or delayed webhook lost deterministic identity")
	}
	changed := append(append([]byte{}, raw...), ' ')
	conflict, err := p.VerifyCashfreeWebhook(changed, cashfreeSign(changed, timestamp, p.config.ClientSecret), timestamp)
	if err != nil || conflict.EventID != v.EventID || conflict.BodySHA256 == v.BodySHA256 {
		t.Fatal("semantic event identity lost payload collision evidence", err)
	}
	for _, tc := range []struct {
		body                 []byte
		signature, timestamp string
	}{
		{append(append([]byte{}, raw...), ' '), signature, timestamp},
		{raw, signature, "1798621261001"},
		{raw, cashfreeSign(raw, timestamp, "other_secret"), timestamp},
		{raw, "garbage", timestamp},
		{raw, cashfreeSign(raw, "-1", p.config.ClientSecret), "-1"},
		{raw, signature, timestamp + "\n"},
	} {
		if _, err := p.VerifyCashfreeWebhook(tc.body, tc.signature, tc.timestamp); err == nil {
			t.Fatal("invalid signature or timestamp accepted")
		}
	}
	if err := p.VerifyCheckout(cfOrderID, "123", signature); err == nil {
		t.Fatal("accepted client checkout proof")
	}
	if _, err := p.FetchPayment(context.Background(), "123"); err == nil {
		t.Fatal("unscoped payment read accepted")
	}
}

func TestCashfreeWebhookStatusAndOrderValidation(t *testing.T) {
	p, _ := NewCashfree(cashfreeTestConfig(), nil)
	for _, tc := range []struct {
		event, status, want string
		valid               bool
	}{
		{"PAYMENT_SUCCESS_WEBHOOK", "SUCCESS", "payment.captured", true},
		{"PAYMENT_FAILED_WEBHOOK", "FAILED", "payment.failed", true},
		{"PAYMENT_USER_DROPPED_WEBHOOK", "USER_DROPPED", "payment.failed", true},
		{"PAYMENT_SUCCESS_WEBHOOK", "FAILED", "", false},
		{"PAYMENT_FAILED_WEBHOOK", "SUCCESS", "", false},
		{"PAYMENT_CHARGES_WEBHOOK", "SUCCESS", "", false},
	} {
		t.Run(tc.event+tc.status, func(t *testing.T) {
			payment := strings.Replace(cfPayment, "SUCCESS", tc.status, 1)
			raw := []byte(`{"data":{"order":{"order_id":"` + cfOrderID + `","order_amount":999.00,"order_currency":"INR"},"payment":` + payment + `},"event_time":"2026-12-30T09:01:01Z","type":"` + tc.event + `"}`)
			v, err := p.VerifyCashfreeWebhook(raw, cashfreeSign(raw, "1798621261000", p.config.ClientSecret), "1798621261000")
			if (err == nil) != tc.valid || (tc.valid && (v.Type != tc.want || v.Payment.Captured != (tc.status == "SUCCESS"))) {
				t.Fatal("incorrect webhook classification", err)
			}
		})
	}
	for _, status := range []string{"SUCCESS", "CANCELLED", "REJECTED", "PENDING"} {
		raw := []byte(`{"data":{"refund":` + strings.Replace(cfRefund, "SUCCESS", status, 1) + `},"event_time":"2026-12-30T09:03:01Z","type":"REFUND_STATUS_WEBHOOK"}`)
		v, err := p.VerifyCashfreeWebhook(raw, cashfreeSign(raw, "1798621381000", p.config.ClientSecret), "1798621381000")
		if err != nil || v.OrderID != cfOrderID || v.Refund == nil || (status == "SUCCESS" && v.Type != "refund.processed") || (status != "SUCCESS" && v.Type == "refund.processed") {
			t.Fatal("incorrect refund webhook", err)
		}
	}
	for _, raw := range []string{
		`{"event_time":"2026-12-30T09:01:01Z","type":"PAYMENT_SUCCESS_WEBHOOK","data":{"order":{"order_id":"` + cfOrderID + `","order_amount":998,"order_currency":"INR"},"payment":` + cfPayment + `}}`,
		`{"event_time":"2026-12-30T09:01:01Z","type":"PAYMENT_SUCCESS_WEBHOOK","type":"PAYMENT_FAILED_WEBHOOK","data":{}}`,
		`{"event_time":"2026-12-30T09:01:01Z","type":"AUTO_REFUND_STATUS_WEBHOOK","data":{}}`,
	} {
		body := []byte(raw)
		if _, err := p.VerifyCashfreeWebhook(body, cashfreeSign(body, "1798621261000", p.config.ClientSecret), "1798621261000"); err == nil {
			t.Fatal("inconsistent webhook accepted")
		}
	}
}

func TestCashfreeRefundOperations(t *testing.T) {
	for _, shape := range []string{"object", "array"} {
		t.Run(shape, func(t *testing.T) {
			var created int
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == "POST":
					created++
					if r.Header.Get("x-idempotency-key") != cfRefundID || r.URL.Path != "/pg/orders/"+cfOrderID+"/refunds" {
						t.Error("refund identity changed")
					}
					if shape == "array" {
						fmt.Fprintf(w, "[%s]", cfRefund)
					} else {
						fmt.Fprint(w, cfRefund)
					}
				case strings.HasSuffix(r.URL.Path, "/payments"):
					fmt.Fprintf(w, "[%s]", cfPayment)
				case strings.HasSuffix(r.URL.Path, "/refunds"):
					if created > 0 {
						fmt.Fprintf(w, "[%s]", cfRefund)
					} else {
						fmt.Fprint(w, "[]")
					}
				default:
					fmt.Fprint(w, strings.Replace(cfOrder, "ACTIVE", "PAID", 1))
				}
			})
			service := p.RefundsForOrder(cfOrderID)
			r := RefundRequest{PaymentID: "1234567890123456789", IdempotencyKey: cfRefundID, Receipt: cfRefundID, Total: Money{900, "INR"}}
			got, err := service.CreateRefund(context.Background(), r)
			if err != nil || got.Refund.ID != "8880001" || got.Receipt != cfRefundID || got.Refund.Status != "processed" {
				t.Fatal("refund failed", err)
			}
			got, err = service.CreateRefund(context.Background(), r)
			if err != nil || got.Refund.ID != "8880001" || created != 1 {
				t.Fatal("refund replay created again", err)
			}
			got, err = service.FetchRefund(context.Background(), r.PaymentID, "8880001")
			if err != nil || got.Refund.PaymentID != r.PaymentID {
				t.Fatal("refund lookup failed", err)
			}
			if _, err = service.FetchRefund(context.Background(), "wrong", "8880001"); err == nil {
				t.Fatal("unbound refund accepted")
			}
			page, err := service.ListRefunds(context.Background(), r.PaymentID, PageQuery{Count: 100})
			if err != nil || !page.Complete || len(page.Items) != 1 {
				t.Fatal("refund history incomplete", err)
			}
		})
	}
}

func TestCashfreeRefundMismatchesAndUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		reply  string
	}{
		{"amount", 200, strings.Replace(cfRefund, "9.00", "10.00", 1)},
		{"payment", 200, strings.Replace(cfRefund, "1234567890123456789", "123", 1)},
		{"order", 200, strings.Replace(cfRefund, cfOrderID, "another_order", 1)},
		{"receipt", 200, strings.Replace(cfRefund, cfRefundID, "another_refund", 1)},
		{"status", 200, strings.Replace(cfRefund, "SUCCESS", "UNKNOWN", 1)},
		{"conflict", 409, `{"code":"refund_already_exists"}`},
		{"timeout", 408, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.reply)
				} else if strings.HasSuffix(r.URL.Path, "/refunds") {
					fmt.Fprint(w, "[]")
				} else if strings.HasSuffix(r.URL.Path, "/payments") {
					fmt.Fprintf(w, "[%s]", cfPayment)
				} else {
					fmt.Fprint(w, strings.Replace(cfOrder, "ACTIVE", "PAID", 1))
				}
			})
			_, err := p.RefundsForOrder(cfOrderID).CreateRefund(context.Background(), RefundRequest{PaymentID: "1234567890123456789", IdempotencyKey: cfRefundID, Receipt: cfRefundID, Total: Money{900, "INR"}})
			if e, ok := err.(*ProviderError); !ok || e.Kind != OutcomeUnknown {
				t.Fatal("refund outcome falsely resolved", err)
			}
		})
	}
}
