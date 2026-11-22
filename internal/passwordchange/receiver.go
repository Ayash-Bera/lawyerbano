package passwordchange

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	Path           = "/auth/events/password-changed"
	Version        = "password-changed.v1"
	Kind           = "password_changed"
	MaxBodyBytes   = 4096
	DeliveryWindow = 5 * time.Minute
	FutureSkew     = 30 * time.Second
	signingDomain  = "lawyerbano.password-changed.hmac.v1"
	resetLayout    = "2006-01-02T15:04:05.000Z"
)

var ErrConfiguration = errors.New("invalid password event configuration")

type Outcome uint8

const (
	Confirmed Outcome = iota + 1
	Pending
)

// Command excludes transport evidence so a retry retains the original journal request.
type Command struct {
	Version        string `json:"version"`
	Kind           string `json:"kind"`
	Tenant         string `json:"tenant"`
	Issuer         string `json:"issuer"`
	ConnectionID   string `json:"connection_id"`
	Strategy       string `json:"strategy"`
	Subject        string `json:"subject"`
	ResetAt        string `json:"reset_at"`
	SemanticSHA256 string `json:"semantic_sha256"`
	OperationID    string `json:"operation_id"`
}

// Accepted can only be minted after the dedicated server authentication succeeds.
type Accepted struct {
	command   Command
	valid     bool
	delivered time.Time
}

func (e Accepted) Command() Command { return e.command }
func (e Accepted) Valid() bool      { return e.valid }

// Current is checked again by the store after external proof or lock waits.
func (e Accepted) Current(now time.Time) bool {
	return e.valid && !e.delivered.IsZero() && now.Sub(e.delivered) <= DeliveryWindow && e.delivered.Sub(now) <= FutureSkew
}

// Sink must verify complete current history even on a confirmed operation replay.
// Pending means durable original intake; unknown identities use the same confirmed outcome.
type Sink interface {
	ApplyPasswordChanged(context.Context, Accepted) (Outcome, error)
}

type ReceiverOptions struct {
	Tenant       string
	Issuer       string
	ConnectionID string
	Deployment   string
	Keys         map[string][]byte
	Sink         Sink
}

type receiverHandler struct {
	options ReceiverOptions
	now     func() time.Time
}

func NewReceiver(options ReceiverOptions) (http.Handler, error) {
	issuer, err := url.Parse(options.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil || issuer.Path != "/" || issuer.RawPath != "" || issuer.RawQuery != "" || issuer.ForceQuery || issuer.Fragment != "" ||
		!ascii(options.Issuer, 512) || !identifier(options.Tenant, 128) || !identifier(options.ConnectionID, 128) || !identifier(options.Deployment, 64) || options.Sink == nil || len(options.Keys) == 0 || len(options.Keys) > 2 {
		return nil, ErrConfiguration
	}
	keys := make(map[string][]byte, len(options.Keys))
	for id, key := range options.Keys {
		if !identifier(id, 64) || len(key) != 32 {
			return nil, ErrConfiguration
		}
		keys[id] = bytes.Clone(key)
	}
	options.Keys = keys
	return &receiverHandler{options: options, now: time.Now}, nil
}

func (h *receiverHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Context().Err() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != Path || r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.Fragment != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	for _, name := range []string{"Authorization", "Cookie", "Content-Encoding"} {
		if hasHeader(r.Header, name) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}
	content, ok := oneHeader(r.Header, "Content-Type")
	if !ok || content != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	keyID, keyOK := oneHeader(r.Header, "X-LB-Password-Key-ID")
	timestamp, timeOK := oneHeader(r.Header, "X-LB-Password-Timestamp")
	signature, sigOK := oneHeader(r.Header, "X-LB-Password-Signature")
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	now := h.now()
	if !keyOK || !timeOK || !sigOK || err != nil || seconds <= 0 || strconv.FormatInt(seconds, 10) != timestamp || len(signature) != 64 || strings.ToLower(signature) != signature {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	delivered := time.Unix(seconds, 0)
	if now.Sub(delivered) > DeliveryWindow || delivered.Sub(now) > FutureSkew {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	key, ok := h.options.Keys[keyID]
	sig, err := hex.DecodeString(signature)
	if !ok || err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.ContentLength > MaxBodyBytes || r.Body == nil {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if err != nil || len(raw) > MaxBodyBytes {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	digest := sha256.Sum256(raw)
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s\nPOST\n%s\n%s\n%s\n%x\n", signingDomain, Path, Version, timestamp, digest)
	if !hmac.Equal(mac.Sum(nil), sig) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	command, err := h.parse(raw, now)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// Reading the body can wait; the delivery must still be current at the effect boundary.
	now = h.now()
	if now.Sub(delivered) > DeliveryWindow || delivered.Sub(now) > FutureSkew {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Context().Err() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	event := Accepted{command: command, valid: true, delivered: delivered}
	outcome, err := h.options.Sink.ApplyPasswordChanged(r.Context(), event)
	if err != nil || r.Context().Err() != nil || !event.Current(h.now()) {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	switch outcome {
	case Confirmed:
		w.WriteHeader(http.StatusNoContent)
	case Pending:
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

func (h *receiverHandler) parse(raw []byte, now time.Time) (Command, error) {
	var command Command
	if !utf8.Valid(raw) {
		return command, errors.New("invalid encoding")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return command, errors.New("invalid object")
	}
	fields := make(map[string]string, 9)
	limits := map[string]int{"version": 32, "kind": 32, "tenant": 128, "issuer": 512, "connection_id": 128, "strategy": 16, "subject": 255, "reset_at": 24, "deployment": 64}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return command, err
		}
		name, ok := token.(string)
		if !ok {
			return command, errors.New("invalid field")
		}
		max, known := limits[name]
		_, duplicate := fields[name]
		if !known || duplicate {
			return command, errors.New("unexpected field")
		}
		var value string
		if err := decoder.Decode(&value); err != nil || !ascii(value, max) {
			return command, errors.New("invalid field value")
		}
		fields[name] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return command, errors.New("invalid object end")
	}
	if _, err := decoder.Token(); err != io.EOF || len(fields) != len(limits) {
		return command, errors.New("invalid body end")
	}
	if fields["version"] != Version || fields["kind"] != Kind || fields["tenant"] != h.options.Tenant || fields["issuer"] != h.options.Issuer || fields["connection_id"] != h.options.ConnectionID || fields["strategy"] != "auth0" || fields["deployment"] != h.options.Deployment || !strings.HasPrefix(fields["subject"], "auth0|") || len(fields["subject"]) <= 6 {
		return command, errors.New("foreign event")
	}
	reset, err := ParseReset(fields["reset_at"])
	if err != nil || reset.After(now) {
		return command, errors.New("invalid reset epoch")
	}
	command = Command{Version: Version, Kind: Kind, Tenant: fields["tenant"], Issuer: fields["issuer"], ConnectionID: fields["connection_id"], Strategy: "auth0", Subject: fields["subject"], ResetAt: fields["reset_at"]}
	semantic, _ := json.Marshal([]string{"lawyerbano.password-changed.semantic.v1", command.Version, command.Kind, command.Tenant, command.Issuer, command.ConnectionID, command.Strategy, command.Subject, command.ResetAt})
	digest := sha256.Sum256(semantic)
	command.SemanticSHA256 = hex.EncodeToString(digest[:])
	id := [16]byte(digest[:16])
	id[6] = (id[6] & 0x0f) | 0x80
	id[8] = (id[8] & 0x3f) | 0x80
	command.OperationID = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	return command, nil
}

// ParseReset refuses precision changes instead of rounding original provider evidence.
func ParseReset(value string) (time.Time, error) {
	parsed, err := time.Parse(resetLayout, value)
	if err != nil || len(value) != 24 || parsed.Format(resetLayout) != value || parsed.Year() < 1970 {
		return time.Time{}, errors.New("invalid reset epoch")
	}
	return parsed, nil
}

func ascii(value string, max int) bool {
	if len(value) == 0 || len(value) > max {
		return false
	}
	for _, c := range value {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}
func identifier(value string, max int) bool {
	if !ascii(value, max) {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}
func hasHeader(header http.Header, name string) bool {
	for key := range header {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}
func oneHeader(header http.Header, name string) (string, bool) {
	var values []string
	for key, list := range header {
		if strings.EqualFold(key, name) {
			values = append(values, list...)
		}
	}
	if len(values) != 1 || values[0] == "" {
		return "", false
	}
	return values[0], true
}
