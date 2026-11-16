package config

import (
	"errors"
	"strconv"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type Payments struct {
	Configured, Enabled bool
	Provider            payments.RazorpayConfig
	MaximumPaise        int64
}

func parsePayments(get func(string) string, identity Identity) (Payments, error) {
	c := Payments{Provider: payments.RazorpayConfig{KeyID: get("RAZORPAY_KEY_ID"), KeySecret: get("RAZORPAY_KEY_SECRET"), MerchantAccountID: get("RAZORPAY_ACCOUNT_ID"), Mode: get("RAZORPAY_MODE")}}
	secrets, maximum, approved := get("RAZORPAY_WEBHOOK_SECRETS"), get("RAZORPAY_MAX_ORDER_PAISE"), get("PAYMENTS_RELEASE_APPROVED")
	values := []string{c.Provider.KeyID, c.Provider.KeySecret, c.Provider.MerchantAccountID, c.Provider.Mode, secrets, maximum}
	any := false
	for _, v := range values {
		any = any || v != ""
	}
	if !any && (approved == "" || approved == "false") {
		return c, nil
	}
	invalid := errors.New("payments require complete valid merchant, bounds, managed identity and release settings")
	for _, v := range values {
		if v == "" {
			return Payments{}, invalid
		}
	}
	if !identity.Enabled || (approved != "" && approved != "true" && approved != "false") {
		return Payments{}, invalid
	}
	var err error
	c.MaximumPaise, err = strconv.ParseInt(maximum, 10, 64)
	if err != nil || c.MaximumPaise < 100 || c.MaximumPaise > 9000000000000000 {
		return Payments{}, invalid
	}
	c.Provider.WebhookSecrets = strings.Split(secrets, ",")
	c.Provider.Enabled = true
	if _, err = payments.NewRazorpay(c.Provider, nil); err != nil {
		return Payments{}, invalid
	}
	c.Configured = true
	c.Enabled = approved == "true"
	c.Provider.Enabled = c.Enabled
	return c, nil
}
