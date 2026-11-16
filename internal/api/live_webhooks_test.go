package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/go-chi/chi/v5"
)

type liveInboxFixture struct {
	calls int
	body  []byte
	event live.VerifiedWebhook
	err   error
	check func(context.Context)
}

func (f *liveInboxFixture) IngestLiveWebhook(ctx context.Context, raw []byte, event live.VerifiedWebhook) error {
	f.calls++
	f.body, f.event = bytes.Clone(raw), event
	if f.check != nil {
		f.check(ctx)
	}
	return f.err
}

func zoomWebhookRequest(t *testing.T, raw []byte) *http.Request {
	t.Helper()
	r := httptest.NewRequest("POST", "/webhooks/zoom", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("local-webhook-secret"))
	mac.Write(append([]byte("v0:"+timestamp+":"), raw...))
	r.Header.Set("X-Zm-Request-Timestamp", timestamp)
	r.Header.Set("X-Zm-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	return r
}

func zoomWebhookBody(event, payload string) []byte {
	return []byte(fmt.Sprintf(`{"event":%q,"event_ts":%d,"payload":%s}`, event, time.Now().Add(-time.Hour).UnixMilli(), payload))
}

func zoomWebhookHandler(t *testing.T, f *liveInboxFixture) (*LiveWebhookOptions, http.Handler) {
	t.Helper()
	v, err := live.NewWebhookVerifier("local-webhook-secret", "local-account")
	if err != nil {
		t.Fatal(err)
	}
	o := &LiveWebhookOptions{Enabled: true, Verifier: v, Repository: f}
	r := chi.NewRouter()
	r.Use(requestID)
	o.mount(r)
	return o, r
}

func TestLiveWebhookDurabilityBeforeEventAndChallengeAcknowledgement(t *testing.T) {
	for _, challenge := range []bool{false, true} {
		f := &liveInboxFixture{}
		_, h := zoomWebhookHandler(t, f)
		body := zoomWebhookBody("unknown.authenticated_event", `{"account_id":"local-account","object":{"download_token":"private-marker"}}`)
		if challenge {
			body = zoomWebhookBody("endpoint.url_validation", `{"plainToken":"local-challenge"}`)
		}
		w := httptest.NewRecorder()
		f.check = func(ctx context.Context) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > 2500*time.Millisecond || time.Until(deadline) <= 0 {
				t.Fatal("missing bounded intake deadline")
			}
			if w.Flushed || w.Body.Len() != 0 {
				t.Fatal("response preceded durable intake")
			}
		}
		h.ServeHTTP(w, zoomWebhookRequest(t, body))
		want := 204
		if challenge {
			want = 200
		}
		if w.Code != want || f.calls != 1 || !bytes.Equal(f.body, body) || f.event.Digest != sha256.Sum256(body) {
			t.Fatal("raw durable acknowledgement", w.Code, f.calls)
		}
		if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "private-marker") {
			t.Fatal("private response")
		}
		if challenge {
			var v live.URLValidation
			if json.Unmarshal(w.Body.Bytes(), &v) != nil || v.PlainToken != "local-challenge" || len(v.EncryptedToken) != 64 || strings.Contains(w.Body.String(), "request_id") {
				t.Fatal("provider challenge shape")
			}
		} else if w.Body.Len() != 0 {
			t.Fatal("event ACK has unexpected body")
		}
		f.err = errors.New("private database marker")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, zoomWebhookRequest(t, body))
		if w.Code != 503 || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "local-challenge") {
			t.Fatal("undurable response", w.Code)
		}
	}
}

func TestLiveWebhookRejectsUntrustedInputBeforeRepository(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		change func(*LiveWebhookOptions, *http.Request)
	}{
		{"disabled", 503, func(o *LiveWebhookOptions, _ *http.Request) { o.Enabled = false }},
		{"missing verifier", 503, func(o *LiveWebhookOptions, _ *http.Request) { o.Verifier = nil }},
		{"missing repository", 503, func(o *LiveWebhookOptions, _ *http.Request) { o.Repository = nil }},
		{"bad signature", 401, func(_ *LiveWebhookOptions, r *http.Request) {
			r.Header.Set("X-Zm-Signature", "v0="+strings.Repeat("0", 64))
		}},
		{"duplicate signature", 401, func(_ *LiveWebhookOptions, r *http.Request) {
			r.Header.Add("X-Zm-Signature", r.Header.Get("X-Zm-Signature"))
		}},
		{"duplicate timestamp", 401, func(_ *LiveWebhookOptions, r *http.Request) {
			r.Header.Add("X-Zm-Request-Timestamp", r.Header.Get("X-Zm-Request-Timestamp"))
		}},
		{"wrong content type", 415, func(_ *LiveWebhookOptions, r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{"oversize", 413, func(_ *LiveWebhookOptions, r *http.Request) { r.ContentLength = (1 << 20) + 1 }},
		{"canceled", 503, func(_ *LiveWebhookOptions, r *http.Request) {
			ctx, cancel := context.WithCancel(r.Context())
			cancel()
			*r = *r.WithContext(ctx)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &liveInboxFixture{}
			o, h := zoomWebhookHandler(t, f)
			r := zoomWebhookRequest(t, zoomWebhookBody("meeting.started", `{"account_id":"local-account","object":{}}`))
			tc.change(o, r)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || f.calls != 0 {
				t.Fatal("input reached repository", w.Code, f.calls)
			}
		})
	}
	for _, tc := range []struct {
		body   []byte
		status int
	}{
		{zoomWebhookBody("meeting.started", `{"account_id":"foreign-account","object":{}}`), 403},
		{[]byte(`{"event":"meeting.started","event":"meeting.ended"}`), 400},
		{[]byte(strings.Repeat("x", (1<<20)+1)), 413},
	} {
		f := &liveInboxFixture{}
		_, h := zoomWebhookHandler(t, f)
		w := httptest.NewRecorder()
		r := zoomWebhookRequest(t, tc.body)
		r.ContentLength = -1
		h.ServeHTTP(w, r)
		if w.Code != tc.status || f.calls != 0 {
			t.Fatal("invalid body reached repository", w.Code, f.calls)
		}
	}
}
