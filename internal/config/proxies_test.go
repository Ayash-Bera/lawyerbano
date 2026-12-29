package config

import (
	"strings"
	"testing"
)

func TestCallbackTrustedProxiesConfig(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        int
		invalid     bool
	}{
		{"empty", "", 0, false},
		{"whitespace", "  ", 0, false},
		{"addresses and networks", "10.0.0.0/8, 192.0.2.4, 2001:db8::/32, ::ffff:192.0.2.5", 4, false},
		{"blanket ipv4", "0.0.0.0/0", 0, true},
		{"blanket ipv6", "::/0", 0, true},
		{"mapped network", "::ffff:0:0/96", 0, true},
		{"unspecified", "0.0.0.0", 0, true},
		{"multicast", "ff00::/8", 0, true},
		{"hostname", "private-proxy.invalid", 0, true},
		{"empty item", "10.0.0.1,", 0, true},
		{"port", "10.0.0.1:443", 0, true},
		{"zone", "fe80::1%eth0", 0, true},
		{"invalid prefix", "10.0.0.1/33", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := values()
			m["CALLBACK_TRUSTED_PROXIES"] = tc.value
			c, err := Parse(func(key string) string { return m[key] })
			if (err != nil) != tc.invalid || len(c.CallbackTrustedProxies) != tc.want {
				t.Fatalf("invalid=%v prefixes=%d", err != nil, len(c.CallbackTrustedProxies))
			}
			if err != nil && !strings.HasPrefix(err.Error(), "CALLBACK_TRUSTED_PROXIES requires") {
				t.Fatal("unexpected configuration refusal")
			}
		})
	}
}
