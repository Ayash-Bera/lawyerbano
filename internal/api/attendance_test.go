package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type attendanceHTTPRepo struct {
	attendance.Repository
	calls int
}

func (f *attendanceHTTPRepo) Correct(_ context.Context, _ identity.Session, key, class string, c attendance.Correction) (attendance.Receipt, error) {
	f.calls++
	return attendance.Receipt{OperationID: key, State: "confirmed", Revision: c.Revision + 1, ReviewRevision: c.ReviewRevision + 1}, nil
}

func TestAttendanceHTTPClosedNestedBody(t *testing.T) {
	f := newFinanceHTTPFixture()
	repo := &attendanceHTTPRepo{}
	router := chi.NewRouter()
	MountAttendance(router, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &AttendanceOptions{Repository: repo})
	prefix := `{"expected_revision":1,"expected_review_revision":0,"expected_source_sha256":"` + strings.Repeat("a", 64) + `","enrollment_id":"` + financeTestID + `","source_ref":"` + financeTestKey + `","reason":"Original evidence","change":`
	for _, tc := range []struct {
		name, change string
		status       int
	}{
		{"valid", `{"kind":"teaching","teaching":[{"StartMS":0,"EndMS":1000}]}`, 200},
		{"duplicate kind", `{"kind":"teaching","kind":"confirm_source"}`, 422},
		{"duplicate bound", `{"kind":"teaching","teaching":[{"StartMS":0,"EndMS":1,"EndMS":1000}]}`, 422},
		{"case alias", `{"kind":"teaching","teaching":[{"startms":0,"EndMS":1000}]}`, 422},
		{"missing bound", `{"kind":"teaching","teaching":[{"EndMS":1000}]}`, 422},
		{"extra union arm", `{"kind":"confirm_source","teaching":[]}`, 422},
		{"null rows", `{"kind":"confirm_source","rows":null}`, 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/v1/staff/classes/"+financeTestID+"/attendance-corrections", strings.NewReader(prefix+tc.change+"}"))
			req.Header.Set("Origin", financeTestOrigin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", "csrf")
			req.Header.Set("Idempotency-Key", financeTestKey)
			req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
	if repo.calls != 1 {
		t.Fatal("invalid body reached repository", repo.calls)
	}
}
