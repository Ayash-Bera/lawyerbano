package scheduling

import (
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const HostEvidenceLifetime = 15 * time.Minute

type HostReadiness struct {
	ExpectedRevision  uint64    `json:"expected_revision"`
	PurchasedCapacity int       `json:"purchased_capacity"`
	StorageAvailable  bool      `json:"storage_available"`
	ObservedAt        time.Time `json:"observed_at"`
	ApprovalReference string    `json:"approval_reference"`
	Reason            string    `json:"reason"`
}

type HostCheck struct {
	OperationID       string
	HostID            string
	HostRevision      uint64
	ProviderAccountID string
	ProviderUserID    string
	Authority         live.Authority
}

// Unknown outcomes retain every unresolved reservation.
type Result struct {
	Outcome    string
	Meeting    live.MeetingSnapshot
	ObservedAt time.Time
	ReasonCode string
}

type ClassAccess struct {
	Class                   Class
	ProviderMeetingID       string
	ProviderOccurrenceID    string
	ProviderOwnerID         string
	ProviderInstructorID    string
	ProviderSubstituteID    string
	ProviderInstructorEmail string
	ProviderSubstituteEmail string
	SubstituteFrom          time.Time
	SubstituteUntil         time.Time
	RequestOperationID      string
}
