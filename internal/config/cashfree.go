package config

import (
	"errors"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type Cashfree struct {
	Configured, Enabled bool
	Provider            payments.CashfreeConfig
	MaximumPaise        int64
}

func parseCashfree(get func(string) string, identity Identity) (Cashfree, error) {
	c := Cashfree{Provider: payments.CashfreeConfig{ClientID: get("CASHFREE_CLIENT_ID"), ClientSecret: get("CASHFREE_CLIENT_SECRET"), MerchantAccountID: get("CASHFREE_MERCHANT_ID"), Environment: get("CASHFREE_ENVIRONMENT"), APIVersion: get("CASHFREE_API_VERSION"), ReturnURL: get("CASHFREE_RETURN_URL")}}
	maximum, approved := get("CASHFREE_MAX_ORDER_PAISE"), get("CASHFREE_RELEASE_APPROVED")
	values := []string{c.Provider.ClientID, c.Provider.ClientSecret, c.Provider.MerchantAccountID, c.Provider.Environment, c.Provider.APIVersion, c.Provider.ReturnURL, maximum}
	any := false
	for _, value := range values {
		any = any || value != ""
	}
	if !any && (approved == "" || approved == "false") {
		return c, nil
	}
	invalid := errors.New("cashfree requires complete valid merchant, bounds, managed identity, return URL and release settings")
	for _, value := range values {
		if value == "" {
			return Cashfree{}, invalid
		}
	}
	if !identity.Enabled || (approved != "" && approved != "true" && approved != "false") {
		return Cashfree{}, invalid
	}
	if c.Provider.ReturnURL != identity.FrontendOrigin+"/assessments/checkout/{local_order_id}" {
		return Cashfree{}, invalid
	}
	var err error
	c.MaximumPaise, err = strconv.ParseInt(maximum, 10, 64)
	if err != nil || c.MaximumPaise < 100 || c.MaximumPaise > 9000000000000000 {
		return Cashfree{}, invalid
	}
	c.Provider.Enabled = true
	if _, err = payments.NewCashfree(c.Provider, nil); err != nil {
		return Cashfree{}, invalid
	}
	c.Configured, c.Enabled = true, approved == "true"
	c.Provider.Enabled = c.Enabled
	return c, nil
}

func (c Cashfree) Binding() payments.GatewayBinding {
	return payments.GatewayBinding{Provider: "cashfree", APIVersion: c.Provider.APIVersion, Environment: c.Provider.Environment, MerchantContext: "cashfree:" + c.Provider.MerchantAccountID + ":" + c.Provider.Environment + ":" + c.Provider.APIVersion}
}
