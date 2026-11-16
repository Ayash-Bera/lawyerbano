package authorization

import (
	"errors"
	"testing"
	"time"
)

var policyNow = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)

func TestStaffCatalogueReadScope(t *testing.T) {
	batchAssignment := Assignment{Scope: Scope{Kind: BatchScope, ID: "batch"}, CourseID: "course", StartsAt: policyNow}
	courseAssignment := Assignment{Scope: Scope{Kind: CourseScope, ID: "course"}, StartsAt: policyNow}
	classAssignment := Assignment{Scope: Scope{Kind: ClassScope, ID: "class"}, CourseID: "course", StartsAt: policyNow}
	for _, tc := range []struct {
		name       string
		role       Role
		assignment Assignment
		resource   Resource
		want       bool
	}{
		{"super platform inventory", SuperAdmin, Assignment{}, Resource{}, true},
		{"admin platform inventory", Admin, Assignment{}, Resource{}, true},
		{"student inventory denied", Student, batchAssignment, Resource{}, false},
		{"unassigned instructor", Instructor, Assignment{}, Resource{CourseID: "course"}, false},
		{"instructor platform denied", Instructor, courseAssignment, Resource{}, false},
		{"course assignment summary", Instructor, courseAssignment, Resource{CourseID: "course"}, true},
		{"course assignment batch", Instructor, courseAssignment, Resource{CourseID: "course", BatchID: "batch"}, true},
		{"course assignment other course", Instructor, courseAssignment, Resource{CourseID: "other", BatchID: "batch"}, false},
		{"batch assignment summary", Instructor, batchAssignment, Resource{CourseID: "course"}, true},
		{"batch assignment exact batch", Instructor, batchAssignment, Resource{CourseID: "course", BatchID: "batch"}, true},
		{"batch assignment sibling denied", Instructor, batchAssignment, Resource{CourseID: "course", BatchID: "sibling"}, false},
		{"batch assignment other course summary", Instructor, batchAssignment, Resource{CourseID: "other"}, false},
		{"batch assignment mismatched parent", Instructor, batchAssignment, Resource{CourseID: "other", BatchID: "batch"}, false},
		{"batch detail without ancestry", Instructor, batchAssignment, Resource{BatchID: "batch"}, false},
		{"class substitute summary denied", Instructor, classAssignment, Resource{CourseID: "course"}, false},
		{"class substitute batch denied", Instructor, classAssignment, Resource{CourseID: "course", BatchID: "batch", ClassID: "class"}, false},
		{"noncanonical moderator denied", "moderator", Assignment{}, Resource{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Principal{ID: "staff", Role: tc.role, Active: true, Revision: 9, Assignments: []Assignment{tc.assignment}}
			got := Authorize(p, ViewStaffCatalogue, tc.resource, policyNow)
			if got.Allowed != tc.want || got.Revision != 9 {
				t.Fatalf("decision=%+v, want allowed=%v revision=9", got, tc.want)
			}
			p.Active = false
			if Authorize(p, ViewStaffCatalogue, tc.resource, policyNow).Allowed {
				t.Fatal("inactive account allowed")
			}
		})
	}
	if Authorize(Principal{}, ViewStaffCatalogue, Resource{}, policyNow).Allowed {
		t.Fatal("public staff inventory")
	}
	if !Authorize(Principal{}, ViewCatalogue, Resource{}, time.Time{}).Allowed {
		t.Fatal("public catalogue changed")
	}
}

func TestStaffCatalogueAssignmentBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Assignment)
		want bool
	}{
		{"starts now", func(*Assignment) {}, true},
		{"starts later", func(a *Assignment) { a.StartsAt = policyNow.Add(time.Nanosecond) }, false},
		{"missing start", func(a *Assignment) { a.StartsAt = time.Time{} }, false},
		{"ends now", func(a *Assignment) { a.StartsAt = policyNow.Add(-time.Hour); a.EndsAt = policyNow }, false},
		{"ends later", func(a *Assignment) { a.EndsAt = policyNow.Add(time.Nanosecond) }, true},
		{"revoked", func(a *Assignment) { a.RevokedAt = policyNow }, false},
		{"missing batch identity", func(a *Assignment) { a.Scope.ID = "" }, false},
		{"missing parent", func(a *Assignment) { a.CourseID = "" }, false},
		{"wrong parent", func(a *Assignment) { a.CourseID = "other" }, false},
		{"platform assignment", func(a *Assignment) { a.Scope = Scope{Kind: PlatformScope} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Assignment{Scope: Scope{Kind: BatchScope, ID: "batch"}, CourseID: "course", StartsAt: policyNow}
			tc.edit(&a)
			p := Principal{ID: "teacher", Role: Instructor, Active: true, Assignments: []Assignment{a}}
			for _, resource := range []Resource{{CourseID: "course"}, {CourseID: "course", BatchID: "batch"}} {
				if got := Authorize(p, ViewStaffCatalogue, resource, policyNow); got.Allowed != tc.want {
					t.Fatalf("resource=%+v decision=%+v, want allowed=%v", resource, got, tc.want)
				}
			}
		})
	}
}

func TestStaffCatalogueReadCannotBeDelegatedOrEnableWrites(t *testing.T) {
	super := Principal{ID: "super", Role: SuperAdmin, Active: true}
	for _, role := range []Role{Admin, Instructor, Student} {
		p := Principal{ID: "staff", Role: role, Active: true}
		for _, scope := range []Scope{{Kind: PlatformScope}, {Kind: CourseScope, ID: "course"}, {Kind: BatchScope, ID: "batch"}} {
			g := Grant{Action: ViewStaffCatalogue, Scope: scope, GrantorID: "super", GranteeID: "staff", StartsAt: policyNow}
			if !errors.Is(ValidateGrant(super, p, g, policyNow), ErrInvalidGrant) {
				t.Fatalf("delegated staff catalogue to %s at %+v", role, scope)
			}
			p.Grants = []Grant{g}
			for _, resource := range []Resource{{}, {CourseID: "course"}, {CourseID: "course", BatchID: "batch"}} {
				if got := Authorize(p, ViewStaffCatalogue, resource, policyNow); got.Allowed != (role == Admin) {
					t.Fatalf("grant escaped default read scope: %+v", got)
				}
			}
		}
		p.Assignments = []Assignment{{Scope: Scope{Kind: CourseScope, ID: "course"}, StartsAt: policyNow}}
		for _, action := range []Action{ManageCourses, ManagePolicies, ManageSchedule} {
			if Authorize(p, action, Resource{CourseID: "course", BatchID: "batch"}, policyNow).Allowed {
				t.Fatalf("read scope enabled %s for %s", action, role)
			}
		}
	}
}

func TestRoleMatrix(t *testing.T) {
	resource := Resource{CourseID: "course", BatchID: "batch", ClassID: "class"}
	tests := []struct {
		action            Action
		admin, instructor bool
	}{
		{ViewStaffLists, true, false}, {ViewRoster, true, true},
		{ViewLearningState, true, true}, {ViewSchedule, true, true},
		{ViewAttendance, true, true}, {ExportContacts, false, false},
		{ExportPayments, false, false}, {ManagePermissions, false, false},
		{ManageCourses, false, false}, {ManageSchedule, false, false},
		{TeachClass, false, true}, {CreateAssignment, false, true},
		{UploadMaterial, false, true}, {GradeSubmission, false, true},
		{AskQuestion, false, false}, {ReplyQuestion, false, true},
		{ModerateQuestion, false, false}, {PublishAnnouncement, false, false},
		{ManageRecording, false, false}, {ManageRefund, false, false},
		{CorrectAttendance, false, false}, {FinalizeBatch, false, false},
		{ManageCertificate, false, false}, {ManagePolicies, false, false},
	}
	for _, tc := range tests {
		for _, role := range []Role{SuperAdmin, Admin, Instructor, Student} {
			t.Run(string(tc.action)+"/"+string(role), func(t *testing.T) {
				p := Principal{ID: "person", Role: role, Active: true, Revision: 7,
					Assignments: []Assignment{{Scope: Scope{Kind: BatchScope, ID: "batch"}, StartsAt: policyNow.Add(-time.Hour)}}}
				want := role == SuperAdmin || (role == Admin && tc.admin) || (role == Instructor && tc.instructor)
				got := Authorize(p, tc.action, resource, policyNow)
				if got.Allowed != want || got.Revision != 7 {
					t.Fatalf("got %+v, want allowed=%v revision=7", got, want)
				}
			})
		}
	}
}

func TestGrantsCannotEscapeScopeOrReservedActions(t *testing.T) {
	base := Grant{Action: GradeSubmission, Scope: Scope{Kind: BatchScope, ID: "batch"}, GrantorID: "super", GranteeID: "admin", StartsAt: policyNow.Add(-time.Hour)}
	tests := []struct {
		name   string
		role   Role
		action Action
		change func(*Grant)
		want   bool
	}{
		{"scoped admin grade", Admin, GradeSubmission, nil, true},
		{"admin moderator label explicit grade", Moderator, GradeSubmission, nil, true},
		{"other batch", Admin, GradeSubmission, func(g *Grant) { g.Scope.ID = "other" }, false},
		{"other grantee", Admin, GradeSubmission, func(g *Grant) { g.GranteeID = "other" }, false},
		{"revoked", Admin, GradeSubmission, func(g *Grant) { g.RevokedAt = policyNow }, false},
		{"expired boundary", Admin, GradeSubmission, func(g *Grant) { g.EndsAt = policyNow }, false},
		{"future", Admin, GradeSubmission, func(g *Grant) { g.StartsAt = policyNow.Add(time.Second) }, false},
		{"student injection", Student, GradeSubmission, nil, false},
		{"reserved moderation", Admin, ModerateQuestion, func(g *Grant) { g.Action = ModerateQuestion }, false},
		{"reserved refund", Admin, ManageRefund, func(g *Grant) { g.Action = ManageRefund }, false},
		{"reserved grants", Admin, ManagePermissions, func(g *Grant) { g.Action = ManagePermissions }, false},
		{"grant cannot enable teaching", Admin, TeachClass, func(g *Grant) { g.Action = TeachClass }, false},
		{"grant cannot enable instructor reply", Admin, ReplyQuestion, func(g *Grant) { g.Action = ReplyQuestion }, false},
		{"unknown scope", Admin, GradeSubmission, func(g *Grant) { g.Scope.Kind = "anything" }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := base
			if tc.change != nil {
				tc.change(&g)
			}
			got := Authorize(Principal{ID: "admin", Role: tc.role, Active: true, Grants: []Grant{g}}, tc.action, Resource{CourseID: "course", BatchID: "batch", ClassID: "class"}, policyNow)
			if got.Allowed != tc.want {
				t.Fatalf("got %+v, want allowed=%v", got, tc.want)
			}
		})
	}
}

func TestSubstituteIsClassScoped(t *testing.T) {
	p := Principal{ID: "teacher", Role: Instructor, Active: true, Assignments: []Assignment{{Scope: Scope{Kind: ClassScope, ID: "class"}, StartsAt: policyNow.Add(-time.Hour), EndsAt: policyNow.Add(time.Hour)}}}
	for _, tc := range []struct {
		action Action
		class  string
		now    time.Time
		want   bool
	}{
		{TeachClass, "class", policyNow, true}, {ViewAttendance, "class", policyNow, true},
		{ViewSchedule, "class", policyNow, true}, {TeachClass, "other", policyNow, false},
		{GradeSubmission, "class", policyNow, false}, {UploadMaterial, "class", policyNow, false},
		{ViewRoster, "class", policyNow, false}, {TeachClass, "class", policyNow.Add(time.Hour), false},
	} {
		got := Authorize(p, tc.action, Resource{CourseID: "course", BatchID: "batch", ClassID: tc.class}, tc.now)
		if got.Allowed != tc.want {
			t.Errorf("%s/%s: got %+v", tc.action, tc.class, got)
		}
	}
	p.Assignments[0].Scope = Scope{Kind: BatchScope, ID: "other"}
	if Authorize(p, TeachClass, Resource{CourseID: "course", BatchID: "batch", ClassID: "class"}, policyNow).Allowed {
		t.Fatal("cross-batch teaching allowed")
	}
}

func TestIdentityOwnershipAndDefaultDenial(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Principal
		a    Action
		r    Resource
		want bool
	}{
		{"public visitor", Principal{}, ViewCatalogue, Resource{}, true},
		{"inactive super", Principal{ID: "s", Role: SuperAdmin}, ManagePermissions, Resource{}, false},
		{"unknown action", Principal{ID: "s", Role: SuperAdmin, Active: true}, "unknown", Resource{}, false},
		{"unknown role", Principal{ID: "s", Role: "unknown", Active: true}, ViewStaffLists, Resource{}, false},
		{"own order", Principal{ID: "s", Role: Student, Active: true}, ViewOwnOrders, Resource{OwnerID: "s"}, true},
		{"other order", Principal{ID: "s", Role: Student, Active: true}, ViewOwnOrders, Resource{OwnerID: "other"}, false},
		{"entitled question", Principal{ID: "s", Role: Student, Active: true}, AskQuestion, Resource{CourseID: "c", BatchID: "b", LearningAccess: true}, true},
		{"unentitled question", Principal{ID: "s", Role: Student, Active: true}, AskQuestion, Resource{CourseID: "c", BatchID: "b"}, false},
		{"missing ancestry", Principal{ID: "s", Role: SuperAdmin, Active: true}, TeachClass, Resource{ClassID: "class"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Authorize(tc.p, tc.a, tc.r, policyNow); got.Allowed != tc.want {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestOnlySuperAdminCanCreateAllowedGrants(t *testing.T) {
	g := Grant{Action: GradeSubmission, Scope: Scope{Kind: BatchScope, ID: "batch"}, GrantorID: "issuer", GranteeID: "target", StartsAt: policyNow}
	for _, tc := range []struct {
		name           string
		issuer, target Role
		action         Action
		want           bool
	}{
		{"super grants grade", SuperAdmin, Admin, GradeSubmission, true},
		{"admin self escalation", Admin, Admin, GradeSubmission, false},
		{"instructor cannot grant", Instructor, Admin, GradeSubmission, false},
		{"student target", SuperAdmin, Student, GradeSubmission, false},
		{"reserved action", SuperAdmin, Admin, ModerateQuestion, false},
		{"instructor export", SuperAdmin, Instructor, ExportContacts, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g.Action = tc.action
			err := ValidateGrant(Principal{ID: "issuer", Role: tc.issuer, Active: true}, Principal{ID: "target", Role: tc.target, Active: true}, g, policyNow)
			if (err == nil) != tc.want {
				t.Fatalf("error=%v, want accepted=%v", err, tc.want)
			}
			if err != nil && !errors.Is(err, ErrInvalidGrant) {
				t.Fatalf("missing stable error: %v", err)
			}
		})
	}
}

func TestStudentLearningReadsRequireScopeAndEntitlement(t *testing.T) {
	p := Principal{ID: "student", Role: Student, Active: true}
	for _, tc := range []struct {
		action       Action
		owner        string
		access, want bool
	}{
		{ViewSchedule, "", true, true}, {ViewSchedule, "", false, false},
		{ViewLearningState, "student", true, true}, {ViewLearningState, "other", true, false},
		{ViewAttendance, "student", true, true}, {ViewAttendance, "other", true, false},
		{ViewAttendance, "student", false, false}, {ViewOwnGrade, "student", true, true},
		{ViewOwnGrade, "student", false, false},
	} {
		got := Authorize(p, tc.action, Resource{CourseID: "course", BatchID: "batch", OwnerID: tc.owner, LearningAccess: tc.access}, policyNow)
		if got.Allowed != tc.want {
			t.Errorf("%s owner=%q access=%v: got %+v", tc.action, tc.owner, tc.access, got)
		}
	}
}

func TestEveryReservedActionRejectsGrantInjection(t *testing.T) {
	for _, action := range []Action{ManagePermissions, ManageCourses, ManageSchedule, ModerateQuestion, ManageRecording, ManageRefund, CorrectAttendance, FinalizeBatch, ManageCertificate, ManagePolicies} {
		g := Grant{Action: action, Scope: Scope{Kind: PlatformScope}, GrantorID: "super", GranteeID: "staff", StartsAt: policyNow}
		for _, role := range []Role{Admin, Instructor, Student} {
			got := Authorize(Principal{ID: "staff", Role: role, Active: true, Grants: []Grant{g}}, action, Resource{}, policyNow)
			if got.Allowed {
				t.Errorf("reserved %s delegated to %s", action, role)
			}
		}
	}
}

func TestOnlyCanonicalStoredRolesAuthorizePrivateActions(t *testing.T) {
	for _, tc := range []struct {
		stored string
		want   bool
	}{
		{"super_admin", true}, {"admin", true}, {"instructor", true}, {"student", true},
		{"moderator", false}, {"admin/moderator", false}, {"ADMIN", false},
		{" admin", false}, {"unknown", false}, {"", false},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			p := Principal{ID: "person", Role: Role(tc.stored), Active: true}
			got := Authorize(p, ViewOwnProfile, Resource{OwnerID: "person"}, policyNow)
			if got.Allowed != tc.want {
				t.Errorf("stored role %q: got %+v, want allowed=%v", tc.stored, got, tc.want)
			}
			if tc.want {
				return
			}
			g := Grant{Action: GradeSubmission, Scope: Scope{Kind: BatchScope, ID: "batch"}, GrantorID: "super", GranteeID: "person", StartsAt: policyNow}
			if err := ValidateGrant(Principal{ID: "super", Role: SuperAdmin, Active: true}, p, g, policyNow); !errors.Is(err, ErrInvalidGrant) {
				t.Errorf("noncanonical grantee %q: got error %v", tc.stored, err)
			}
		})
	}
}
