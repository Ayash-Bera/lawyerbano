package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCashfreeCheckoutIdentitySurvivesRecovery(t *testing.T) {
	expires := time.Date(2026, 12, 30, 9, 15, 0, 0, time.UTC)
	original := CheckoutIdentity{LocalOrderID: cfLocalID, QuoteID: "choice_fixture", CustomerID: "fixture_user", CustomerPhone: "1900000000", ExpiresAt: expires}
	for _, tc := range []struct {
		name, old, replacement string
		change                 func(*CheckoutIdentity)
	}{
		{name: "original"},
		{"changed customer", "fixture_user", "other_user", func(v *CheckoutIdentity) { v.CustomerID = "other_user" }},
		{"changed phone", "1900000000", "1900000001", func(v *CheckoutIdentity) { v.CustomerPhone = "1900000001" }},
		{"changed choice", "choice_fixture", "other_choice", func(v *CheckoutIdentity) { v.QuoteID = "other_choice" }},
		{"changed expiry", "09:15:00Z", "09:16:00Z", func(v *CheckoutIdentity) { v.ExpiresAt = expires.Add(time.Minute) }},
		{"subsecond expiry", "09:15:00Z", "09:15:00.001Z", func(v *CheckoutIdentity) { v.ExpiresAt = expires.Add(time.Millisecond) }},
		{name: "equivalent offset", old: "09:15:00Z", replacement: "14:45:00+05:30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := cfOrder
			if tc.old != "" {
				raw = strings.Replace(raw, tc.old, tc.replacement, 1)
			}
			want := original
			if tc.change != nil {
				tc.change(&want)
			}
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, raw) })
			r := cashfreeRequest()
			r.ExpiresAt = r.ExpiresAt.Add(123 * time.Millisecond)
			created, err := p.CreateOrder(context.Background(), r)
			if tc.change != nil {
				var providerErr *ProviderError
				if !errors.As(err, &providerErr) || providerErr.Kind != OutcomeUnknown {
					t.Fatal("changed create identity must remain uncertain", err)
				}
			} else if err != nil || created.CheckoutIdentity == nil || *created.CheckoutIdentity != want {
				t.Fatal("create did not return original identity", err)
			}
			read, err := p.FetchOrder(context.Background(), cfOrderID)
			if err != nil || read.CheckoutIdentity == nil || *read.CheckoutIdentity != want {
				t.Fatal("read lost provider checkout identity", err)
			}
			page, err := p.FindOrdersByReceipt(context.Background(), ReceiptQuery{Receipt: cfOrderID, Page: PageQuery{Count: 100}})
			if err != nil || !page.Complete || len(page.Items) != 1 || page.Items[0].CheckoutIdentity == nil || *page.Items[0].CheckoutIdentity != want {
				t.Fatal("recovery lost provider checkout identity", err)
			}
		})
	}
}

func TestCashfreeRejectsMalformedCheckoutIdentity(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement string }{
		{"missing tags", "order_tags", "unused_tags"},
		{"missing local ID", "local_order_id", "unused_local_id"},
		{"different local ID", cfLocalID, cfRefundID},
		{"missing choice", "quote_id", "unused_quote_id"},
		{"empty choice", "choice_fixture", ""},
		{"oversized choice", "choice_fixture", strings.Repeat("x", 101)},
		{"missing customer", "customer_details", "unused_customer"},
		{"missing customer ID", "customer_id", "unused_customer_id"},
		{"invalid customer ID", "fixture_user", "invalid/customer"},
		{"missing phone", "customer_phone", "unused_phone"},
		{"invalid phone", "1900000000", "+not-a-phone"},
		{"numeric phone", `"1900000000"`, "1900000000"},
		{"missing expiry", "order_expiry_time", "unused_expiry"},
		{"empty expiry", "2026-12-30T09:15:00Z", ""},
		{"invalid expiry", "2026-12-30T09:15:00Z", "2026-12-30"},
		{"zero expiry", "2026-12-30T09:15:00Z", "0001-01-01T00:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(cfOrder, tc.old, tc.replacement, 1)
			p := cashfreeFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, raw) })
			_, err := p.CreateOrder(context.Background(), cashfreeRequest())
			var providerErr *ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != OutcomeUnknown || !errors.Is(err, ErrInvalidProviderResponse) {
				t.Fatal("malformed create response must remain uncertain", err)
			}
			if _, err = p.FetchOrder(context.Background(), cfOrderID); !errors.Is(err, ErrInvalidProviderResponse) {
				t.Fatal("malformed read identity accepted", err)
			}
			page, err := p.FindOrdersByReceipt(context.Background(), ReceiptQuery{Receipt: cfOrderID, Page: PageQuery{Count: 100}})
			if !errors.Is(err, ErrInvalidProviderResponse) || page.Complete {
				t.Fatal("malformed recovery identity accepted", err)
			}
		})
	}
}
