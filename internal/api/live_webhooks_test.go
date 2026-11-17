package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/go-chi/chi/v5"
)

type liveHTTPInbox struct{ calls atomic.Int64 }

func (f *liveHTTPInbox) IngestLiveWebhook(context.Context, []byte, live.VerifiedWebhook) error {
	f.calls.Add(1)
	return nil
}

func TestLiveWebhookSlowRejectedHTTPBodyIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name, headers string
		status        int
		disabled      bool
	}{
		{"media", "Content-Type: text/plain\r\n", 415, false},
		{"missing signature", "Content-Type: application/json\r\n", 401, false},
		{"duplicate signature", "Content-Type: application/json\r\nX-Zm-Request-Timestamp: 1\r\nX-Zm-Signature: one\r\nX-Zm-Signature: two\r\n", 401, false},
		{"disabled", "Content-Type: application/json\r\n", 503, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, h := zoomWebhookHandler(t, &liveInboxFixture{})
			f := &liveHTTPInbox{}
			o.Repository = f
			o.Enabled = !tc.disabled
			server := httptest.NewUnstartedServer(h)
			server.Config.ReadTimeout = 10 * time.Second
			server.Start()
			defer server.Close()
			conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err = conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			_, err = fmt.Fprintf(conn, "POST /webhooks/zoom HTTP/1.1\r\nHost: local.invalid\r\nContent-Length: 100\r\n%s\r\nx", tc.headers)
			if err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(conn).ReadString('\n')
			elapsed := time.Since(started)
			var timeout net.Error
			if elapsed >= 3*time.Second || errors.As(err, &timeout) && timeout.Timeout() {
				t.Fatalf("unread body retained request for %s: %v", elapsed, err)
			}
			if err == nil && !strings.HasPrefix(line, fmt.Sprintf("HTTP/1.1 %d ", tc.status)) {
				t.Fatalf("wrong rejection: %q", line)
			}
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				t.Fatalf("unexpected socket result: %v", err)
			}
			if f.calls.Load() != 0 {
				t.Fatal("rejected body reached repository")
			}
		})
	}
}

func TestLiveWebhookHTTPKeepAliveEventAndChallenge(t *testing.T) {
	o, h := zoomWebhookHandler(t, &liveInboxFixture{})
	f := &liveHTTPInbox{}
	o.Repository = f
	server := httptest.NewUnstartedServer(h)
	server.Config.ReadTimeout = 10 * time.Second
	server.Config.WriteTimeout = 10 * time.Second
	server.Start()
	defer server.Close()
	conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for i := range 2 {
		body := zoomWebhookBody("meeting.started", `{"account_id":"local-account","object":{}}`)
		want := 204
		if i == 1 {
			time.Sleep(2700 * time.Millisecond)
			body = zoomWebhookBody("endpoint.url_validation", `{"plainToken":"local-challenge"}`)
			want = 200
		}
		request := zoomWebhookRequest(t, body)
		if err = conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if err = request.Write(conn); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(reader, request)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != want || f.calls.Load() != int64(i+1) {
			t.Fatalf("valid request %d: %d %v", i, response.StatusCode, err)
		}
		if i == 0 && len(raw) != 0 {
			t.Fatal("normal ACK body")
		}
		if i == 1 {
			var challenge live.URLValidation
			if json.Unmarshal(raw, &challenge) != nil || challenge.PlainToken != "local-challenge" || len(challenge.EncryptedToken) != 64 {
				t.Fatal("challenge response")
			}
		}
	}
}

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
