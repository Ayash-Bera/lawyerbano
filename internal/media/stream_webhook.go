package media

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

var ErrStreamSignature = errors.New("invalid stream signature")

type StreamWebhookVerifier struct{ secret []byte }

func (*StreamWebhookVerifier) String() string         { return "private stream webhook verifier" }
func (v *StreamWebhookVerifier) GoString() string     { return v.String() }
func (v *StreamWebhookVerifier) LogValue() slog.Value { return slog.StringValue(v.String()) }

var _ StreamVerifier = (*StreamWebhookVerifier)(nil)

func NewStreamWebhookVerifier(secret string) (*StreamWebhookVerifier, error) {
	if !opaque(secret, 8192) {
		return nil, ErrValidation
	}
	return &StreamWebhookVerifier{secret: []byte(secret)}, nil
}

func (v *StreamWebhookVerifier) Verify(raw []byte, signature string, now time.Time) (VerifiedStreamEvent, error) {
	if v == nil || len(v.secret) == 0 {
		return VerifiedStreamEvent{}, ErrUnavailable
	}
	if len(raw) == 0 || len(raw) > 1<<20 {
		return VerifiedStreamEvent{}, ErrValidation
	}
	if !timestamp(now) || len(signature) == 0 || len(signature) > 512 || strings.ContainsAny(signature, "\r\n") {
		return VerifiedStreamEvent{}, ErrStreamSignature
	}
	fields := strings.Split(signature, ",")
	if len(fields) != 2 {
		return VerifiedStreamEvent{}, ErrStreamSignature
	}
	stamp, digest := "", ""
	for _, field := range fields {
		key, value, ok := strings.Cut(strings.TrimSpace(field), "=")
		if !ok {
			return VerifiedStreamEvent{}, ErrStreamSignature
		}
		switch key {
		case "time":
			if stamp != "" {
				return VerifiedStreamEvent{}, ErrStreamSignature
			}
			stamp = value
		case "sig1":
			if digest != "" {
				return VerifiedStreamEvent{}, ErrStreamSignature
			}
			digest = value
		default:
			return VerifiedStreamEvent{}, ErrStreamSignature
		}
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || seconds <= 0 || strconv.FormatInt(seconds, 10) != stamp || !hexString(digest, 64) {
		return VerifiedStreamEvent{}, ErrStreamSignature
	}
	at := time.Unix(seconds, 0).UTC()
	if !timestamp(at) || at.Before(now.Add(-5*time.Minute)) || at.After(now.Add(30*time.Second)) {
		return VerifiedStreamEvent{}, ErrStreamSignature
	}
	mac := hmac.New(sha256.New, v.secret)
	_, _ = mac.Write([]byte(stamp + "."))
	_, _ = mac.Write(raw)
	provided, err := hex.DecodeString(digest)
	if err != nil || !hmac.Equal(mac.Sum(nil), provided) {
		return VerifiedStreamEvent{}, ErrStreamSignature
	}
	root, err := streamJSONObject(raw)
	if err != nil {
		return VerifiedStreamEvent{}, ErrValidation
	}
	uid, ok := root["uid"].(string)
	if !ok || !hexString(uid, 32) {
		return VerifiedStreamEvent{}, ErrValidation
	}
	return VerifiedStreamEvent{UID: uid, SignatureAt: at, Digest: sha256.Sum256(raw)}, nil
}
