package api

import (
	"context"
	"fmt"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
	"net/http"
	"testing"
)

type courseworkHTTPRepository struct {
	coursework.Repository
	calls      int
	err        error
	session    identity.Session
	batch, key string
	input      coursework.MaterialInput
}

func (f *courseworkHTTPRepository) Materials(context.Context, identity.Session, string, string, int) (coursework.MaterialPage, error) {
	f.calls++
	return coursework.MaterialPage{}, f.err
}

func TestCourseworkMissingEnrollmentIsNotFound(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{checkout.ErrNotFound, 404},
		{fmt.Errorf("current batch enrollment: %w", checkout.ErrNotFound), 404},
		{coursework.ErrUnavailable, 503},
	} {
		repo := &courseworkHTTPRepository{err: tc.err}
		router := chi.NewRouter()
		router.Use(requestID)
		auth := &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}
		accounts := &accountsFixture{account: models.Account{ID: scheduleOther, Role: "student", ProfileComplete: true, EmailVerified: true}}
		(&CourseworkOptions{Enabled: true, Repository: repo}).Mount(router, &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: scheduleOrigin})
		response := liveHTTPRequest(router, "GET", "/v1/batches/"+scheduleID+"/materials", "")
		liveHTTPResponse(t, response, tc.status)
		if repo.calls != 1 {
			t.Fatal("request did not reach current enrollment check")
		}
	}
}

func (f *courseworkHTTPRepository) CreateMaterial(_ context.Context, s identity.Session, batch, key string, input coursework.MaterialInput) (coursework.Operation, error) {
	f.calls++
	f.session = s
	f.batch = batch
	f.key = key
	f.input = input
	return coursework.Operation{ID: key, Status: "confirmed", BatchID: batch, MaterialID: key, Revision: 1}, f.err
}
func TestCourseworkMountedDraftBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		enabled    bool
		role       string
		change     func(*http.Request)
		status     int
		calls      int
	}{
		{name: "create", body: `{"expected_revision":0,"title":"Reading","description":"Chapter two"}`, enabled: true, role: "instructor", status: 201, calls: 1},
		{name: "disabled", body: `{"expected_revision":0,"title":"Reading","description":""}`, role: "instructor", status: 503},
		{name: "learner", body: `{"expected_revision":0,"title":"Reading","description":""}`, enabled: true, role: "student", status: 403},
		{name: "csrf", body: `{"expected_revision":0,"title":"Reading","description":""}`, enabled: true, role: "instructor", change: func(r *http.Request) { r.Header.Del("X-CSRF-Token") }, status: 403},
		{name: "missing key", body: `{"expected_revision":0,"title":"Reading","description":""}`, enabled: true, role: "instructor", change: func(r *http.Request) { r.Header.Del("Idempotency-Key") }, status: 422},
		{name: "duplicate", body: `{"expected_revision":0,"title":"First","title":"Second","description":""}`, enabled: true, role: "instructor", status: 422},
		{name: "missing field", body: `{"expected_revision":0,"title":"Reading"}`, enabled: true, role: "instructor", status: 422},
		{name: "unknown", body: `{"expected_revision":0,"title":"Reading","description":"","batch_id":"override"}`, enabled: true, role: "instructor", status: 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &courseworkHTTPRepository{}
			auth := &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}
			accounts := &accountsFixture{account: models.Account{ID: scheduleOther, Role: tc.role, ProfileComplete: true, EmailVerified: true}}
			router := chi.NewRouter()
			router.Use(requestID)
			(&CourseworkOptions{Enabled: tc.enabled, Repository: repo}).Mount(router, &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: scheduleOrigin})
			changes := []func(*http.Request){}
			if tc.change != nil {
				changes = append(changes, tc.change)
			}
			response := liveHTTPRequest(router, "POST", "/v1/batches/"+scheduleID+"/materials", tc.body, changes...)
			liveHTTPResponse(t, response, tc.status)
			if repo.calls != tc.calls {
				t.Fatal("unexpected repository call", repo.calls)
			}
			if tc.calls > 0 && (repo.batch != scheduleID || repo.key != scheduleKey || repo.session.ID != scheduleFourth) {
				t.Fatal("route or identity binding lost")
			}
		})
	}
}
