package live

import (
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
)

var (
	ErrValidation          = checkout.ErrValidation
	ErrConflict            = checkout.ErrConflict
	ErrNotFound            = checkout.ErrNotFound
	ErrRecovery            = checkout.ErrRecovery
	ErrUnavailable         = checkout.ErrUnavailable
	ErrProviderUncertain   = errors.New("live provider outcome uncertain")
	ErrPermitExpired       = errors.New("live permit expired")
	ErrPermitConsumed      = errors.New("live permit consumed")
	ErrRegistrationPending = errors.New("live registration pending")
	ErrJoinUnavailable     = errors.New("live join unavailable")
)

const (
	PermitLifetime    = 60 * time.Second
	SDKTokenLifetime  = 1800 * time.Second
	StudentEarlyEntry = 15 * time.Minute
	MaximumPageSize   = 100
)

type Operation struct {
	OperationID  string  `json:"operation_id"`
	Kind         string  `json:"kind"`
	Status       string  `json:"status"`
	ResourceID   *string `json:"resource_id"`
	ResourceKind *string `json:"resource_kind"`
	ErrorCode    *string `json:"error_code"`
}

type RevisionRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
}

type ReasonRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Reason           string `json:"reason"`
}

type PermitRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Purpose          string `json:"purpose"`
}

type Permit struct {
	ID            string    `json:"id"`
	ClassID       string    `json:"class_id"`
	ClassRevision uint64    `json:"class_revision"`
	Purpose       string    `json:"purpose"`
	Status        string    `json:"status"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// Only the final authorized redemption response may contain these credentials.
type JoinCredentials struct {
	ClassID            string    `json:"class_id"`
	ClassRevision      uint64    `json:"class_revision"`
	Role               string    `json:"role"`
	MeetingNumber      string    `json:"meeting_number"`
	SDKKey             string    `json:"sdk_key"`
	Signature          string    `json:"signature"`
	Password           string    `json:"password"`
	UserName           string    `json:"user_name"`
	UserEmail          string    `json:"user_email"`
	RegistrantToken    *string   `json:"registrant_token"`
	ZAK                *string   `json:"zak"`
	ExpiresAt          time.Time `json:"expires_at"`
	RegistrationStatus string    `json:"registration_status"`
}

type TeachingRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Action           string `json:"action"`
	Reason           string `json:"reason"`
}

type TeachingBoundary struct {
	ID            string    `json:"id"`
	ClassID       string    `json:"class_id"`
	ClassRevision uint64    `json:"class_revision"`
	ActorID       string    `json:"actor_id"`
	Action        string    `json:"action"`
	OccurredAt    time.Time `json:"occurred_at"`
	Reason        string    `json:"reason"`
}

type Incident struct {
	ID            string     `json:"id"`
	ClassID       string     `json:"class_id"`
	ClassRevision uint64     `json:"class_revision"`
	Code          string     `json:"code"`
	Status        string     `json:"status"`
	OccurredAt    time.Time  `json:"occurred_at"`
	ResolvedAt    *time.Time `json:"resolved_at"`
}

type Participant struct {
	ID            string  `json:"id"`
	ClassID       string  `json:"class_id"`
	OccurrenceID  string  `json:"occurrence_id"`
	AccountID     *string `json:"account_id"`
	BindingStatus string  `json:"binding_status"`
	Connected     bool    `json:"connected"`
	RemovalStatus string  `json:"removal_status"`
}

type RemovalRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	ParticipantID    string `json:"participant_id"`
	Reason           string `json:"reason"`
}

type RemovalEvidence struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	ParticipantID    string `json:"participant_id"`
	Outcome          string `json:"outcome"`
}

type RemovalAuthorization struct {
	ClassID       string    `json:"class_id"`
	ClassRevision uint64    `json:"class_revision"`
	ParticipantID string    `json:"participant_id"`
	OperationID   string    `json:"operation_id"`
	OccurrenceID  string    `json:"occurrence_id"`
	SDKUserID     int       `json:"sdk_user_id"`
	ExpiresAt     time.Time `json:"expires_at"`
}

type ClassActivity struct {
	ClassID         string             `json:"class_id"`
	ClassRevision   uint64             `json:"class_revision"`
	TeachingState   string             `json:"teaching_state"`
	RecordingStatus string             `json:"recording_status"`
	Boundaries      []TeachingBoundary `json:"boundaries"`
	Participants    []Participant      `json:"participants"`
	Incidents       []Incident         `json:"incidents"`
}

// Semantic authority survives harmless security-cache refreshes.
type Authority struct {
	AccountID     string
	Issuer        string
	Subject       string
	PasswordReset string
}

type SDKClaims struct {
	MeetingNumber string
	Role          int
	IssuedAt      time.Time
}

type SDKToken struct {
	Value     string
	Key       string
	ExpiresAt time.Time
}
