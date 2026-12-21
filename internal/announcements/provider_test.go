package announcements

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type providerTransport func(*http.Request) (*http.Response, error)

func (f providerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProviderChannelsAndIdempotency(t *testing.T) {
	for _, channel := range []string{"email", "push"} {
		t.Run(channel, func(t *testing.T) {
			id, account, key := uuid.NewString(), uuid.NewString(), uuid.NewString()
			cfg := ProviderConfig{EmailAppID: uuid.NewString(), PushAppID: uuid.NewString(), EmailAPIKey: "email-private-fixture", PushAPIKey: "push-private-fixture"}
			provider, err := NewProvider(cfg, providerTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != "POST" || r.URL.Host != "api.onesignal.com" {
					t.Fatal("unexpected destination")
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body["idempotency_key"] != key || body["target_channel"] != channel || body["include_aliases"].(map[string]any)["external_id"].([]any)[0] != account {
					t.Fatal("delivery binding changed")
				}
				if channel == "email" {
					if body["email_body"] != "<p>&lt;private&gt;</p>" || body["app_id"] != cfg.EmailAppID {
						t.Fatal("email composition changed")
					}
				} else if body["isAnyWeb"] != true || body["app_id"] != cfg.PushAppID {
					t.Fatal("web push scope changed")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"` + id + `"}`))}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			request := SendRequest{Channel: channel, AccountID: account, IdempotencyKey: key, Notice: Notice{Title: "Update", Body: "<private>", Category: "operational"}}
			for range 2 {
				got, err := provider.Send(context.Background(), request)
				if err != nil || got != id {
					t.Fatal("valid provider acceptance refused")
				}
			}
		})
	}
}

func TestProviderRejectsUnprovenSuccessAndRedacts(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		transportErr bool
	}{
		{"no message", 200, `{"id":"","errors":["private body and token"]}`, false},
		{"partial", 200, `{"id":"` + uuid.NewString() + `","errors":["private body and token"]}`, false},
		{"invalid receipt", 200, `{"id":"private body and token"}`, false},
		{"malformed", 200, `private body and token`, false},
		{"error", 500, `{"errors":["private body and token"]}`, false},
		{"rate limited", 429, `{"errors":["private body and token"]}`, false},
		{"redirect", 302, ``, false},
		{"timeout", 0, ``, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := NewProvider(ProviderConfig{EmailAppID: uuid.NewString(), PushAppID: uuid.NewString(), EmailAPIKey: "fixture", PushAPIKey: "fixture"}, providerTransport(func(r *http.Request) (*http.Response, error) {
				if tc.transportErr {
					return nil, errors.New("private body and token")
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"120"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			}))
			id, err := p.Send(context.Background(), SendRequest{Channel: "email", AccountID: uuid.NewString(), IdempotencyKey: uuid.NewString(), Notice: Notice{Title: "Update", Body: "private", Category: "operational"}})
			if id != "" || !errors.Is(err, ErrDelivery) || strings.Contains(err.Error(), "private") {
				t.Fatal("provider error exposed or accepted")
			}
			var retry *RetryError
			if tc.status == 429 && (!errors.As(err, &retry) || retry.After != 2*time.Minute) {
				t.Fatal("retry-after ignored")
			}
		})
	}
}

type deliveryRepo struct {
	claims, retries int
	completed       map[string]bool
	calls           []string
	fail            string
}

func (r *deliveryRepo) ClaimDelivery(context.Context, string) (*Delivery, error) {
	r.claims++
	return &Delivery{Generation: 1}, nil
}
func (r *deliveryRepo) DeliverChannel(_ context.Context, _ Delivery, channel string, _ Sender) error {
	if r.completed[channel] {
		return nil
	}
	r.calls = append(r.calls, channel)
	if channel == r.fail {
		return ErrDelivery
	}
	r.completed[channel] = true
	return nil
}
func (r *deliveryRepo) RetryDelivery(context.Context, Delivery, time.Duration) error {
	r.retries++
	return nil
}

type fakeSender struct{}

func (fakeSender) Binding() string                                   { return "fixture" }
func (fakeSender) Send(context.Context, SendRequest) (string, error) { return uuid.NewString(), nil }

func TestDeliveryWorkerDisabledAndPartialRetry(t *testing.T) {
	r := &deliveryRepo{completed: map[string]bool{}, fail: "push"}
	w := &Worker{Repository: r}
	if err := w.Cycle(context.Background()); err != nil || r.claims != 0 {
		t.Fatal("disabled sender claimed work")
	}
	w.Sender = fakeSender{}
	if err := w.Cycle(context.Background()); err == nil || r.retries != 1 {
		t.Fatal("failure was not deferred")
	}
	r.fail = ""
	if err := w.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.calls, ",") != "email,push,push" {
		t.Fatal("successful channel repeated")
	}
}
