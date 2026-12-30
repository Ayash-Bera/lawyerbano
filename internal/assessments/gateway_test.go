package assessments

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

func TestAssessmentGatewayRecoveryIdentity(t *testing.T) {
	b := payments.GatewayBinding{Provider: "cashfree", APIVersion: "2026-01-01", Environment: "sandbox", MerchantContext: "cashfree:fixture:sandbox:2026-01-01"}
	now := time.Now()
	w := PaymentWork{Binding: &b, Customer: &payments.Customer{ID: "account", Phone: "9876543210"}, Receipt: "merchant-order", Merchant: b.MerchantContext, Order: Order{ID: "local-order", Choice: Choice{ID: "choice", Currency: "INR", TotalPaise: 150000}, ExpiresAt: now}}
	identity := payments.CheckoutIdentity{LocalOrderID: w.Order.ID, QuoteID: w.Order.Choice.ID, CustomerID: w.Customer.ID, CustomerPhone: w.Customer.Phone, ExpiresAt: now.Truncate(time.Second)}
	p := payments.ProviderOrder{ID: w.Receipt, Receipt: w.Receipt, Binding: &b, MerchantContext: b.MerchantContext, Total: payments.Money{AmountPaise: 150000, Currency: "INR"}, CheckoutIdentity: &identity}
	if !Matches(w, p) {
		t.Fatal("matching original identity")
	}
	for _, change := range []func(*payments.ProviderOrder){
		func(p *payments.ProviderOrder) { p.CheckoutIdentity = nil },
		func(p *payments.ProviderOrder) { p.CheckoutIdentity.CustomerID = "other" },
		func(p *payments.ProviderOrder) { p.CheckoutIdentity.CustomerPhone = "9999999999" },
		func(p *payments.ProviderOrder) { p.CheckoutIdentity.LocalOrderID = "other" },
		func(p *payments.ProviderOrder) { p.CheckoutIdentity.QuoteID = "other-version" },
		func(p *payments.ProviderOrder) {
			p.CheckoutIdentity.ExpiresAt = p.CheckoutIdentity.ExpiresAt.Add(time.Second)
		},
		func(p *payments.ProviderOrder) { p.Total.AmountPaise++ },
		func(p *payments.ProviderOrder) { p.Binding = nil },
	} {
		candidate := p
		copy := identity
		candidate.CheckoutIdentity = &copy
		change(&candidate)
		if Matches(w, candidate) {
			t.Fatal("foreign or changed recovery identity accepted")
		}
	}
}
