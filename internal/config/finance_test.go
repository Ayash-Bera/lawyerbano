package config

import (
	"strings"
	"testing"
)

func TestFinanceReleaseDependencies(t *testing.T) {
	v := map[string]string{}
	get := func(k string) string { return v[k] }
	c, err := parseFinance(get, Payments{})
	if err != nil || c.Refunds || c.Reports || c.Assets {
		t.Fatal(c, err)
	}
	for _, key := range []string{"FINANCE_REFUNDS_RELEASE_APPROVED", "FINANCE_REPORTS_RELEASE_APPROVED", "FINANCE_ASSETS_RELEASE_APPROVED"} {
		v[key] = "true"
		if _, err := parseFinance(get, Payments{}); err == nil {
			t.Fatal("release without payments", key)
		}
		v[key] = "invalid"
		if _, err := parseFinance(get, Payments{Configured: true, Enabled: true}); err == nil {
			t.Fatal("invalid flag", key)
		}
		delete(v, key)
	}
	v["FINANCE_REFUNDS_RELEASE_APPROVED"], v["FINANCE_REPORTS_RELEASE_APPROVED"] = "true", "true"
	c, err = parseFinance(get, Payments{Configured: true, Enabled: true})
	if err != nil || !c.Refunds || !c.Reports || c.Assets {
		t.Fatal(c, err)
	}
	v["FINANCE_ASSETS_RELEASE_APPROVED"] = "true"
	if _, err = parseFinance(get, Payments{Configured: true, Enabled: true}); err == nil {
		t.Fatal("assets without storage/runtime")
	}
	for k, value := range map[string]string{"FINANCE_R2_ACCOUNT_ID": strings.Repeat("a", 32), "FINANCE_R2_ACCESS_KEY_ID": "local-key", "FINANCE_R2_SECRET_ACCESS_KEY": "private-marker", "FINANCE_R2_BUCKET": "private-artifacts", "FINANCE_RENDER_RUNTIME": "/usr/bin/docker", "FINANCE_RENDER_SOCKET": "/var/run/docker.sock", "FINANCE_RENDER_IMAGE": "sha256:" + strings.Repeat("b", 64), "FINANCE_RENDER_MANIFEST_SHA256": strings.Repeat("c", 64), "FINANCE_RENDER_SESSION_ID": "local-test"} {
		v[k] = value
	}
	c, err = parseFinance(get, Payments{Configured: true, Enabled: true})
	if err != nil || !c.Assets || c.Renderer.SocketPath != "/var/run/docker.sock" {
		t.Fatal(c.Assets, err)
	}
	for _, key := range []string{"FINANCE_R2_BUCKET", "FINANCE_RENDER_SOCKET", "FINANCE_RENDER_IMAGE", "FINANCE_RENDER_MANIFEST_SHA256"} {
		old := v[key]
		v[key] = "!bad"
		if _, err := parseFinance(get, Payments{Configured: true, Enabled: true}); err == nil || strings.Contains(err.Error(), "private-marker") {
			t.Fatal("unsafe config", key, err)
		}
		v[key] = old
	}
}

func TestFinanceCashfreeRefundRelease(t *testing.T) {
	values := map[string]string{"FINANCE_REFUNDS_RELEASE_APPROVED": "true"}
	get := func(k string) string { return values[k] }
	for _, c := range []Cashfree{{}, {Configured: true}, {Enabled: true}} {
		if _, err := parseFinance(get, Payments{}, c); err == nil {
			t.Fatal("incomplete Cashfree release")
		}
	}
	c, err := parseFinance(get, Payments{}, Cashfree{Configured: true, Enabled: true})
	if err != nil || !c.Refunds || c.Reports || c.Assets {
		t.Fatal(c, err)
	}
	values["FINANCE_REPORTS_RELEASE_APPROVED"] = "true"
	if _, err = parseFinance(get, Payments{}, Cashfree{Configured: true, Enabled: true}); err == nil {
		t.Fatal("Razorpay report enabled by Cashfree")
	}
}
