package db_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestDisposableTeachingMountedHTTP(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, instructor, admin, foreign := f.actor(t, "super_admin"), f.actor(t, "instructor"), f.actor(t, "admin"), f.actor(t, "instructor")
	assignment := discussionAssign(t, f, super, instructor, "batch")
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"learner": f.session, "instructor": instructor, "admin": admin, "super": super, "foreign": foreign}}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	r := chi.NewRouter()
	api.MountTeaching(r, account, &api.TeachingOptions{Repository: db.NewTeachingStore(f.pool, f.accounts, f.store, nil)})
	request := func(actor, path string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		if actor != "" {
			req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal(actor, path, w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("roster cacheable")
		}
		return w.Body.Bytes()
	}
	path := "/v1/teaching/batches/" + f.request.BatchID + "/roster"
	for _, actor := range []string{"instructor", "admin", "super"} {
		raw := request(actor, path, 200)
		var envelope struct {
			Data teaching.RosterPage `json:"data"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.Data.Items) != 1 || envelope.Data.Items[0].AccountID != f.session.Account.ID || envelope.Data.BatchID != f.request.BatchID {
			t.Fatal("mounted roster", string(raw))
		}
		for _, field := range []string{"email", "phone", "payment_id", "grade"} {
			if strings.Contains(string(raw), field) {
				t.Fatal("excess data", string(raw))
			}
		}
	}
	request("foreign", path, 404)
	request("instructor", "/v1/teaching/batches/"+uuid.NewString()+"/roster", 404)
	request("learner", path, 403)
	request("", path, 401)
	request("admin", path+"?export=true", 422)
	request("instructor", "/v1/teaching/classes", 503)
	var course string
	if err := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	c, err := f.accounts.CatalogueCourse(f.ctx, super, course, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.accounts.CatalogueChange(f.ctx, super, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_revoke", CourseID: course, AssignmentID: assignment, ExpectedRevision: c.Revision, Reason: "Synthetic mounted roster revocation"})
	if err != nil {
		t.Fatal(err)
	}
	request("instructor", path, 404)
	request("admin", path, 200)
}
