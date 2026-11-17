package scheduling

import (
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type State string

const (
	Draft                 State = "draft"
	Provisioning          State = "provisioning"
	Scheduled             State = "scheduled"
	Live                  State = "live"
	ReconciliationPending State = "reconciliation_pending"
	Held                  State = "held"
	Canceled              State = "canceled"
	Replaced              State = "replaced"
)

type Actions struct {
	Reschedule bool `json:"reschedule"`
	Cancel     bool `json:"cancel"`
	Replace    bool `json:"replace"`
	Substitute bool `json:"substitute"`
	Reconcile  bool `json:"reconcile"`
	Join       bool `json:"join"`
	Start      bool `json:"start"`
	Teach      bool `json:"teach"`
}

type Capacity struct {
	Purchased        *int   `json:"purchased"`
	EntitledStudents *int   `json:"entitled_students"`
	StaffConnections int    `json:"staff_connections"`
	Status           string `json:"status"`
}

type Class struct {
	ID                  string     `json:"id"`
	CourseID            string     `json:"course_id"`
	BatchID             string     `json:"batch_id"`
	Title               string     `json:"title"`
	Revision            uint64     `json:"revision"`
	State               State      `json:"state"`
	StartsAt            time.Time  `json:"starts_at"`
	EndsAt              time.Time  `json:"ends_at"`
	Timezone            string     `json:"timezone"`
	ServerNow           time.Time  `json:"server_now"`
	JoinWindowStartsAt  time.Time  `json:"join_window_starts_at"`
	ActualStartedAt     *time.Time `json:"actual_started_at"`
	ActualEndedAt       *time.Time `json:"actual_ended_at"`
	HostAccountID       string     `json:"host_account_id"`
	InstructorID        string     `json:"instructor_id"`
	SubstituteID        *string    `json:"substitute_id"`
	ReplacesID          *string    `json:"replaces_id"`
	ReplacementID       *string    `json:"replacement_id"`
	TeachingState       string     `json:"teaching_state"`
	RecordingStatus     string     `json:"recording_status"`
	RecordingEvidenceAt *time.Time `json:"recording_evidence_at"`
	Blockers            []string   `json:"blockers"`
	Capacity            Capacity   `json:"capacity"`
	LastOperationID     *string    `json:"last_operation_id"`
	OperationStatus     string     `json:"operation_status"`
	AllowedActions      Actions    `json:"allowed_actions"`
}

type ClassPage struct {
	Classes    []Class `json:"classes"`
	NextCursor *string `json:"next_cursor"`
}

type ClassFilter struct {
	BatchID string
	From    time.Time
	To      time.Time
	Cursor  string
	Limit   int
}

type HostAccount struct {
	ID               string     `json:"id"`
	AccountID        string     `json:"account_id"`
	Label            string     `json:"label"`
	Revision         uint64     `json:"revision"`
	Enabled          bool       `json:"enabled"`
	Status           string     `json:"status"`
	Capacity         *int       `json:"capacity"`
	CloudRecording   *bool      `json:"cloud_recording"`
	RecordingConsent *bool      `json:"recording_consent"`
	StorageAvailable *bool      `json:"storage_available"`
	VerifiedAt       *time.Time `json:"verified_at"`
	LastOperationID  *string    `json:"last_operation_id"`
	OperationStatus  string     `json:"operation_status"`
}

type HostPage struct {
	Hosts      []HostAccount `json:"hosts"`
	NextCursor *string       `json:"next_cursor"`
}

type HostChange struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	AccountID        string `json:"account_id"`
	ProviderUserID   string `json:"provider_user_id"`
	Label            string `json:"label"`
	Enabled          bool   `json:"enabled"`
	Reason           string `json:"reason"`
}

type Proposal struct {
	Title         string    `json:"title"`
	StartsAt      time.Time `json:"starts_at"`
	EndsAt        time.Time `json:"ends_at"`
	HostAccountID string    `json:"host_account_id"`
	InstructorID  string    `json:"instructor_id"`
	SubstituteID  *string   `json:"substitute_id"`
}

type CreateRequest struct {
	Proposal
	Reason string `json:"reason"`
}

type RescheduleRequest struct {
	Proposal
	ExpectedRevision uint64 `json:"expected_revision"`
	Reason           string `json:"reason"`
}

type SubstituteRequest struct {
	ExpectedRevision uint64    `json:"expected_revision"`
	SubstituteID     *string   `json:"substitute_id"`
	EffectiveFrom    time.Time `json:"effective_from"`
	EffectiveUntil   time.Time `json:"effective_until"`
	Reason           string    `json:"reason"`
}

type ReplaceRequest struct {
	Proposal
	ExpectedRevision uint64 `json:"expected_revision"`
	Reason           string `json:"reason"`
}

type Change struct {
	OperationID      string
	Kind             string
	ClassID          string
	BatchID          string
	ExpectedRevision uint64
	Proposal         Proposal
	EffectiveFrom    time.Time
	EffectiveUntil   time.Time
	Reason           string
}

type Reservation struct {
	ClassID       string
	ClassRevision uint64
	HostAccountID string
	InstructorID  string
	StartsAt      time.Time
	EndsAt        time.Time
}

type Work struct {
	OperationID             string
	MutationOperationID     string
	ClassID                 string
	ClassRevision           uint64
	Kind                    string
	Authority               live.Authority
	Proposal                Proposal
	ProviderOwnerID         string
	ProviderInstructorID    string
	ProviderSubstituteID    string
	ProviderAccountID       string
	ProviderMeetingID       string
	CorrelationID           string
	Dispatched              bool
	Reconciliation          bool
	DispatchRecovery        bool `json:"DispatchRecovery,omitempty"`
	ProviderInstructorEmail string
	ProviderSubstituteEmail string
	EffectiveFrom           time.Time
	EffectiveUntil          time.Time
}
