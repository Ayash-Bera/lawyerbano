package live

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

var ErrWebhookUnauthorized = errors.New("webhook authentication rejected")

type VerifiedWebhook struct {
	Event       string
	EventAt     time.Time
	SignatureAt time.Time
	AccountID   string
	Payload     json.RawMessage
	Digest      [32]byte
	Challenge   *URLValidation
}

type URLValidation struct {
	PlainToken     string `json:"plainToken"`
	EncryptedToken string `json:"encryptedToken"`
}

type WebhookVerifier struct {
	secret    []byte
	accountID string
}

func NewWebhookVerifier(secret, accountID string) (*WebhookVerifier, error) {
	if !credentialText(secret, 4096) || !credentialText(accountID, 128) {
		return nil, ErrValidation
	}
	return &WebhookVerifier{secret: []byte(secret), accountID: accountID}, nil
}

func (v *WebhookVerifier) Verify(raw []byte, timestamp, signature string, now time.Time) (VerifiedWebhook, error) {
	if v == nil || len(v.secret) == 0 || v.accountID == "" {
		return VerifiedWebhook{}, ErrUnavailable
	}
	if len(raw) == 0 || len(raw) > 1<<20 || !utf8.Valid(raw) || now.IsZero() || now.Unix() <= 0 || now.UTC().Year() < 1970 || now.UTC().Year() > 9999 {
		return VerifiedWebhook{}, ErrValidation
	}
	if len(timestamp) == 0 || len(timestamp) > 12 || len(signature) != 67 || signature[:3] != "v0=" {
		return VerifiedWebhook{}, ErrWebhookUnauthorized
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || seconds <= 0 || seconds > 253402300799 || strconv.FormatInt(seconds, 10) != timestamp {
		return VerifiedWebhook{}, ErrWebhookUnauthorized
	}
	signedAt := time.Unix(seconds, 0).UTC()
	if skew := now.Sub(signedAt); skew < -300*time.Second || skew > 300*time.Second {
		return VerifiedWebhook{}, ErrWebhookUnauthorized
	}
	for _, c := range signature[3:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return VerifiedWebhook{}, ErrWebhookUnauthorized
		}
	}
	provided, err := hex.DecodeString(signature[3:])
	if err != nil {
		return VerifiedWebhook{}, ErrWebhookUnauthorized
	}
	mac := hmac.New(sha256.New, v.secret)
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(raw)
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return VerifiedWebhook{}, ErrWebhookUnauthorized
	}
	// Syntax validation bounds nesting before the duplicate-key token walk.
	if !json.Valid(raw) {
		return VerifiedWebhook{}, ErrValidation
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := webhookJSONValue(decoder); err != nil {
		return VerifiedWebhook{}, ErrValidation
	}
	if _, err := decoder.Token(); err != io.EOF {
		return VerifiedWebhook{}, ErrValidation
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope == nil {
		return VerifiedWebhook{}, ErrValidation
	}
	var event string
	if err := json.Unmarshal(envelope["event"], &event); err != nil || !credentialText(event, 128) {
		return VerifiedWebhook{}, ErrValidation
	}
	var eventMillis int64
	if err := json.Unmarshal(envelope["event_ts"], &eventMillis); err != nil || eventMillis <= 0 || eventMillis > 253402300799999 {
		return VerifiedWebhook{}, ErrValidation
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(envelope["payload"], &payload); err != nil || payload == nil {
		return VerifiedWebhook{}, ErrValidation
	}
	var challenge *URLValidation
	if event == "endpoint.url_validation" {
		var token string
		if err := json.Unmarshal(payload["plainToken"], &token); err != nil || !credentialText(token, 1024) {
			return VerifiedWebhook{}, ErrValidation
		}
		mac := hmac.New(sha256.New, v.secret)
		mac.Write([]byte(token))
		challenge = &URLValidation{PlainToken: token, EncryptedToken: hex.EncodeToString(mac.Sum(nil))}
	} else {
		var accountID string
		if err := json.Unmarshal(payload["account_id"], &accountID); err != nil || !credentialText(accountID, 128) {
			return VerifiedWebhook{}, ErrValidation
		}
		if accountID != v.accountID {
			return VerifiedWebhook{}, identity.ErrForbidden
		}
		object := bytes.TrimSpace(payload["object"])
		if len(object) == 0 || object[0] != '{' {
			return VerifiedWebhook{}, ErrValidation
		}
	}
	return VerifiedWebhook{
		Event: event, EventAt: time.UnixMilli(eventMillis).UTC(), SignatureAt: signedAt,
		AccountID: v.accountID, Payload: envelope["payload"], Digest: sha256.Sum256(raw), Challenge: challenge,
	}, nil
}

func webhookJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		keys := make(map[string]bool)
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || keys[name] {
				return ErrValidation
			}
			keys[name] = true
			if err := webhookJSONValue(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := webhookJSONValue(decoder); err != nil {
				return err
			}
		}
	default:
		return ErrValidation
	}
	_, err = decoder.Token()
	return err
}
