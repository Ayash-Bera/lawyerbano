package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestCallbackProxyTrustBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, peer, header, want string
		trusted, absent          bool
	}{
		{"empty config", "192.0.2.24:1234", "198.51.100.99", "192.0.2.24", false, false},
		{"empty config ignores garbage", "192.0.2.24:1234", "garbage", "192.0.2.24", false, false},
		{"untrusted spoof", "192.0.2.24:1234", "198.51.100.99,10.0.0.1", "192.0.2.24", true, false},
		{"trusted peer", "10.0.0.1:443", "198.51.100.99", "198.51.100.99", true, false},
		{"trusted chain", "10.0.0.1:443", "192.0.2.1,198.51.100.99,10.1.0.1", "198.51.100.99", true, false},
		{"ipv6", "[2001:db8::1]:443", "2001:db8:1::5", "2001:db8:1::5", true, false},
		{"mapped ipv4 peer", "[::ffff:10.0.0.1]:443", "::ffff:198.51.100.99", "198.51.100.99", true, false},
		{"header absent", "10.0.0.1:443", "", "10.0.0.1", true, true},
		{"header empty", "10.0.0.1:443", "", "", true, false},
		{"garbage prefix", "10.0.0.1:443", "garbage,198.51.100.99", "", true, false},
		{"garbage suffix", "10.0.0.1:443", "198.51.100.99,garbage", "", true, false},
		{"port in header", "10.0.0.1:443", "198.51.100.99:80", "", true, false},
		{"zone in header", "10.0.0.1:443", "fe80::1%eth0", "", true, false},
		{"unspecified", "10.0.0.1:443", "0.0.0.0", "", true, false},
		{"multicast", "10.0.0.1:443", "ff02::1", "", true, false},
		{"all trusted", "10.0.0.1:443", "10.2.0.1,10.1.0.1", "", true, false},
		{"too many hops", "10.0.0.1:443", strings.Repeat("198.51.100.99,", 32) + "10.1.0.1", "", true, false},
		{"oversized header", "10.0.0.1:443", strings.Repeat(" ", 4096) + "198.51.100.99", "", true, false},
		{"bad peer", "invalid", "198.51.100.99", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &publicCallbackFixture{}
			o := Options{Leads: repo, Origins: []string{"https://public.example.test"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			if tc.trusted {
				o.CallbackTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("2001:db8::/64")}
			}
			r := callbackRequest(http.MethodPost, o.Origins[0])
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-For", tc.header)
			if tc.absent {
				r.Header.Del("X-Forwarded-For")
			}
			w := httptest.NewRecorder()
			New(o).ServeHTTP(w, r)
			if tc.want == "" {
				if w.Code != 503 || repo.calls != 0 {
					t.Fatal("invalid origin reached callback store")
				}
			} else if w.Code != 201 || repo.calls != 1 || repo.ip != tc.want {
				t.Fatalf("status=%d calls=%d ip=%s", w.Code, repo.calls, repo.ip)
			}
		})
	}
}

func TestCallbackForwardedHeaderLines(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.RemoteAddr = "10.0.0.1:443"
	r.Header.Add("X-Forwarded-For", "192.0.2.1,198.51.100.99")
	r.Header.Add("X-Forwarded-For", "10.1.0.1")
	ip, err := callbackClientIP(r, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	if err != nil || ip != "198.51.100.99" {
		t.Fatal("header lines lost chain order")
	}
}

func TestCertificateCommandPreflight(t *testing.T) {
	const origin = "https://app.example.test"
	r := httptest.NewRequest(http.MethodOptions, "/v1/batches/batch/certificates/finalizations", nil)
	r.Header.Set("Origin", origin)
	r.Header.Set("Access-Control-Request-Method", "POST")
	r.Header.Set("Access-Control-Request-Headers", "content-type,idempotency-key,x-csrf-token,x-command-generation")
	w := httptest.NewRecorder()
	New(Options{Origins: []string{origin}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != origin || !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "X-Command-Generation") {
		t.Fatal("counted certificate preflight denied")
	}
}
