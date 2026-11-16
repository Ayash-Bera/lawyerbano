package live_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const webhookFixture = `{"event":"meeting.participant_joined","event_ts":1600000000123,"payload":{"account_id":"fixture-account","object":{"id":123456789,"uuid":"fixture-occurrence"},"future":{"x":1}}}`
const webhookSecret = "fixture-webhook-secret"
const webhookGoldenSignature = "v0=06ff46e3c4b6db12740c2e53e59539f85e6b5308b000423dbb8cbfb5a78ca65d"

func webhookSignature(raw []byte, timestamp string) string {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(raw)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func webhookVerifier(t *testing.T) *live.WebhookVerifier {
	t.Helper()
	v, err := live.NewWebhookVerifier(webhookSecret, "fixture-account")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWebhookExactBytesAndIndependentEventTime(t *testing.T) {
	v := webhookVerifier(t)
	raw := []byte(webhookFixture)
	got, err := v.Verify(raw, "1700000000", webhookGoldenSignature, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if got.Event != "meeting.participant_joined" || got.AccountID != "fixture-account" || got.Challenge != nil || got.EventAt.UnixMilli() != 1600000000123 || got.SignatureAt.Unix() != 1700000000 || got.EventAt.Location() != time.UTC || got.SignatureAt.Location() != time.UTC {
		t.Fatal("verified event lost its binding or independent timestamps")
	}
	if got.Digest != sha256.Sum256(raw) || string(got.Payload) != `{"account_id":"fixture-account","object":{"id":123456789,"uuid":"fixture-occurrence"},"future":{"x":1}}` {
		t.Fatal("raw digest or payload changed")
	}
	again, err := v.Verify(raw, "1700000000", webhookGoldenSignature, time.Unix(1700000000, 0))
	if err != nil || !reflect.DeepEqual(again, got) {
		t.Fatal("verification changed the durable deduplication evidence")
	}
	for i := range raw {
		raw[i] = 'x'
	}
	if !json.Valid(got.Payload) {
		t.Fatal("verified payload aliases caller memory")
	}
}

func TestWebhookRejectsInvalidAuthentication(t *testing.T) {
	v := webhookVerifier(t)
	for _, tc := range []struct{ name, timestamp, signature, body string }{
		{"changed body", "1700000000", webhookGoldenSignature, webhookFixture + " "},
		{"changed value", "1700000000", webhookGoldenSignature, strings.Replace(webhookFixture, "123456789", "123456780", 1)},
		{"changed timestamp", "1700000001", webhookGoldenSignature, webhookFixture},
		{"uppercase hex", "1700000000", "v0=" + strings.ToUpper(webhookGoldenSignature[3:]), webhookFixture},
		{"uppercase prefix", "1700000000", "V0=" + webhookGoldenSignature[3:], webhookFixture},
		{"wrong version", "1700000000", "v1=" + webhookGoldenSignature[3:], webhookFixture},
		{"missing signature", "1700000000", "", webhookFixture},
		{"wrong length", "1700000000", webhookGoldenSignature + "0", webhookFixture},
		{"wrong MAC", "1700000000", "v0=" + strings.Repeat("0", 64), webhookFixture},
		{"comma timestamp", "1700000000,1700000000", "", webhookFixture},
		{"space timestamp", " 1700000000", "", webhookFixture},
		{"signed timestamp", "+1700000000", "", webhookFixture},
		{"zero prefix", "01700000000", "", webhookFixture},
		{"overflow", "9223372036854775808", "", webhookFixture},
		{"timestamp zero", "0", "", webhookFixture},
		{"missing timestamp", "", "", webhookFixture},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := v.Verify([]byte(tc.body), tc.timestamp, tc.signature, time.Unix(1700000000, 0))
			if !errors.Is(err, live.ErrWebhookUnauthorized) || !reflect.DeepEqual(got, live.VerifiedWebhook{}) || err.Error() != live.ErrWebhookUnauthorized.Error() {
				t.Fatal("invalid authentication emitted event data or a non-generic error")
			}
		})
	}
}

func TestWebhookSignatureWindow(t *testing.T) {
	v := webhookVerifier(t)
	for _, tc := range []struct {
		name, timestamp string
		nanos           int64
		valid           bool
	}{
		{"past boundary", "1699999700", 0, true},
		{"past expired", "1699999699", 0, false},
		{"future boundary", "1700000300", 0, true},
		{"future expired", "1700000301", 0, false},
		{"past fractional expired", "1699999700", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(webhookFixture)
			_, err := v.Verify(raw, tc.timestamp, webhookSignature(raw, tc.timestamp), time.Unix(1700000000, tc.nanos))
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, live.ErrWebhookUnauthorized) {
				t.Fatal("signature freshness boundary changed")
			}
		})
	}
}

func TestWebhookSignedValidationChallenge(t *testing.T) {
	v := webhookVerifier(t)
	raw := []byte(`{"event":"endpoint.url_validation","event_ts":1600000000123,"payload":{"plainToken":"fixture-challenge"}}`)
	got, err := v.Verify(raw, "1700000000", webhookSignature(raw, "1700000000"), time.Unix(1700000000, 0))
	if err != nil || got.Challenge == nil {
		t.Fatal("signed challenge rejected")
	}
	response, err := json.Marshal(got.Challenge)
	if err != nil || string(response) != `{"plainToken":"fixture-challenge","encryptedToken":"3010a1ae36cc2461c0674568ed51b934be22d18a14f124e378b236875cbcb883"}` {
		t.Fatal("challenge response differs from independent HMAC fixture")
	}
	if got.AccountID != "fixture-account" || got.Digest != sha256.Sum256(raw) {
		t.Fatal("challenge lacks configured account binding or raw digest")
	}
	if _, err := v.Verify(raw, "1700000000", "", time.Unix(1700000000, 0)); !errors.Is(err, live.ErrWebhookUnauthorized) {
		t.Fatal("unsigned challenge accepted")
	}
}

func TestWebhookRejectsMalformedSignedBodies(t *testing.T) {
	v := webhookVerifier(t)
	for _, tc := range []struct{ name, raw string }{
		{"empty", ""}, {"oversize", strings.Repeat(" ", (1<<20)+1)},
		{"invalid UTF8", strings.Replace(webhookFixture, "fixture-occurrence", "\xff", 1)},
		{"trailing object", webhookFixture + `{}`}, {"trailing text", webhookFixture + `garbage`},
		{"array root", `[]`}, {"null root", `null`},
		{"unclosed object", webhookFixture[:len(webhookFixture)-1]},
		{"wrong closing delimiter", webhookFixture[:len(webhookFixture)-1] + `]`},
		{"excess JSON nesting", strings.Replace(webhookFixture, `{"x":1}`, strings.Repeat("[", 10001)+"0"+strings.Repeat("]", 10001), 1)},
		{"duplicate event", strings.Replace(webhookFixture, `"event":`, `"event":"other","event":`, 1)},
		{"escaped duplicate", strings.Replace(webhookFixture, `"event":`, `"\u0065vent":"other","event":`, 1)},
		{"nested duplicate", strings.Replace(webhookFixture, `"x":1`, `"x":1,"x":2`, 1)},
		{"array duplicate", strings.Replace(webhookFixture, `{"x":1}`, `[{"x":1,"x":2}]`, 1)},
		{"missing event", strings.Replace(webhookFixture, `"event":"meeting.participant_joined",`, "", 1)},
		{"event NUL", strings.Replace(webhookFixture, "meeting.participant_joined", `x\u0000`, 1)},
		{"large event", strings.Replace(webhookFixture, "meeting.participant_joined", strings.Repeat("e", 129), 1)},
		{"missing event time", strings.Replace(webhookFixture, `"event_ts":1600000000123,`, "", 1)},
		{"fraction event time", strings.Replace(webhookFixture, "1600000000123", "1600000000123.0", 1)},
		{"string event time", strings.Replace(webhookFixture, "1600000000123", `"1600000000123"`, 1)},
		{"zero event time", strings.Replace(webhookFixture, "1600000000123", "0", 1)},
		{"negative event time", strings.Replace(webhookFixture, "1600000000123", "-1", 1)},
		{"large event time", strings.Replace(webhookFixture, "1600000000123", "253402300800000", 1)},
		{"array payload", `{"event":"unknown","event_ts":1,"payload":[]}`},
		{"null object", strings.Replace(webhookFixture, `{"id":123456789,"uuid":"fixture-occurrence"}`, `null`, 1)},
		{"array object", strings.Replace(webhookFixture, `{"id":123456789,"uuid":"fixture-occurrence"}`, `[]`, 1)},
		{"missing object", `{"event":"unknown","event_ts":1,"payload":{"account_id":"fixture-account"}}`},
		{"missing account", `{"event":"unknown","event_ts":1,"payload":{"object":{}}}`},
		{"numeric account", `{"event":"unknown","event_ts":1,"payload":{"account_id":123,"object":{}}}`},
		{"missing token", `{"event":"endpoint.url_validation","event_ts":1,"payload":{}}`},
		{"null token", `{"event":"endpoint.url_validation","event_ts":1,"payload":{"plainToken":null}}`},
		{"large token", `{"event":"endpoint.url_validation","event_ts":1,"payload":{"plainToken":"` + strings.Repeat("p", 1025) + `"}}`},
		{"token NUL", `{"event":"endpoint.url_validation","event_ts":1,"payload":{"plainToken":"x\u0000"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.raw)
			got, err := v.Verify(raw, "1700000000", webhookSignature(raw, "1700000000"), time.Unix(1700000000, 0))
			if !errors.Is(err, live.ErrValidation) || !reflect.DeepEqual(got, live.VerifiedWebhook{}) || err.Error() != live.ErrValidation.Error() {
				t.Fatal("malformed signed input emitted event data or a non-generic error")
			}
		})
	}
}

func TestWebhookAccountAndConfiguration(t *testing.T) {
	for _, tc := range []struct{ secret, account string }{
		{"", "fixture-account"}, {webhookSecret, ""}, {"secret\x00", "fixture-account"},
		{webhookSecret, "account\x00"}, {strings.Repeat("s", 4097), "fixture-account"}, {webhookSecret, strings.Repeat("a", 129)},
	} {
		if got, err := live.NewWebhookVerifier(tc.secret, tc.account); got != nil || !errors.Is(err, live.ErrValidation) || err.Error() != live.ErrValidation.Error() {
			t.Fatal("bad verifier configuration accepted or leaked")
		}
	}
	v := webhookVerifier(t)
	raw := []byte(strings.Replace(webhookFixture, "fixture-account", "foreign-account", 1))
	if got, err := v.Verify(raw, "1700000000", webhookSignature(raw, "1700000000"), time.Unix(1700000000, 0)); !errors.Is(err, identity.ErrForbidden) || !reflect.DeepEqual(got, live.VerifiedWebhook{}) {
		t.Fatal("foreign account event accepted")
	}
	for _, verifier := range []*live.WebhookVerifier{nil, {}} {
		if got, err := verifier.Verify(raw, "1700000000", webhookGoldenSignature, time.Unix(1700000000, 0)); err == nil || !reflect.DeepEqual(got, live.VerifiedWebhook{}) {
			t.Fatal("unconfigured verifier emitted event data")
		}
	}
	for _, now := range []time.Time{{}, time.Unix(0, 0), time.Unix(-1, 0), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := v.Verify([]byte(webhookFixture), "1700000000", webhookGoldenSignature, now); !errors.Is(err, live.ErrValidation) {
			t.Fatal("invalid current time accepted")
		}
	}
}

func TestWebhookPreservesUnknownEventsAndBoundedBodies(t *testing.T) {
	v := webhookVerifier(t)
	raw := []byte(strings.Replace(webhookFixture, "meeting.participant_joined", strings.Repeat("e", 128), 1))
	raw = append(raw, []byte(strings.Repeat(" ", (1<<20)-len(raw)))...)
	got, err := v.Verify(raw, "1700000000", webhookSignature(raw, "1700000000"), time.Unix(1700000000, 0))
	if err != nil || len(got.Event) != 128 || got.Digest != sha256.Sum256(raw) || !strings.Contains(string(got.Payload), `"future":{"x":1}`) {
		t.Fatal("bounded unknown provider event was discarded or altered")
	}
}

func TestWebhookMaximumConfigurationAndChallenge(t *testing.T) {
	secret := strings.Repeat("s", 4096)
	account := strings.Repeat("a", 128)
	v, err := live.NewWebhookVerifier(secret, account)
	if err != nil {
		t.Fatal("bounded verifier configuration rejected")
	}
	token := strings.Repeat("p", 1024)
	raw := []byte(`{"event":"endpoint.url_validation","event_ts":253402300799999,"payload":{"plainToken":"` + token + `"}}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:1700000000:"))
	mac.Write(raw)
	got, err := v.Verify(raw, "1700000000", "v0="+hex.EncodeToString(mac.Sum(nil)), time.Unix(1700000000, 0))
	if err != nil || got.AccountID != account || got.Challenge == nil || got.Challenge.PlainToken != token || got.EventAt.UnixMilli() != 253402300799999 {
		t.Fatal("bounded challenge, account or event timestamp rejected")
	}
}

func TestCredentialVerificationConcurrent(t *testing.T) {
	signer, err := live.NewSDKSigner("fixture-key", "fixture-private")
	if err != nil {
		t.Fatal(err)
	}
	v := webhookVerifier(t)
	in := live.SDKClaims{MeetingNumber: "123456789", IssuedAt: time.Unix(1700000000, 0)}
	want, err := signer.Sign(in)
	if err != nil {
		t.Fatal(err)
	}
	for range 16 {
		t.Run("shared instances", func(t *testing.T) {
			t.Parallel()
			if got, err := signer.Sign(in); err != nil || got != want {
				t.Fatal("concurrent signing changed fixed credentials")
			}
			got, err := v.Verify([]byte(webhookFixture), "1700000000", webhookGoldenSignature, time.Unix(1700000000, 0))
			if err != nil || got.Digest != sha256.Sum256([]byte(webhookFixture)) || got.AccountID != "fixture-account" {
				t.Fatal("concurrent verification changed event evidence")
			}
		})
	}
}
