package passwordchange

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestActualActionSignerToReceiver(t *testing.T) {
	input := map[string]any{
		"tenant": map[string]string{"id": "tenant-test"}, "connection": map[string]string{"id": "con_test", "strategy": "auth0"},
		"user":    map[string]string{"user_id": "auth0|user-test", "last_password_reset": "2026-11-22T11:59:00.000Z"},
		"secrets": map[string]string{"PASSWORD_EVENT_ENDPOINT": "https://api.example/auth/events/password-changed", "PASSWORD_EVENT_TENANT": "tenant-test", "PASSWORD_EVENT_ISSUER": "https://identity.example/", "PASSWORD_EVENT_CONNECTION_ID": "con_test", "PASSWORD_EVENT_KEY_ID": "k1", "PASSWORD_EVENT_KEY_HEX": hex.EncodeToString(testKey)},
	}
	raw, _ := json.Marshal(input)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../actions/password-changed/signer-fixture.cjs")
	cmd.Stdin = strings.NewReader(string(raw))
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var signed struct {
		URL     string            `json:"url"`
		Body    string            `json:"body"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(output, &signed); err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := receiver(t, sinkFunc(func(ctx context.Context, e Accepted) (Outcome, error) {
		calls++
		if !e.Valid() || e.Command().ResetAt != "2026-11-22T11:59:00.000Z" {
			t.Fatal("lost original epoch")
		}
		return Confirmed, nil
	}))
	h.(*receiverHandler).now = time.Now
	for _, body := range []string{signed.Body, strings.Replace(signed.Body, "user-test", "other", 1)} {
		r := httptest.NewRequest("POST", signed.URL, strings.NewReader(body))
		for k, v := range signed.Headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if body == signed.Body && w.Code != 204 || body != signed.Body && w.Code != 401 {
			t.Fatalf("status%d", w.Code)
		}
	}
	if calls != 1 {
		t.Fatalf("effects%d", calls)
	}
}

type sinkFunc func(context.Context, Accepted) (Outcome, error)

func (f sinkFunc) ApplyPasswordChanged(ctx context.Context, e Accepted) (Outcome, error) {
	return f(ctx, e)
}

var testKey = []byte("01234567890123456789012345678901")
var testNow = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func bodyAt(reset string) string {
	b, _ := json.Marshal(map[string]string{"version": "password-changed.v1", "kind": "password_changed", "tenant": "tenant-test", "issuer": "https://identity.example/", "connection_id": "con_test", "strategy": "auth0", "subject": "auth0|user-test", "reset_at": reset, "deployment": "password-changed-1"})
	return string(b)
}
func request(body string, timestamp int64, keyID string, key []byte) *http.Request {
	r := httptest.NewRequest("POST", "https://api.example/auth/events/password-changed", strings.NewReader(body))
	ts := strconv.FormatInt(timestamp, 10)
	sum := sha256.Sum256([]byte(body))
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "lawyerbano.password-changed.hmac.v1\nPOST\n/auth/events/password-changed\npassword-changed.v1\n%s\n%x\n", ts, sum)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-LB-Password-Key-ID", keyID)
	r.Header.Set("X-LB-Password-Timestamp", ts)
	r.Header.Set("X-LB-Password-Signature", hex.EncodeToString(mac.Sum(nil)))
	return r
}
func receiver(t *testing.T, sink Sink) http.Handler {
	t.Helper()
	h, err := NewReceiver(ReceiverOptions{Tenant: "tenant-test", Issuer: "https://identity.example/", ConnectionID: "con_test", Deployment: "password-changed-1", Keys: map[string][]byte{"k1": testKey, "k2": []byte("12345678901234567890123456789012")}, Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	h.(*receiverHandler).now = func() time.Time { return testNow }
	return h
}
func TestAuthenticatedContract(t *testing.T) {
	var commands []Command
	h := receiver(t, sinkFunc(func(ctx context.Context, e Accepted) (Outcome, error) {
		if !e.Valid() {
			t.Fatal("invalid accepted capability")
		}
		commands = append(commands, e.Command())
		return Confirmed, nil
	}))
	for _, key := range []string{"k1", "k1", "k2"} {
		secret := testKey
		if key == "k2" {
			secret = []byte("12345678901234567890123456789012")
		}
		r := request(bodyAt("2026-11-22T11:59:00.000Z"), testNow.Unix()-int64(len(commands)), key, secret)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 204 || w.Body.Len() != 0 {
			t.Fatalf("status %d body %q", w.Code, w.Body.String())
		}
	}
	if commands[0] != commands[1] || commands[0] != commands[2] {
		t.Fatal("transport replay changed semantic command")
	}
	if len(commands[0].SemanticSHA256) != 64 || len(commands[0].OperationID) != 36 {
		t.Fatal("missing durable identity")
	}
	if (Accepted{}).Valid() {
		t.Fatal("zero accepted capability")
	}
}
func TestRefusalBeforeEffects(t *testing.T) {
	valid := bodyAt("2026-11-22T11:59:00.000Z")
	cases := []struct {
		name   string
		body   string
		mutate func(*http.Request)
	}{
		{"unknown field", strings.TrimSuffix(valid, "}") + `,"email":"private@example.test"}`, nil},
		{"duplicate", strings.TrimSuffix(valid, "}") + `,"subject":"auth0|user-test"}`, nil},
		{"escaped duplicate", strings.TrimSuffix(valid, "}") + `,"subj\u0065ct":"auth0|user-test"}`, nil},
		{"trailing", valid + ` {}`, nil}, {"array", `[]`, nil}, {"null", `null`, nil},
		{"malformed", `{"version":`, nil}, {"utf8", valid + string([]byte{0xff}), nil},
		{"surrogate", strings.Replace(valid, "user-test", `\ud800`, 1), nil},
		{"missing epoch", strings.Replace(valid, `"reset_at":"2026-11-22T11:59:00.000Z",`, "", 1), nil},
		{"empty epoch", bodyAt(""), nil}, {"future epoch", bodyAt("2026-11-22T12:00:00.001Z"), nil},
		{"precision loss", bodyAt("2026-11-22T11:59:00.0001Z"), nil}, {"offset epoch", bodyAt("2026-11-22T11:59:00.000+00:00"), nil},
		{"foreign tenant", strings.Replace(valid, "tenant-test", "other", 1), nil},
		{"foreign issuer", strings.Replace(valid, "identity.example", "evil.example", 1), nil},
		{"foreign connection", strings.Replace(valid, "con_test", "con_other", 1), nil},
		{"foreign strategy", strings.Replace(valid, `"strategy":"auth0"`, `"strategy":"google-oauth2"`, 1), nil},
		{"foreign subject", strings.Replace(valid, "auth0|user-test", "google-oauth2|user-test", 1), nil},
		{"foreign version", strings.Replace(valid, "password-changed.v1", "password-changed.v2", 1), nil},
		{"foreign deployment", strings.Replace(valid, "password-changed-1", "password-changed-2", 1), nil},
		{"oversize", valid + strings.Repeat(" ", 4096), nil},
		{"length", strings.Replace(valid, "user-test", strings.Repeat("x", 256), 1), nil},
		{"wrong method", valid, func(r *http.Request) { r.Method = "GET" }},
		{"wrong path", valid, func(r *http.Request) { r.URL.Path += "/" }},
		{"encoded path", valid, func(r *http.Request) { r.URL.RawPath = "/auth/events/%70assword-changed" }},
		{"query", valid, func(r *http.Request) { r.URL.RawQuery = "token=x" }},
		{"empty query", valid, func(r *http.Request) { r.URL.ForceQuery = true }},
		{"cookie", valid, func(r *http.Request) { r.Header.Set("Cookie", "lb_access=browser") }},
		{"browser bearer", valid, func(r *http.Request) { r.Header.Set("Authorization", "Bearer browser") }},
		{"encoding", valid, func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }},
		{"media type", valid, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{"duplicate key", valid, func(r *http.Request) { r.Header.Add("X-LB-Password-Key-ID", "k1") }},
		{"duplicate time", valid, func(r *http.Request) { r.Header.Add("X-LB-Password-Timestamp", strconv.FormatInt(testNow.Unix(), 10)) }},
		{"duplicate signature", valid, func(r *http.Request) {
			r.Header.Add("X-LB-Password-Signature", r.Header.Get("X-LB-Password-Signature"))
		}},
		{"unknown key", valid, func(r *http.Request) { r.Header.Set("X-LB-Password-Key-ID", "unknown") }},
		{"bad signature", valid, func(r *http.Request) { r.Header.Set("X-LB-Password-Signature", strings.Repeat("0", 64)) }},
		{"noncanonical timestamp", valid, func(r *http.Request) {
			r.Header.Set("X-LB-Password-Timestamp", "0"+r.Header.Get("X-LB-Password-Timestamp"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			h := receiver(t, sinkFunc(func(context.Context, Accepted) (Outcome, error) { calls++; return Confirmed, nil }))
			r := request(tc.body, testNow.Unix(), "k1", testKey)
			if tc.mutate != nil {
				tc.mutate(r)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code < 400 || calls != 0 {
				t.Fatalf("status=%d effects=%d", w.Code, calls)
			}
		})
	}
}
func TestDeliveryWindow(t *testing.T) {
	for _, tc := range []struct {
		seconds int64
		want    int
	}{{-301, 401}, {-300, 204}, {0, 204}, {30, 204}, {31, 401}} {
		h := receiver(t, sinkFunc(func(context.Context, Accepted) (Outcome, error) { return Confirmed, nil }))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, request(bodyAt("2026-11-22T11:59:00.000Z"), testNow.Unix()+tc.seconds, "k1", testKey))
		if w.Code != tc.want {
			t.Fatalf("offset%d status%d", tc.seconds, w.Code)
		}
	}
}
func TestOutcomeAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		out    Outcome
		err    error
		cancel bool
		want   int
	}{{"confirmed", Confirmed, nil, false, 204}, {"pending", Pending, nil, false, 202}, {"unknown", 0, nil, false, 503}, {"error", Confirmed, errors.New("private backend detail"), false, 503}, {"cancel", Confirmed, nil, true, 503}} {
		t.Run(tc.name, func(t *testing.T) {
			h := receiver(t, sinkFunc(func(ctx context.Context, e Accepted) (Outcome, error) { return tc.out, tc.err }))
			r := request(bodyAt("2026-11-22T11:59:00.000Z"), testNow.Unix(), "k1", testKey)
			if tc.cancel {
				ctx, cancel := context.WithCancel(r.Context())
				cancel()
				r = r.WithContext(ctx)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("status%d body%q", w.Code, w.Body.String())
			}
		})
	}
}

func TestAcceptedCurrentAfterWait(t *testing.T) {
	now := testNow
	h := receiver(t, sinkFunc(func(ctx context.Context, e Accepted) (Outcome, error) {
		if !e.Current(now) {
			t.Fatal("fresh event refused")
		}
		now = now.Add(DeliveryWindow + time.Second)
		if e.Current(now) {
			t.Fatal("expired event still current")
		}
		return Confirmed, nil
	}))
	h.(*receiverHandler).now = func() time.Time { return now }
	w := httptest.NewRecorder()
	h.ServeHTTP(w, request(bodyAt("2026-11-22T11:59:00.000Z"), testNow.Unix(), "k1", testKey))
	if w.Code != 503 {
		t.Fatalf("expired acknowledgement%d", w.Code)
	}
	if (Accepted{}).Current(testNow) {
		t.Fatal("zero capability current")
	}
}

func TestReceiverConfigurationAndKeyIsolation(t *testing.T) {
	sink := sinkFunc(func(context.Context, Accepted) (Outcome, error) { return Confirmed, nil })
	valid := func() ReceiverOptions {
		return ReceiverOptions{Tenant: "tenant-test", Issuer: "https://identity.example/", ConnectionID: "con_test", Deployment: "password-changed-1", Keys: map[string][]byte{"k1": append([]byte(nil), testKey...)}, Sink: sink}
	}
	for _, change := range []func(*ReceiverOptions){
		func(o *ReceiverOptions) { o.Tenant = "" }, func(o *ReceiverOptions) { o.Issuer = "https://identity.example/?" },
		func(o *ReceiverOptions) { o.Issuer = "http://identity.example/" }, func(o *ReceiverOptions) { o.ConnectionID = "" },
		func(o *ReceiverOptions) { o.Deployment = "" }, func(o *ReceiverOptions) { o.Keys = nil },
		func(o *ReceiverOptions) { o.Keys["k1"] = []byte("short") }, func(o *ReceiverOptions) { o.Sink = nil },
	} {
		o := valid()
		change(&o)
		if _, err := NewReceiver(o); err == nil {
			t.Fatal("incomplete configuration accepted")
		}
	}
	o := valid()
	handler, err := NewReceiver(o)
	if err != nil {
		t.Fatal(err)
	}
	handler.(*receiverHandler).now = func() time.Time { return testNow }
	o.Keys["k1"][0] ^= 1
	delete(o.Keys, "k1")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request(bodyAt("2026-11-22T11:59:00.000Z"), testNow.Unix(), "k1", testKey))
	if w.Code != 204 {
		t.Fatal("caller mutated receiver keyring")
	}
}
