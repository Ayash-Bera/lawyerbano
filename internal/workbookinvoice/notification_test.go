package workbookinvoice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
)

type recordingTransport func(*http.Request) (*http.Response, error)

func (f recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEmailRequestIsStableAndUsesExistingProvider(t *testing.T) {
	s, p, i := fixture()
	i.Number = "TEST-<script>"
	document, err := Build(s, p, i)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(document)
	request, err := EmailRequest(document, s.AccountID, "https://bundles.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := EmailRequest(document, s.AccountID, "https://bundles.example.invalid/")
	if err != nil || !reflect.DeepEqual(request, retry) || request.Notice.Category != "operational" || request.Channel != "email" ||
		!strings.Contains(request.Notice.Body, "https://bundles.example.invalid/account") || !strings.Contains(request.Notice.Title, "TEST / NONPRODUCTION") {
		t.Fatalf("notification contract changed: %v", err)
	}
	acceptedID := "e5372ce0-69e0-4750-9cc0-a76041980dbb"
	accountRecipients := map[string]string{s.AccountID: "customer@buyer.invalid"}
	var recorded []byte
	calls := 0
	provider, err := announcements.NewProvider(announcements.ProviderConfig{
		EmailAppID: "3d4c8cef-0ac1-4ed0-9d4a-78cbe5002dc7", PushAppID: "c195d650-72cc-4e92-9f68-ff10a0e7dcbb", EmailAPIKey: "TEST-local-only", PushAPIKey: "TEST-local-only",
	}, recordingTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "POST" || r.URL.Host != "api.onesignal.com" {
			t.Fatal("unexpected SDK request")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Key     string              `json:"idempotency_key"`
			Channel string              `json:"target_channel"`
			Aliases map[string][]string `json:"include_aliases"`
			HTML    string              `json:"email_body"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if body.Key != request.IdempotencyKey || body.Channel != "email" || len(body.Aliases["external_id"]) != 1 ||
			!strings.HasSuffix(accountRecipients[body.Aliases["external_id"][0]], ".invalid") ||
			strings.Contains(body.HTML, "<script>") || !strings.Contains(body.HTML, "&lt;script&gt;") {
			t.Fatal("recorded recipient, identity or escaping changed")
		}
		if recorded != nil && !bytes.Equal(recorded, raw) {
			t.Fatal("same-key retry changed serialized delivery")
		}
		recorded = raw
		if calls == 1 {
			return nil, context.DeadlineExceeded
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"` + acceptedID + `"}`))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if accepted, err := provider.Send(context.Background(), request); accepted != "" || !errors.Is(err, announcements.ErrDelivery) {
		t.Fatal("uncertain delivery reported acceptance")
	}
	for range 2 {
		if accepted, err := provider.Send(context.Background(), retry); err != nil || accepted != acceptedID {
			t.Fatalf("existing provider refused recorded retry: %v", err)
		}
	}
	after, _ := json.Marshal(document)
	if !bytes.Equal(before, after) || calls != 3 {
		t.Fatal("delivery changed document or bypassed local recording transport")
	}
}

func TestEmailRequestRejectsUnsafeOriginsAndOwner(t *testing.T) {
	s, p, i := fixture()
	d, err := Build(s, p, i)
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"", "javascript:alert(1)", "//example.invalid", "https://user:pass@example.invalid", "https://example.invalid/path", "https://example.invalid/?token=test", "https://example.invalid/#fragment", "http://example.invalid", " https://example.invalid", "https://example.invalid/%2f"} {
		if _, err := EmailRequest(d, s.AccountID, origin); !errors.Is(err, ErrValidation) {
			t.Errorf("unsafe origin accepted: %q", origin)
		}
	}
	if _, err := EmailRequest(d, "", "https://example.invalid"); !errors.Is(err, ErrValidation) {
		t.Fatal("missing account accepted")
	}
	if _, err := EmailRequest(d, s.AccountID, "http://127.0.0.1:3000"); err != nil {
		t.Fatalf("marked local fixture origin refused: %v", err)
	}
	d.Notes = []string{}
	if _, err := EmailRequest(d, s.AccountID, "http://127.0.0.1:3000"); !errors.Is(err, ErrValidation) {
		t.Fatal("unmarked plaintext origin accepted")
	}
}

func TestCreditNoteNotificationHasSeparateIdentity(t *testing.T) {
	s, p, i := fixture()
	d, _ := Build(s, p, i)
	invoice, _ := EmailRequest(d, s.AccountID, "https://example.invalid")
	i.DocumentID, i.Number = "c35c8c7a-d602-477c-a2f4-15551a068c28", "TEST-CREDIT-0001"
	credit, err := BuildCreditNote(d, i, "TEST confirmed full refund")
	if err != nil {
		t.Fatal(err)
	}
	note, err := EmailRequest(credit, s.AccountID, "https://example.invalid")
	if err != nil || note.IdempotencyKey == invoice.IdempotencyKey || !strings.Contains(note.Notice.Body, d.DocumentID) {
		t.Fatalf("correction notification lost independent identity/reference: %v", err)
	}
	other, err := EmailRequest(d, "0ef93efe-61ab-4da8-b464-b2c9294aebd8", "https://example.invalid")
	if err != nil || other.IdempotencyKey == invoice.IdempotencyKey {
		t.Fatal("delivery key is not account scoped")
	}
}
