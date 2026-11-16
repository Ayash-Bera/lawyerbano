package live

import (
	"context"
	"time"
)

// Provider responses are private evidence, not browser DTOs or durable credentials.
type HostFacts struct {
	UserID, AccountID, Email                         string
	Active, Licensed                                 bool
	Capacity                                         *int
	CloudRecording, AutomaticCloudRecording          *bool
	ParticipantNotice, HostConfirmation, VoiceNotice *bool
	ObservedAt                                       time.Time
}

type MeetingSpec struct {
	OwnerID          string
	Topic            string
	Correlation      string
	StartsAt         time.Time
	DurationMinutes  int
	AlternativeHosts []string
}

type MeetingSettings struct {
	UsePMI                       *bool
	JoinBeforeHost               *bool
	ApprovalType                 *int
	AutoRecording                *string
	AlternativeHosts             []string
	RegistrantNotifications      *bool
	RegistrantConfirmation       *bool
	AlternativeHostNotifications *bool
}

type MeetingSnapshot struct {
	ID, UUID, OwnerID, Topic, Correlation, Status, Timezone string
	Type                                                    int
	StartsAt                                                time.Time
	DurationMinutes                                         int
	Settings                                                MeetingSettings
	Password                                                string `json:"-"`
	ObservedAt                                              time.Time
}

type MeetingPage struct {
	Meetings      []MeetingSnapshot
	NextPageToken string
	Terminal      bool
}

type RegistrationSpec struct {
	MeetingID, Email, FirstName, LastName string
}

type Registrant struct {
	MeetingID, ID, Email, FirstName, LastName, Status string
	Token                                             string `json:"-"`
	ObservedAt                                        time.Time
}

type RegistrantPage struct {
	Registrants   []Registrant
	NextPageToken string
	Terminal      bool
}

type StartCredential struct {
	UserID     string
	Value      string `json:"-"`
	ObservedAt time.Time
}

type ParticipantObservation struct {
	OccurrenceID, UserID, RegistrantID, ParticipantUUID, Email string
	JoinedAt, LeftAt                                           *time.Time
}

type ParticipantPage struct {
	Participants  []ParticipantObservation
	NextPageToken string
	Terminal      bool
}

type Provider interface {
	ReadHost(context.Context, string) (HostFacts, error)
	CreateMeeting(context.Context, MeetingSpec) (MeetingSnapshot, error)
	UpdateMeeting(context.Context, string, MeetingSpec) error
	DeleteMeeting(context.Context, string) error
	ReadMeeting(context.Context, string) (MeetingSnapshot, error)
	ListMeetings(context.Context, string, string) (MeetingPage, error)
	CreateRegistrant(context.Context, RegistrationSpec) (Registrant, error)
	ReadRegistrant(context.Context, string, string) (Registrant, error)
	ListRegistrants(context.Context, string, string, string) (RegistrantPage, error)
	SetRegistrantStatus(context.Context, string, string, string, string) error
	ReadZAK(context.Context, string) (StartCredential, error)
	ReadParticipants(context.Context, string, string) (ParticipantPage, error)
}

// A dispatched mutation error requires reconciliation, even if a read could retry.
type ProviderError struct {
	HTTPStatus     int
	ProviderCode   int
	RetryAfter     time.Duration
	RetryableRead  bool
	OutcomeUnknown bool
}

func (e *ProviderError) Error() string { return "live provider request unavailable" }

func (e *ProviderError) Unwrap() error {
	if e != nil && e.OutcomeUnknown {
		return ErrProviderUncertain
	}
	return ErrUnavailable
}
