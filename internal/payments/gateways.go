package payments

import (
	"context"
	"regexp"
	"strings"
	"time"
)

type GatewayBinding struct {
	Provider, APIVersion, Environment, MerchantContext string
}

type Customer struct {
	ID, Name, Email, Phone string
}

type CheckoutIdentity struct {
	LocalOrderID, QuoteID, CustomerID, CustomerPhone string
	ExpiresAt                                        time.Time
}

var gatewayMerchant = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
var customerPhone = regexp.MustCompile(`^[6-9][0-9]{9}$`)

func ValidCustomerPhone(phone string) bool { return customerPhone.MatchString(phone) }

func SameGateway(expected, actual *GatewayBinding) bool {
	if expected == nil || actual == nil {
		return expected == nil && actual == nil
	}
	return expected.Validate() == nil && *expected == *actual
}

func (b GatewayBinding) Validate() error {
	if b.Provider == "razorpay" {
		parts := strings.Split(b.MerchantContext, ":")
		if b.APIVersion == "v1" && (b.Environment == "test" || b.Environment == "live") && len(parts) == 2 && parts[1] == b.Environment && strings.HasPrefix(parts[0], "acc_") && gatewayMerchant.MatchString(parts[0]) {
			return nil
		}
	} else if b.Provider == "cashfree" {
		parts := strings.Split(b.MerchantContext, ":")
		_, err := time.Parse("2006-01-02", b.APIVersion)
		if err == nil && (b.Environment == "sandbox" || b.Environment == "production") && len(parts) == 4 && parts[0] == b.Provider && gatewayMerchant.MatchString(parts[1]) && parts[2] == b.Environment && parts[3] == b.APIVersion {
			return nil
		}
	}
	return ErrInvalidProviderConfig
}

func LegacyRazorpayBinding(merchant string) (GatewayBinding, error) {
	b := GatewayBinding{Provider: "razorpay", APIVersion: "v1", MerchantContext: merchant}
	parts := strings.Split(merchant, ":")
	if len(parts) == 2 {
		b.Environment = parts[1]
	}
	return b, b.Validate()
}

type GatewayEntry struct {
	Binding  GatewayBinding
	Provider Provider
}

type GatewayRegistry struct{ providers map[GatewayBinding]Provider }

func NewGatewayRegistry(entries ...GatewayEntry) (*GatewayRegistry, error) {
	r := &GatewayRegistry{providers: make(map[GatewayBinding]Provider, len(entries))}
	for _, entry := range entries {
		if entry.Binding.Validate() != nil || entry.Provider == nil || r.providers[entry.Binding] != nil {
			return nil, ErrInvalidProviderConfig
		}
		r.providers[entry.Binding] = entry.Provider
	}
	return r, nil
}

func (r *GatewayRegistry) Resolve(binding GatewayBinding) (Provider, error) {
	if binding.Validate() != nil || r == nil || r.providers[binding] == nil {
		return nil, ErrProviderDisabled
	}
	return r.providers[binding], nil
}

type OrderPaymentRefundReader interface {
	ListOrderPaymentRefunds(context.Context, string, string, PageQuery) (RefundPage, error)
}

type OrderPaymentStateReader interface {
	ListOrderPaymentStates(context.Context, string, PageQuery) (PaymentPage, error)
}

type CashfreeWebhookVerifier interface {
	VerifyCashfreeWebhook([]byte, string, string) (VerifiedWebhook, error)
}
