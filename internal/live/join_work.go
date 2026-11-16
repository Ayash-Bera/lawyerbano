package live

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

// Private repository facts contain identity bindings but never SDK credentials.
type CredentialWork struct {
	PermitID, ClassID, SessionID, AccountID      string
	ClassRevision                                uint64
	Purpose                                      string
	Authority                                    Authority
	ProviderAccountID, MeetingID, ProviderUserID string
	RegistrantID, Email, DisplayName             string
	ExpectedMeeting                              MeetingSpec
	AlternativeHostEmails                        []string
	PermitExpiresAt, ConsumedAt                  time.Time
}

type RegistrationWork struct {
	OperationID, MutationOperationID, ClassID, AccountID, SessionID string
	ClassRevision                                                   uint64
	Authority                                                       Authority
	ProviderAccountID, MeetingID                                    string
	Email, FirstName, LastName                                      string
	RegistrantID                                                    string
	Action                                                          string
	Dispatched                                                      bool
	Reconciliation                                                  bool
	ExpectedMeeting                                                 MeetingSpec
	AlternativeHostEmails                                           []string
}

// A provider token is deliberately absent from the persisted observation.
type RegistrationResult struct {
	Outcome, ReasonCode, RegistrantID, Email, Status string
	ObservedAt                                       time.Time
}

type CredentialRepository interface {
	ConsumePermit(context.Context, identity.Session, string) (CredentialWork, error)
	LoadConsumedPermit(context.Context, identity.Session, string) (CredentialWork, error)
}

type CredentialProvider interface {
	ReadHost(context.Context, string) (HostFacts, error)
	ReadMeeting(context.Context, string) (MeetingSnapshot, error)
	ReadRegistrant(context.Context, string, string) (Registrant, error)
	ReadZAK(context.Context, string) (StartCredential, error)
}

type CredentialSigner interface {
	Sign(SDKClaims) (SDKToken, error)
}

type RegistrationRepository interface {
	LoadRegistrationWork(context.Context, string) (RegistrationWork, error)
	ClaimRegistrationDispatch(context.Context, string) (RegistrationWork, bool, error)
	RecordRegistrationResult(context.Context, string, RegistrationResult) error
}

type RegistrationProvider interface {
	ReadMeeting(context.Context, string) (MeetingSnapshot, error)
	CreateRegistrant(context.Context, RegistrationSpec) (Registrant, error)
	ReadRegistrant(context.Context, string, string) (Registrant, error)
	ListRegistrants(context.Context, string, string, string) (RegistrantPage, error)
	SetRegistrantStatus(context.Context, string, string, string, string) error
}
