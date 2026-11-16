package config

import (
	"strings"
	"testing"
)

func TestPaymentConfigurationClosedByDefault(t *testing.T) {
	c, err := parsePayments(func(string) string { return "" }, Identity{})
	if err != nil || c.Configured || c.Enabled {
		t.Fatal("unconfigured payment activation", err)
	}
}
func TestPaymentConfigurationRequiresExplicitMerchantBounds(t *testing.T) {
	base := map[string]string{"RAZORPAY_KEY_ID": "rzp_test_local", "RAZORPAY_KEY_SECRET": "local-secret-value", "RAZORPAY_ACCOUNT_ID": "acc_local", "RAZORPAY_MODE": "test", "RAZORPAY_WEBHOOK_SECRETS": "local-current-secret,local-previous-secret", "RAZORPAY_MAX_ORDER_PAISE": "1000000", "PAYMENTS_RELEASE_APPROVED": "false"}
	get := func(k string) string { return base[k] }
	c, err := parsePayments(get, Identity{Enabled: true})
	if err != nil || !c.Configured || c.Enabled || c.MaximumPaise != 1000000 {
		t.Fatal("valid disabled config", err)
	}
	for _, key := range []string{"RAZORPAY_KEY_ID", "RAZORPAY_KEY_SECRET", "RAZORPAY_ACCOUNT_ID", "RAZORPAY_MODE", "RAZORPAY_WEBHOOK_SECRETS", "RAZORPAY_MAX_ORDER_PAISE"} {
		old := base[key]
		delete(base, key)
		if _, err = parsePayments(get, Identity{Enabled: true}); err == nil || strings.Contains(err.Error(), "local-secret-value") {
			t.Fatal("partial or secret-bearing error", key, err)
		}
		base[key] = old
	}
	base["RAZORPAY_MAX_ORDER_PAISE"] = "99"
	if _, err = parsePayments(get, Identity{Enabled: true}); err == nil {
		t.Fatal("provider minimum ignored")
	}
	base["RAZORPAY_MAX_ORDER_PAISE"] = "1000000"
	base["PAYMENTS_RELEASE_APPROVED"] = "true"
	if _, err = parsePayments(get, Identity{}); err == nil {
		t.Fatal("payment enabled without managed identity")
	}
	c, err = parsePayments(get, Identity{Enabled: true})
	if err != nil || !c.Enabled {
		t.Fatal("explicit compatible config rejected", err)
	}
}
