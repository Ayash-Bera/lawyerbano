package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/passwordchange"
)

type mountedPasswordSink func(context.Context, passwordchange.Accepted) (passwordchange.Outcome, error)

func (s mountedPasswordSink) ApplyPasswordChanged(ctx context.Context, e passwordchange.Accepted) (passwordchange.Outcome, error) {
	return s(ctx, e)
}

type mountedPasswordDelivery struct {
	URL, Body string
	Headers   map[string]string
}

func actualPasswordDelivery(t *testing.T) (mountedPasswordDelivery, []byte) {
	t.Helper()
	key := bytes.Repeat([]byte{0x12}, 32)
	in := map[string]any{
		"tenant": map[string]string{"id": "tenant-test"}, "connection": map[string]string{"id": "con_test", "strategy": "auth0"},
		"user":    map[string]string{"user_id": "auth0|private-subject", "last_password_reset": time.Now().UTC().Add(-time.Minute).Format("2006-01-02T15:04:05.000Z")},
		"secrets": map[string]string{"PASSWORD_EVENT_ENDPOINT": "https://api.example/auth/events/password-changed", "PASSWORD_EVENT_TENANT": "tenant-test", "PASSWORD_EVENT_ISSUER": "https://identity.example/", "PASSWORD_EVENT_CONNECTION_ID": "con_test", "PASSWORD_EVENT_KEY_ID": "current", "PASSWORD_EVENT_KEY_HEX": hex.EncodeToString(key)},
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../actions/password-changed/signer-fixture.cjs")
	cmd.Stdin = bytes.NewReader(raw)
	output, err := cmd.Output()
	if err != nil {
		t.Fatal("local Action signer refused")
	}
	var signed mountedPasswordDelivery
	if json.Unmarshal(output, &signed) != nil || signed.URL != in["secrets"].(map[string]string)["PASSWORD_EVENT_ENDPOINT"] {
		t.Fatal("invalid local signer output")
	}
	return signed, key
}

func TestPasswordChangeMountedAction(t *testing.T) {
	signed, key := actualPasswordDelivery(t)
	for _, tc := range []struct {
		name    string
		outcome passwordchange.Outcome
		err     error
		want    int
	}{
		{"confirmed", passwordchange.Confirmed, nil, 204}, {"pending", passwordchange.Pending, nil, 202},
		{"unknown", 0, nil, 503}, {"storage refusal", passwordchange.Confirmed, errors.New("private-storage-marker"), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			receiver, err := passwordchange.NewReceiver(passwordchange.ReceiverOptions{Tenant: "tenant-test", Issuer: "https://identity.example/", ConnectionID: "con_test", Deployment: "password-changed-1", Keys: map[string][]byte{"current": key}, Sink: mountedPasswordSink(func(_ context.Context, accepted passwordchange.Accepted) (passwordchange.Outcome, error) {
				calls++
				if !accepted.Valid() || accepted.Command().Subject != "auth0|private-subject" {
					t.Fatal("mounted receiver lost original subject")
				}
				return tc.outcome, tc.err
			})})
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			router := New(Options{PasswordChange: receiver, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			r := httptest.NewRequest(http.MethodPost, signed.URL, strings.NewReader(signed.Body))
			for k, v := range signed.Headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != tc.want || w.Body.Len() != 0 || calls != 1 || len(w.Result().Cookies()) != 0 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d calls=%d", w.Code, calls)
			}
			for _, secret := range []string{signed.Body, signed.Headers["X-LB-Password-Signature"], "private-storage-marker", hex.EncodeToString(key), "private-subject"} {
				if secret != "" && strings.Contains(logs.String(), secret) {
					t.Fatal("request log disclosed event data")
				}
			}
		})
	}
}

func TestPasswordChangeMountedRefusal(t *testing.T) {
	signed, key := actualPasswordDelivery(t)
	calls := 0
	receiver, err := passwordchange.NewReceiver(passwordchange.ReceiverOptions{Tenant: "tenant-test", Issuer: "https://identity.example/", ConnectionID: "con_test", Deployment: "password-changed-1", Keys: map[string][]byte{"current": key}, Sink: mountedPasswordSink(func(context.Context, passwordchange.Accepted) (passwordchange.Outcome, error) {
		calls++
		return passwordchange.Confirmed, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		change  func(*http.Request)
		handler http.Handler
		status  int
	}{
		{"disabled", nil, nil, 503}, {"typed nil", nil, (*http.ServeMux)(nil), 503},
		{"wrong method", func(r *http.Request) { r.Method = http.MethodGet }, receiver, 400},
		{"query", func(r *http.Request) { r.URL.RawQuery = "identity=other" }, receiver, 400},
		{"empty query", func(r *http.Request) { r.URL.ForceQuery = true }, receiver, 400},
		{"cookie", func(r *http.Request) { r.Header.Set("Cookie", "lb_session=private-cookie") }, receiver, 401},
		{"bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer private-bearer") }, receiver, 401},
		{"signature", func(r *http.Request) { r.Header.Set("X-LB-Password-Signature", strings.Repeat("0", 64)) }, receiver, 401},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "https://foreign.example") }, receiver, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, signed.URL, strings.NewReader(signed.Body))
			for k, v := range signed.Headers {
				r.Header.Set(k, v)
			}
			if tc.change != nil {
				tc.change(r)
			}
			w := httptest.NewRecorder()
			New(Options{PasswordChange: tc.handler}).ServeHTTP(w, r)
			if w.Code != tc.status || calls != 0 || len(w.Result().Cookies()) != 0 {
				t.Fatalf("status=%d calls=%d", w.Code, calls)
			}
		})
	}
}
