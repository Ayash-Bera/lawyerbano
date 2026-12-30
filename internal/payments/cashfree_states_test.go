package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCashfreePaymentStatesDoNotReadRefunds(t *testing.T) {
	var paymentReads, refundReads atomic.Int32
	failed := strings.Replace(strings.Replace(cfPayment, "1234567890123456789", "2", 1), "SUCCESS", "FAILED", 1)
	pending := strings.Replace(strings.Replace(cfPayment, "1234567890123456789", "3", 1), "SUCCESS", "PENDING", 1)
	p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("payment read used a mutation")
		}
		switch r.URL.Path {
		case "/pg/orders/" + cfOrderID + "/payments":
			paymentReads.Add(1)
			fmt.Fprintf(w, "[%s,%s,%s]", failed, pending, cfPayment)
		case "/pg/orders/" + cfOrderID + "/refunds":
			refundReads.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{}`)
		default:
			t.Error("unexpected payment read path")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	page, err := p.ListOrderPaymentStates(context.Background(), cfOrderID, PageQuery{Count: 1})
	if err != nil || !page.Complete || page.HasMore || len(page.Items) != 3 || paymentReads.Load() != 1 || refundReads.Load() != 0 {
		t.Fatal("payment states depended on refund reads or clipped attempts", err)
	}
	for i, status := range []string{"failed", "created", "captured"} {
		v := page.Items[i]
		if v.Status != status || v.Captured != (i == 2) || v.OrderID != cfOrderID || v.Total != (Money{AmountPaise: 99900, Currency: "INR"}) || v.Binding == nil || *v.Binding != *p.binding() || v.AmountRefundedPaise != 0 || v.RefundStatus != "" {
			t.Fatal("incorrect payment facts or invented refund evidence")
		}
	}
	joined, err := p.ListOrderPayments(context.Background(), cfOrderID, PageQuery{Count: 1})
	if err == nil || joined.Complete || paymentReads.Load() != 2 || refundReads.Load() != 1 {
		t.Fatal("joined payments no longer require complete refunds", err)
	}
}

func TestCashfreePaymentStatesRejectIncompleteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"truncated", 200, "[" + cfPayment},
		{"wrapped", 200, `{"items":[` + cfPayment + `]}`},
		{"duplicate", 200, "[" + cfPayment + "," + cfPayment + "]"},
		{"wrong order", 200, "[" + strings.Replace(cfPayment, cfOrderID, "other_order", 1) + "]"},
		{"capture missing", 200, "[" + strings.Replace(cfPayment, `"is_captured":true`, `"is_captured":false`, 1) + "]"},
		{"partial response", 206, "[" + cfPayment + "]"},
		{"unavailable", 503, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/pg/orders/"+cfOrderID+"/payments" {
					t.Error("payment-only read reached another endpoint")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			page, err := p.ListOrderPaymentStates(context.Background(), cfOrderID, PageQuery{Count: 100})
			if err == nil || page.Complete || len(page.Items) != 0 || reads.Load() != 1 {
				t.Fatal("incomplete payment evidence accepted or retried", err)
			}
		})
	}
	p := cashfreeFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid payment query dispatched") })
	for _, tc := range []struct {
		orderID string
		page    PageQuery
	}{{"../escape", PageQuery{Count: 100}}, {cfOrderID, PageQuery{Count: 100, Skip: 1}}} {
		_, err := p.ListOrderPaymentStates(context.Background(), tc.orderID, tc.page)
		var providerErr *ProviderError
		if !errors.As(err, &providerErr) || providerErr.Kind != Unsent {
			t.Fatal("invalid payment query was not rejected before dispatch", err)
		}
	}
}
