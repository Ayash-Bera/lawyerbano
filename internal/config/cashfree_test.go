package config

import (
	"strings"
	"testing"
)

func TestCashfreeConfiguration(t *testing.T) {
	getEmpty := func(string) string { return "" }
	if c, err := parseCashfree(getEmpty, Identity{}); err != nil || c.Enabled || c.Configured {
		t.Fatal("default gate", err)
	}
	values := map[string]string{"CASHFREE_CLIENT_ID": "local-client", "CASHFREE_CLIENT_SECRET": "local-secret-only", "CASHFREE_MERCHANT_ID": "fixture", "CASHFREE_ENVIRONMENT": "sandbox", "CASHFREE_API_VERSION": "2026-01-01", "CASHFREE_RETURN_URL": "https://fixture.example/assessments/checkout/{local_order_id}", "CASHFREE_MAX_ORDER_PAISE": "150000", "CASHFREE_RELEASE_APPROVED": "false"}
	identity := Identity{Enabled: true, FrontendOrigin: "https://fixture.example"}
	get := func(key string) string { return values[key] }
	c, err := parseCashfree(get, identity)
	if err != nil || !c.Configured || c.Enabled || c.Provider.Enabled || c.MaximumPaise != 150000 || c.Binding().Validate() != nil {
		t.Fatal("valid unreleased configuration", err)
	}
	for key, old := range values {
		values[key] = "invalid"
		if key == "CASHFREE_CLIENT_ID" || key == "CASHFREE_CLIENT_SECRET" || key == "CASHFREE_MERCHANT_ID" {
			values[key] = ""
		}
		_, err = parseCashfree(get, identity)
		if err == nil || strings.Contains(err.Error(), "local-secret-only") {
			t.Fatal("partial configuration or secret disclosure", key, err)
		}
		values[key] = old
	}
	values["CASHFREE_RELEASE_APPROVED"] = "true"
	if _, err = parseCashfree(get, Identity{}); err == nil {
		t.Fatal("identity gate bypassed")
	}
	c, err = parseCashfree(get, identity)
	if err != nil || !c.Enabled || !c.Provider.Enabled {
		t.Fatal("release", err)
	}
	if rp, err := parsePayments(get, identity); err != nil || rp.Configured || rp.Enabled {
		t.Fatal("cashfree enabled course checkout", err)
	}
	values["CASHFREE_RETURN_URL"] = "https://other.example/assessments/checkout/{local_order_id}"
	if _, err = parseCashfree(get, identity); err == nil {
		t.Fatal("foreign return origin")
	}
}
