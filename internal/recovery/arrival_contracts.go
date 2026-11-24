package recovery

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"
)

const MaxCommandGeneration int64 = 9007199254740991
const ArrivalTraversalBudget = 30 * time.Second

type CommandChannel string

const (
	PaymentReviewDecision  CommandChannel = "payment-review-decision"
	PaymentReviewReconcile CommandChannel = "payment-review-reconcile"
	AttendanceReview       CommandChannel = "attendance-review"
	AttendanceManage       CommandChannel = "attendance-manage"
	CertificateFinalize    CommandChannel = "certificate-finalize"
	CertificateFamily      CommandChannel = "certificate-family"
)

func (c CommandChannel) Valid() bool {
	switch c {
	case PaymentReviewDecision, PaymentReviewReconcile, AttendanceReview, AttendanceManage, CertificateFinalize, CertificateFamily:
		return true
	}
	return false
}

func ParseCommandGeneration(raw string) (int64, error) {
	g, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || g < 1 || g > MaxCommandGeneration || strconv.FormatInt(g, 10) != raw {
		return 0, ErrHeld
	}
	return g, nil
}

type AttendanceCommandRequestV2 struct {
	Version           int            `json:"version"`
	ActorID           string         `json:"actor_id"`
	Channel           CommandChannel `json:"channel"`
	OperationID       string         `json:"operation_id"`
	ClassID           string         `json:"class_id"`
	Kind              string         `json:"kind"`
	ChannelGeneration int64          `json:"channel_generation"`
	RequestSHA256     string         `json:"request_sha256"`
	RequestBody       string         `json:"request_body"`
}

type ArrivalCommandBinding struct {
	Version           int            `json:"version"`
	ActorID           string         `json:"actor_id"`
	OperationID       string         `json:"operation_id"`
	Channel           CommandChannel `json:"channel"`
	ChannelGeneration int64          `json:"channel_generation"`
	EnvelopeSHA256    string         `json:"envelope_sha256"`
}

func (b ArrivalCommandBinding) Validate() error {
	if b.Version != 2 || !validID(b.ActorID) || !validID(b.OperationID) || !b.Channel.Valid() || b.ChannelGeneration < 1 || b.ChannelGeneration > MaxCommandGeneration || !validDigest(b.EnvelopeSHA256) {
		return ErrHeld
	}
	return nil
}

func DecodeArrivalCommandBinding(raw []byte) (ArrivalCommandBinding, error) {
	var b ArrivalCommandBinding
	if DecodeCanonical(raw, &b, 4<<10) != nil || b.Validate() != nil {
		return ArrivalCommandBinding{}, ErrHeld
	}
	return b, nil
}

func DecodeAttendanceCommandRequestV2(raw []byte) (AttendanceCommandRequestV2, error) {
	var v AttendanceCommandRequestV2
	if DecodeCanonical(raw, &v, 32<<10) != nil || v.Validate() != nil {
		return AttendanceCommandRequestV2{}, ErrHeld
	}
	return v, nil
}

func (v AttendanceCommandRequestV2) Validate() error {
	if v.Version != 2 || !validID(v.ActorID) || !validID(v.OperationID) || !validID(v.ClassID) || v.ChannelGeneration < 1 || v.ChannelGeneration > MaxCommandGeneration || !validDigest(v.RequestSHA256) || len(v.RequestBody) == 0 || len(v.RequestBody) > 16<<10 || !utf8.ValidString(v.RequestBody) || !json.Valid([]byte(v.RequestBody)) || DigestBytes([]byte(v.RequestBody)) != v.RequestSHA256 {
		return ErrHeld
	}
	if (v.Channel == AttendanceReview && v.Kind == "review") || (v.Channel == AttendanceManage && (v.Kind == "correction" || v.Kind == "reconcile")) {
		return nil
	}
	return ErrHeld
}

func (v AttendanceCommandRequestV2) EnvelopeSHA256() (string, error) {
	if v.Validate() != nil {
		return "", ErrHeld
	}
	raw, err := Canonical(v, 32<<10)
	if err != nil {
		return "", err
	}
	return DigestBytes(raw), nil
}

type ArrivalJournalRef struct {
	OperationID   string `json:"operation_id"`
	SourceEpoch   int64  `json:"source_epoch"`
	IntentSHA256  string `json:"intent_sha256"`
	ReceiptSHA256 string `json:"receipt_sha256"`
}

type ArrivalHead struct {
	Kind    string             `json:"kind"`
	Journal *ArrivalJournalRef `json:"journal,omitempty"`
}

func (h ArrivalHead) Validate() error {
	if h.Kind == "initial" && h.Journal == nil {
		return nil
	}
	if h.Kind != "fence" || h.Journal == nil {
		return ErrHeld
	}
	j := h.Journal
	if !validID(j.OperationID) || j.SourceEpoch < 1 || !validDigest(j.IntentSHA256) || !validDigest(j.ReceiptSHA256) {
		return ErrHeld
	}
	return nil
}

type ArrivalCut struct {
	VerificationEpoch int64  `json:"verification_epoch"`
	DomainRevision    int64  `json:"domain_revision"`
	HistorySHA256     string `json:"history_sha256"`
}

func (c ArrivalCut) Validate() error {
	if c.VerificationEpoch < 1 || c.DomainRevision < 1 || !validDigest(c.HistorySHA256) {
		return ErrHeld
	}
	return nil
}

type ArrivalContinuation struct {
	Version           int            `json:"version"`
	TraversalID       string         `json:"traversal_id"`
	ActorID           string         `json:"actor_id"`
	SessionID         string         `json:"session_id"`
	SessionGeneration int64          `json:"session_generation"`
	Channel           CommandChannel `json:"channel"`
	Generation        int64          `json:"generation"`
	Head              ArrivalHead    `json:"head"`
	Cut               ArrivalCut     `json:"cut"`
	Total             int            `json:"total"`
	NextOffset        int            `json:"next_offset"`
	PageOrdinal       int            `json:"page_ordinal"`
	IssuedAt          time.Time      `json:"issued_at"`
	ExpiresAt         time.Time      `json:"expires_at"`
}

func (c ArrivalContinuation) Validate(now time.Time) error {
	if c.Version != 1 || !validID(c.TraversalID) || !validID(c.ActorID) || !validID(c.SessionID) || c.SessionGeneration < 1 || c.SessionGeneration > MaxCommandGeneration || !c.Channel.Valid() || c.Generation < 1 || c.Generation > MaxCommandGeneration || c.Head.Validate() != nil || c.Cut.Validate() != nil || c.Total < 1 || c.Total > MaxActiveOperations || c.NextOffset < 1 || c.NextOffset >= c.Total || c.PageOrdinal < 1 || c.PageOrdinal > c.NextOffset || c.NextOffset > 32*c.PageOrdinal || c.PageOrdinal >= MaxActiveOperations {
		return ErrHeld
	}
	if (c.Generation == 1) != (c.Head.Kind == "initial") {
		return ErrHeld
	}
	if !arrivalMillis(c.IssuedAt) || !arrivalMillis(c.ExpiresAt) || c.ExpiresAt.Sub(c.IssuedAt) > ArrivalTraversalBudget || !c.ExpiresAt.After(c.IssuedAt) || now.Before(c.IssuedAt) || !now.Before(c.ExpiresAt) {
		return ErrHeld
	}
	return nil
}

func arrivalMillis(t time.Time) bool {
	return !t.IsZero() && t.Location() == time.UTC && t.Equal(t.Truncate(time.Millisecond))
}

type ArrivalContinuationCodec struct {
	aead cipher.AEAD
	aad  []byte
}

func NewArrivalContinuationCodec(environment string, key []byte) (*ArrivalContinuationCodec, error) {
	if !journalName.MatchString(environment) || len(environment) > 128 || len(key) != 32 {
		return nil, ErrHeld
	}
	b, err := aes.NewCipher(append([]byte(nil), key...))
	if err != nil {
		return nil, ErrHeld
	}
	a, err := cipher.NewGCM(b)
	if err != nil {
		return nil, ErrHeld
	}
	return &ArrivalContinuationCodec{aead: a, aad: []byte("lawyerbano/arrival-continuation/v1\x00" + environment)}, nil
}

func (c *ArrivalContinuationCodec) Seal(v ArrivalContinuation, now time.Time) (string, error) {
	if c == nil || c.aead == nil || v.Validate(now) != nil {
		return "", ErrHeld
	}
	b, err := Canonical(v, 1400)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.aead.Seal(nonce, nonce, b, c.aad)
	token := base64.RawURLEncoding.EncodeToString(sealed)
	if len(token) > 2048 {
		return "", ErrHeld
	}
	return token, nil
}

func (c *ArrivalContinuationCodec) Open(token string, now time.Time) (ArrivalContinuation, error) {
	var v ArrivalContinuation
	if c == nil || c.aead == nil || len(token) == 0 || len(token) > 2048 {
		return v, ErrHeld
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || base64.RawURLEncoding.EncodeToString(b) != token || len(b) < c.aead.NonceSize()+c.aead.Overhead() {
		return v, ErrHeld
	}
	n := c.aead.NonceSize()
	plain, err := c.aead.Open(nil, b[:n], b[n:], c.aad)
	if err != nil || DecodeCanonical(plain, &v, 1400) != nil || v.Validate(now) != nil {
		return ArrivalContinuation{}, ErrHeld
	}
	return v, nil
}

type ArrivalPageProgress struct {
	Total, Offset, Items, NextOffset int
	Complete                         bool
}

func (p ArrivalPageProgress) Validate(encodedBytes int) error {
	if encodedBytes < 1 || encodedBytes > 256<<10 || p.Total < 0 || p.Total > MaxActiveOperations || p.Offset < 0 || p.Offset > p.Total || p.Items < 0 || p.Items > 32 || p.NextOffset != p.Offset+p.Items || p.NextOffset > p.Total || p.Complete != (p.NextOffset == p.Total) {
		return ErrHeld
	}
	if p.Items == 0 && (p.Total != 0 || p.Offset != 0 || !p.Complete) {
		return ErrHeld
	}
	return nil
}
