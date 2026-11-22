package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
)

func TestCourseworkAssignmentMutationBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, role, path, body string
		csrf                   bool
		status                 int
	}{
		{"create", "instructor", "/v1/batches/" + scheduleID + "/assignments", `{"expected_revision":0,"title":"Exercise","instructions":"Explain.","opens_at":"2026-01-01T00:00:00Z","due_at":"2026-01-02T00:00:00Z","maximum_marks":"12.3456"}`, true, 201},
		{"learner create", "student", "/v1/batches/" + scheduleID + "/assignments", `{}`, true, 403},
		{"no csrf", "instructor", "/v1/assignments/" + scheduleID + "/publish", `{"expected_revision":1}`, false, 403},
		{"publish", "instructor", "/v1/assignments/" + scheduleID + "/publish", `{"expected_revision":1}`, true, 200},
		{"foreign body", "instructor", "/v1/assignments/" + scheduleID + "/publish", `{"expected_revision":1,"batch_id":"override"}`, true, 422},
		{"instructor reopen", "instructor", "/v1/assignments/" + scheduleID + "/reopen", `{}`, true, 403},
		{"admin reopen", "admin", "/v1/assignments/" + scheduleID + "/reopen", `{}`, true, 403},
		{"reopen", "super_admin", "/v1/assignments/" + scheduleID + "/reopen", `{"expected_revision":2,"opens_at":"2026-01-02T00:00:00Z","due_at":"2026-01-03T00:00:00Z","reason":"New replacement window"}`, true, 200},
		{"floating marks", "instructor", "/v1/batches/" + scheduleID + "/assignments", `{"expected_revision":0,"title":"Exercise","instructions":"Explain.","opens_at":"2026-01-01T00:00:00Z","due_at":"2026-01-02T00:00:00Z","maximum_marks":12.3456}`, true, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &assignmentHTTPRepository{}
			auth := &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}
			accounts := &accountsFixture{account: models.Account{ID: scheduleOther, Role: tc.role, ProfileComplete: true, EmailVerified: true}}
			router := chi.NewRouter()
			router.Use(requestID)
			(&CourseworkOptions{Enabled: true, Repository: repo}).Mount(router, &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: scheduleOrigin})
			response := liveHTTPRequest(router, "POST", tc.path, tc.body, func(r *http.Request) {
				if !tc.csrf {
					r.Header.Del("X-CSRF-Token")
				}
			})
			liveHTTPResponse(t, response, tc.status)
			if tc.status < 300 && (repo.calls != 1 || repo.session.ID != scheduleFourth || repo.target != scheduleID || repo.key != scheduleKey) {
				t.Fatal("assignment binding lost")
			}
			if tc.status >= 300 && repo.calls != 0 {
				t.Fatal("invalid assignment mutation reached repository")
			}
		})
	}
}

type assignmentHTTPRepository struct {
	courseworkHTTPRepository
	coursework.AssignmentRepository
	target string
}

func (r *assignmentHTTPRepository) operation(session identity.Session, target, key string, revision uint64) coursework.AssignmentOperation {
	r.calls++
	r.session, r.target, r.key = session, target, key
	return coursework.AssignmentOperation{ID: key, AssignmentID: target, BatchID: scheduleFourth, Status: "confirmed", Revision: revision + 1}
}
func (r *assignmentHTTPRepository) CreateAssignment(_ context.Context, session identity.Session, target, key string, input coursework.AssignmentInput) (coursework.AssignmentOperation, error) {
	return r.operation(session, target, key, input.ExpectedRevision), nil
}
func (r *assignmentHTTPRepository) PublishAssignment(_ context.Context, session identity.Session, target, key string, revision uint64) (coursework.AssignmentOperation, error) {
	return r.operation(session, target, key, revision), nil
}
func (r *assignmentHTTPRepository) ReopenAssignment(_ context.Context, session identity.Session, target, key string, input coursework.ReopenInput) (coursework.AssignmentOperation, error) {
	return r.operation(session, target, key, input.ExpectedRevision), nil
}
