package media

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

const streamWebhookTestSecret = "private-webhook-secret-0123456789"

func streamWebhookTestHeader(body []byte, at time.Time) string {
	stamp := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(streamWebhookTestSecret))
	_, _ = mac.Write([]byte(stamp + "."))
	_, _ = mac.Write(body)
	return "time=" + stamp + ",sig1=" + hex.EncodeToString(mac.Sum(nil))
}

func streamWebhookTestVerifier(t *testing.T) *StreamWebhookVerifier {
	t.Helper()
	v, err := NewStreamWebhookVerifier(streamWebhookTestSecret)
	if err != nil || v == nil {
		t.Fatalf("valid verifier: %v", err)
	}
	return v
}

func TestStreamWebhookExactBytesAndStatelessEvents(t *testing.T) {
	v := streamWebhookTestVerifier(t)
	for _, state := range []string{"ready", "error", "future-state"} {
		body := []byte(`{"uid":"` + streamTestUID + `","status":{"state":"` + state + `"},"readyToStream":true}` + "\n")
		original := bytes.Clone(body)
		header := streamWebhookTestHeader(body, streamTestNow)
		for range 2 {
			event, err := v.Verify(body, header, streamTestNow)
			if err != nil || event.UID != streamTestUID || !event.SignatureAt.Equal(streamTestNow) || event.Digest != sha256.Sum256(original) || !bytes.Equal(body, original) {
				t.Fatalf("verified trigger: %v", err)
			}
		}
		if _, err := v.Verify(bytes.TrimSuffix(body, []byte("\n")), header, streamTestNow); !errors.Is(err, ErrStreamSignature) {
			t.Fatal("changed raw bytes authenticated")
		}
	}
	streamTestRedacted(t, v, streamWebhookTestSecret)
	if v, err := NewStreamWebhookVerifier(""); err == nil || v != nil {
		t.Fatal("empty webhook key accepted")
	}
	var missing *StreamWebhookVerifier
	if _, err := missing.Verify(nil, "", streamTestNow); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing verifier accepted")
	}
}

func TestStreamWebhookFreshnessAndHeaderAmbiguity(t *testing.T) {
	v := streamWebhookTestVerifier(t)
	body := []byte(`{"uid":"` + streamTestUID + `"}`)
	for _, tc := range []struct {
		name     string
		offset   time.Duration
		accepted bool
	}{
		{"old_boundary", -5 * time.Minute, true}, {"future_boundary", 30 * time.Second, true},
		{"too_old", -5*time.Minute - time.Second, false}, {"too_future", 31 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := streamTestNow.Add(tc.offset)
			_, err := v.Verify(body, streamWebhookTestHeader(body, at), streamTestNow)
			if tc.accepted && err != nil || !tc.accepted && !errors.Is(err, ErrStreamSignature) {
				t.Fatalf("freshness: %v", err)
			}
		})
	}
	old := streamTestNow.Add(-5 * time.Minute)
	if _, err := v.Verify(body, streamWebhookTestHeader(body, old), streamTestNow.Add(time.Nanosecond)); !errors.Is(err, ErrStreamSignature) {
		t.Fatal("fractional freshness rounded down")
	}
	valid := streamWebhookTestHeader(body, streamTestNow)
	stamp := strconv.FormatInt(streamTestNow.Unix(), 10)
	for _, header := range []string{
		"", "time=" + stamp, "sig1=" + strings.Repeat("a", 64), valid + ",time=" + stamp, valid + ",sig1=" + strings.Repeat("a", 64),
		strings.Replace(valid, "time="+stamp, "time=0"+stamp, 1), strings.Replace(valid, "time="+stamp, "time=+"+stamp, 1),
		strings.Replace(valid, "time="+stamp, "time=-1", 1), strings.Replace(valid, "time="+stamp, "time=9999999999999999999999", 1),
		strings.Replace(valid, "sig1=", "sig1=0", 1), strings.ToUpper(valid), valid + "\r\n", valid + ",unknown=value", strings.Repeat("x", 513),
	} {
		if _, err := v.Verify(body, header, streamTestNow); !errors.Is(err, ErrStreamSignature) {
			t.Fatal("ambiguous signature accepted")
		}
	}
}

func TestStreamWebhookAuthenticatedPayloadBounds(t *testing.T) {
	v := streamWebhookTestVerifier(t)
	for _, body := range [][]byte{
		[]byte(`{}`), []byte(`null`), []byte(`[]`), []byte(`{"uid":null}`), []byte(`{"uid":"` + strings.ToUpper(streamTestUID) + `"}`),
		[]byte(`{"uid":"opaque-id"}`), []byte(`{"uid":"` + streamTestUID + `","uid":"` + streamTestUID + `"}`),
		[]byte(`{"uid":"` + streamTestUID + `","\u0075id":"` + streamTestUID + `"}`),
		[]byte(`{"uid":"` + streamTestUID + `","extra":{"x":1,"x":2}}`),
		[]byte(`{"uid":"` + streamTestUID + `"} {}`),
		append([]byte(`{"uid":"`+streamTestUID+`","x":"`), 0xff, '"', '}'),
		[]byte(`{"uid":"` + streamTestUID + `","deep":` + strings.Repeat("[", 65) + "0" + strings.Repeat("]", 65) + "}"),
		bytes.Repeat([]byte(" "), (1<<20)+1),
	} {
		event, err := v.Verify(body, streamWebhookTestHeader(body, streamTestNow), streamTestNow)
		if !errors.Is(err, ErrValidation) || event != (VerifiedStreamEvent{}) {
			t.Fatal("invalid signed payload accepted")
		}
	}
}
