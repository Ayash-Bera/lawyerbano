package api

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
)

type SchedulingRepository interface {
	CheckHistory(context.Context) error
	Operation(context.Context, identity.Session, string) (live.Operation, error)
	Hosts(context.Context, identity.Session, string, int) (scheduling.HostPage, error)
	Host(context.Context, identity.Session, string) (scheduling.HostAccount, error)
	ChangeHost(context.Context, identity.Session, string, string, scheduling.HostChange) (live.Operation, error)
	SetHostReadiness(context.Context, identity.Session, string, string, scheduling.HostReadiness) (live.Operation, error)
	ScheduleChange(context.Context, identity.Session, scheduling.Change) (live.Operation, error)
	StaffClasses(context.Context, identity.Session, scheduling.ClassFilter) (scheduling.ClassPage, error)
	StaffClass(context.Context, identity.Session, string) (scheduling.Class, error)
	Classes(context.Context, identity.Session, scheduling.ClassFilter) (scheduling.ClassPage, error)
	Class(context.Context, identity.Session, string) (scheduling.Class, error)
}

type SchedulingOptions struct {
	Enabled    bool
	Repository SchedulingRepository
}

type LiveRepository interface {
	CheckHistory(context.Context) error
	Operation(context.Context, identity.Session, string) (live.Operation, error)
	IssuePermit(context.Context, identity.Session, string, string, live.PermitRequest) (live.Permit, error)
	Permit(context.Context, identity.Session, string) (live.Permit, error)
	LoadConsumedPermit(context.Context, identity.Session, string) (live.CredentialWork, error)
	Activity(context.Context, identity.Session, string) (live.ClassActivity, error)
	ChangeTeaching(context.Context, identity.Session, string, string, live.TeachingRequest) (live.Operation, error)
	RequestRemoval(context.Context, identity.Session, string, string, live.RemovalRequest) (live.Operation, error)
	AuthorizeRemoval(context.Context, identity.Session, string, string) (live.RemovalAuthorization, error)
	RecordRemovalEvidence(context.Context, identity.Session, string, string, string, live.RemovalEvidence) (live.Operation, error)
}

type LiveRedeemer interface {
	Redeem(context.Context, identity.Session, string) (live.JoinCredentials, error)
}

type LiveOptions struct {
	Enabled      bool
	Repository   LiveRepository
	Credentials  LiveRedeemer
	releaseReady func() bool
}

const (
	staffClassesPath             = "/v1/staff/classes"
	staffClassPath               = "/v1/staff/classes/{id}"
	staffCreateClassPath         = "/v1/staff/batches/{batch_id}/classes"
	staffClassActionPath         = "/v1/staff/classes/{id}/{action}"
	staffHostsPath               = "/v1/staff/live-hosts"
	staffHostPath                = "/v1/staff/live-hosts/{id}"
	staffHostReadinessPath       = "/v1/staff/live-hosts/{id}/readiness"
	classesPath                  = "/v1/classes"
	classPath                    = "/v1/classes/{id}"
	liveOperationPath            = "/v1/live/operations/{key}"
	liveIssuePermitPath          = "/v1/classes/{id}/permits"
	livePermitPath               = "/v1/live/permits/{id}"
	liveRedeemPermitPath         = "/v1/live/permits/{id}/redeem"
	liveActivityPath             = "/v1/classes/{id}/activity"
	liveTeachingPath             = "/v1/classes/{id}/teaching"
	liveRemovalsPath             = "/v1/classes/{id}/removals"
	liveRemovalAuthorizationPath = "/v1/classes/{id}/removals/{key}/authorize"
	liveRemovalEvidencePath      = "/v1/classes/{id}/removals/{key}/evidence"
)
