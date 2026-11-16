// Package authorization evaluates trusted, current role and scope snapshots.
// Callers resolve resource ancestry and serialize mutations with revocation.
package authorization

import (
	"errors"
	"time"
)

type Role string

const (
	SuperAdmin Role = "super_admin"
	Admin      Role = "admin"
	Moderator  Role = Admin // Display label, not a separate stored role.
	Instructor Role = "instructor"
	Student    Role = "student"
)

type Action string

const (
	ViewCatalogue       Action = "catalogue.view"
	ViewStaffCatalogue  Action = "catalogue.staff_view"
	ViewStaffLists      Action = "staff_lists.view"
	ViewRoster          Action = "roster.view"
	ViewLearningState   Action = "learning_state.view"
	ViewSchedule        Action = "schedule.view"
	ViewAttendance      Action = "attendance.view"
	ExportContacts      Action = "contacts.export"
	ExportPayments      Action = "payments.export"
	ManagePermissions   Action = "permissions.manage"
	ManageCourses       Action = "courses.manage"
	ManageSchedule      Action = "schedule.manage"
	TeachClass          Action = "class.teach"
	CreateAssignment    Action = "assignment.create"
	UploadMaterial      Action = "material.upload"
	GradeSubmission     Action = "submission.grade"
	AskQuestion         Action = "question.ask"
	ReplyQuestion       Action = "question.reply"
	ModerateQuestion    Action = "question.moderate"
	PublishAnnouncement Action = "announcement.publish"
	ManageRecording     Action = "recording.manage"
	ManageRefund        Action = "refund.manage"
	CorrectAttendance   Action = "attendance.correct"
	FinalizeBatch       Action = "batch.finalize"
	ManageCertificate   Action = "certificate.manage"
	ManagePolicies      Action = "policies.manage"
	ViewOwnProfile      Action = "profile.view_own"
	ViewOwnOrders       Action = "orders.view_own"
	RequestRefund       Action = "refund.request_own"
	ViewOwnGrade        Action = "grade.view_own"
)

type ScopeKind string

const (
	PlatformScope ScopeKind = "platform"
	CourseScope   ScopeKind = "course"
	BatchScope    ScopeKind = "batch"
	ClassScope    ScopeKind = "class"
)

type Scope struct {
	Kind ScopeKind
	ID   string
}

type Grant struct {
	Action                      Action
	Scope                       Scope
	GrantorID, GranteeID        string
	StartsAt, EndsAt, RevokedAt time.Time
}

type Assignment struct {
	Scope Scope
	// CourseID binds a batch assignment to its parent for staff catalogue reads.
	CourseID                    string
	StartsAt, EndsAt, RevokedAt time.Time
}

type Principal struct {
	ID          string
	Role        Role
	Active      bool
	Revision    uint64
	Grants      []Grant
	Assignments []Assignment
}

// Resource fields come from server lookups, including canonical learning access.
type Resource struct {
	CourseID, BatchID, ClassID, OwnerID string
	LearningAccess                      bool
}

type Decision struct {
	Allowed  bool
	Reason   string
	Revision uint64
}

var ErrInvalidGrant = errors.New("invalid permission grant")

type rule uint16

const (
	public rule = 1 << iota
	owned
	adminRead
	batchInstructor
	classInstructor
	grantAdmin
	grantInstructor
	studentQuestion
	studentRead
	studentOwnRead
	catalogueInstructor
)

var rules = map[Action]rule{
	ViewCatalogue:      public,
	ViewStaffCatalogue: adminRead | catalogueInstructor,
	ViewStaffLists:     adminRead,
	ViewRoster:         adminRead | batchInstructor,
	ViewLearningState:  adminRead | batchInstructor | studentOwnRead,
	ViewSchedule:       adminRead | batchInstructor | classInstructor | studentRead,
	ViewAttendance:     adminRead | batchInstructor | classInstructor | studentOwnRead,
	ExportContacts:     grantAdmin | grantInstructor,
	ExportPayments:     grantAdmin | grantInstructor,
	ManagePermissions:  0, ManageCourses: 0, ManageSchedule: 0,
	TeachClass:          batchInstructor | classInstructor,
	CreateAssignment:    batchInstructor | grantAdmin,
	UploadMaterial:      batchInstructor | grantAdmin,
	GradeSubmission:     batchInstructor | grantAdmin,
	AskQuestion:         studentQuestion,
	ReplyQuestion:       batchInstructor,
	ModerateQuestion:    0,
	PublishAnnouncement: grantAdmin,
	ManageRecording:     0, ManageRefund: 0, CorrectAttendance: 0,
	FinalizeBatch: 0, ManageCertificate: 0, ManagePolicies: 0,
	ViewOwnProfile: owned, ViewOwnOrders: owned, RequestRefund: owned,
	ViewOwnGrade: owned,
}

func Authorize(p Principal, action Action, resource Resource, now time.Time) Decision {
	d := Decision{Reason: "forbidden", Revision: p.Revision}
	r, known := rules[action]
	if !known {
		return d
	}
	allow := func() Decision { d.Allowed = true; d.Reason = "allowed"; return d }
	if r&public != 0 {
		return allow()
	}
	if !p.Active || p.ID == "" || !knownRole(p.Role) || now.IsZero() {
		return d
	}
	if resource.ClassID != "" && resource.BatchID == "" || resource.BatchID != "" && resource.CourseID == "" {
		return d
	}
	if r&owned != 0 {
		if resource.OwnerID == p.ID && (action != ViewOwnGrade || resource.LearningAccess) {
			return allow()
		}
		return d
	}
	if p.Role == SuperAdmin {
		return allow()
	}
	if p.Role == Admin && r&adminRead != 0 {
		return allow()
	}
	if p.Role == Student && r&studentQuestion != 0 && resource.BatchID != "" && resource.LearningAccess {
		return allow()
	}
	if p.Role == Student && resource.BatchID != "" && resource.LearningAccess {
		if r&studentRead != 0 || (r&studentOwnRead != 0 && resource.OwnerID == p.ID) {
			return allow()
		}
	}
	if p.Role == Instructor {
		for _, a := range p.Assignments {
			if !activeWindow(a.StartsAt, a.EndsAt, a.RevokedAt, now) {
				continue
			}
			if r&catalogueInstructor != 0 && matchesStaffCatalogue(a, resource) {
				return allow()
			}
			if a.Scope.Kind == BatchScope && r&batchInstructor != 0 && matches(a.Scope, resource) {
				return allow()
			}
			if a.Scope.Kind == ClassScope && r&classInstructor != 0 && matches(a.Scope, resource) {
				return allow()
			}
		}
	}
	for _, g := range p.Grants {
		if g.Action != action || g.GranteeID != p.ID || g.GrantorID == "" || !delegable(p.Role, r, g.Scope) {
			continue
		}
		if activeWindow(g.StartsAt, g.EndsAt, g.RevokedAt, now) && matches(g.Scope, resource) {
			return allow()
		}
	}
	return d
}

func ValidateGrant(grantor, grantee Principal, grant Grant, now time.Time) error {
	r, known := rules[grant.Action]
	if !known || !grantor.Active || grantor.Role != SuperAdmin || grantor.ID == "" || !grantee.Active || grantee.ID == "" || now.IsZero() {
		return ErrInvalidGrant
	}
	if grant.GrantorID != grantor.ID || grant.GranteeID != grantee.ID || !delegable(grantee.Role, r, grant.Scope) {
		return ErrInvalidGrant
	}
	if grant.StartsAt.IsZero() || !grant.RevokedAt.IsZero() || (!grant.EndsAt.IsZero() && (!grant.EndsAt.After(grant.StartsAt) || !now.Before(grant.EndsAt))) {
		return ErrInvalidGrant
	}
	return nil
}

func knownRole(role Role) bool {
	return role == SuperAdmin || role == Admin || role == Instructor || role == Student
}

func delegable(role Role, r rule, scope Scope) bool {
	if scope.Kind == PlatformScope {
		if scope.ID != "" || role == Instructor {
			return false
		}
	} else if (scope.Kind != CourseScope && scope.Kind != BatchScope) || scope.ID == "" {
		return false
	}
	return (role == Admin && r&grantAdmin != 0) || (role == Instructor && r&grantInstructor != 0)
}

func activeWindow(start, end, revoked, now time.Time) bool {
	return !start.IsZero() && !now.Before(start) && revoked.IsZero() && (end.IsZero() || (end.After(start) && now.Before(end)))
}

func matchesStaffCatalogue(a Assignment, resource Resource) bool {
	if resource.CourseID == "" {
		return false
	}
	switch a.Scope.Kind {
	case CourseScope:
		return matches(a.Scope, resource)
	case BatchScope:
		return a.Scope.ID != "" && a.CourseID == resource.CourseID &&
			(resource.BatchID == "" || a.Scope.ID == resource.BatchID)
	default:
		return false
	}
}

func matches(scope Scope, resource Resource) bool {
	switch scope.Kind {
	case PlatformScope:
		return scope.ID == ""
	case CourseScope:
		return scope.ID != "" && scope.ID == resource.CourseID
	case BatchScope:
		return scope.ID != "" && scope.ID == resource.BatchID
	case ClassScope:
		return scope.ID != "" && scope.ID == resource.ClassID
	default:
		return false
	}
}
