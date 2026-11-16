package identity

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCookieBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	for _, secure := range []bool{false, true} {
		config := CookieConfig{Secure: secure}
		session := Session{AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(3 * time.Minute)}
		cookie, err := config.Session("provider-jwt", session, now)
		if err != nil || cookie.Name != "lb_session" || cookie.Value != "provider-jwt" || cookie.Domain != "" || cookie.Path != "/" || !cookie.HttpOnly || cookie.Secure != secure || !cookie.Expires.Equal(now.Add(3*time.Minute)) {
			t.Fatal("unsafe persistent cookie")
		}
		want := http.SameSiteLaxMode
		if secure {
			want = http.SameSiteNoneMode
		}
		if cookie.SameSite != want {
			t.Fatal("incorrect SameSite")
		}
		transaction := config.Transaction(LoginStart{BrowserToken: "browser", ExpiresAt: now.Add(10 * time.Minute)})
		if transaction.Name != "lb_login" || transaction.SameSite != http.SameSiteLaxMode || !transaction.HttpOnly || transaction.Domain != "" || transaction.Secure != secure {
			t.Fatal("unsafe handshake cookie")
		}
		for _, cleared := range []*http.Cookie{config.ClearSession(), config.ClearTransaction()} {
			if cleared.MaxAge != -1 || cleared.Path != "/" || cleared.Domain != "" || !cleared.HttpOnly {
				t.Fatal("cookie deletion does not match original")
			}
		}
		if _, err := config.Session("token", Session{AccessExpiresAt: now, AbsoluteExpiresAt: now.Add(time.Hour)}, now); err == nil {
			t.Fatal("expired cookie minted")
		}
	}
}

func TestCredentialSelection(t *testing.T) {
	for _, tt := range []struct {
		name, cookie, bearer string
		valid                bool
		want                 string
	}{
		{"cookie", "token", "", true, "token"}, {"bearer", "", "Bearer token", true, "token"}, {"same", "token", "Bearer token", true, "token"}, {"different", "token", "Bearer other", false, ""}, {"empty", "", "", false, ""}, {"malformed", "token", "Basic token", false, ""}, {"extra", "", "Bearer token more", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "https://app.example/me", nil)
			if tt.cookie != "" {
				r.AddCookie(&http.Cookie{Name: "lb_session", Value: tt.cookie})
			}
			if tt.bearer != "" {
				r.Header.Set("Authorization", tt.bearer)
			}
			raw, present, err := Credentials(r)
			if (err == nil) != tt.valid || raw != tt.want || present != (tt.cookie != "") {
				t.Fatalf("selection mismatch: err=%v present=%v", err, present)
			}
		})
	}
	for _, header := range []string{"Cookie", "Authorization"} {
		r := httptest.NewRequest(http.MethodGet, "https://app.example/me", nil)
		if header == "Cookie" {
			r.Header.Add(header, "lb_session=token; lb_session=token")
		} else {
			r.Header.Add(header, "Bearer token")
			r.Header.Add(header, "Bearer token")
		}
		if _, _, err := Credentials(r); err == nil {
			t.Fatal("duplicate credentials accepted")
		}
	}
}

func TestOversizedSessionCookieIsRejected(t *testing.T) {
	now := time.Now()
	cookie, err := (CookieConfig{Secure: true}).Session(strings.Repeat("x", 4096), Session{AccessExpiresAt: now.Add(time.Minute), AbsoluteExpiresAt: now.Add(time.Hour)}, now)
	if err == nil || cookie != nil {
		t.Fatal("oversized persistent cookie emitted")
	}
}

func TestRefreshCipherAuthenticatesSessionGeneration(t *testing.T) {
	if _, err := NewTokenCipher(make([]byte, 16)); err == nil {
		t.Fatal("non-256-bit key accepted")
	}
	c, err := NewTokenCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Seal("refresh-secret", "session:1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Seal("refresh-secret", "session:1")
	if err != nil {
		t.Fatal(err)
	}
	if string(first) == string(second) {
		t.Fatal("nonce reused")
	}
	value, err := c.Open(first, "session:1")
	if err != nil || value != "refresh-secret" {
		t.Fatal("credential roundtrip")
	}
	if _, err := c.Open(first, "session:2"); err == nil {
		t.Fatal("cross-generation credential accepted")
	}
	first[len(first)-1] ^= 1
	if _, err := c.Open(first, "session:1"); err == nil {
		t.Fatal("modified ciphertext accepted")
	}
}
