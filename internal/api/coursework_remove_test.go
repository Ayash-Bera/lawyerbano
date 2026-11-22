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

func TestCourseworkMountedRemoveBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, role, body string
		csrf             bool
		status           int
	}{
		{"current staff", "instructor", `{"expected_revision":2}`, true, 200},
		{"student", "student", `{"expected_revision":2}`, true, 403},
		{"missing csrf", "instructor", `{"expected_revision":2}`, false, 403},
		{"zero revision", "instructor", `{"expected_revision":0}`, true, 422},
		{"extra resource", "instructor", `{"expected_revision":2,"batch_id":"override"}`, true, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &courseworkRemoveRepository{}
			auth := &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}
			accounts := &accountsFixture{account: models.Account{ID: scheduleOther, Role: tc.role, ProfileComplete: true, EmailVerified: true}}
			router := chi.NewRouter()
			router.Use(requestID)
			(&CourseworkOptions{Enabled: true, Repository: repo}).Mount(router, &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: scheduleOrigin})
			response := liveHTTPRequest(router, "POST", "/v1/materials/"+scheduleID+"/remove", tc.body, func(r *http.Request) {
				if !tc.csrf {
					r.Header.Del("X-CSRF-Token")
				}
			})
			liveHTTPResponse(t, response, tc.status)
			if tc.status == 200 && (repo.calls != 1 || repo.session.ID != scheduleFourth || repo.material != scheduleID || repo.key != scheduleKey || repo.revision != 2) {
				t.Fatal("removal lost original mutation binding")
			}
			if tc.status != 200 && repo.calls != 0 {
				t.Fatal("invalid removal reached repository")
			}
		})
	}
}

type courseworkRemoveRepository struct {
	courseworkHTTPRepository
	material string
	revision uint64
}

func (r *courseworkRemoveRepository) RemoveMaterial(_ context.Context, session identity.Session, material, key string, revision uint64) (coursework.Operation, error) {
	r.calls++
	r.session, r.material, r.key, r.revision = session, material, key, revision
	return coursework.Operation{ID: key, MaterialID: material, BatchID: scheduleFourth, Status: "confirmed", Revision: revision + 1}, nil
}
