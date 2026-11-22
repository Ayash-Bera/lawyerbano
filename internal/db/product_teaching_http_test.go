package db_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/google/uuid"
)

func TestDisposableProductTeachingHTTPJourney(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, instructor, admin, foreign := f.actor(t, "super_admin"), f.actor(t, "instructor"), f.actor(t, "admin"), f.actor(t, "instructor")
	assignment := discussionAssign(t, f, super, instructor, "batch")
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"learner": f.session, "instructor": instructor, "admin": admin, "super": super, "foreign": foreign}}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	account.SetReady(f.accounts.CheckHistory(f.ctx) == nil)
	payment := &api.PaymentOptions{Repository: f.store}
	payment.SetReady(f.store.CheckHistory(f.ctx) == nil)
	server := httptest.NewServer(api.New(api.Options{Identity: account, Payments: payment, Teaching: &api.TeachingOptions{Repository: db.NewTeachingStore(f.pool, f.accounts, f.store, nil)}}))
	t.Cleanup(server.Close)
	request := func(actor, path string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(f.ctx, "GET", server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if actor != "" {
			req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != want {
			t.Fatalf("%s %s: status%d want%d: %s", actor, path, response.StatusCode, want, raw)
		}
		if strings.HasPrefix(path, "/v1/teaching/") && response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("teaching response cacheable")
		}
		return raw
	}
	flags := productData[map[string]bool](t, request("", "/v1/capabilities", 200))
	if !flags["instructor_roster"] || flags["live_classes"] || flags["checkout"] {
		t.Fatal("teaching metadata coupled to provider effects", flags)
	}
	const batches = "/v1/teaching/batches"
	path := batches + "/" + f.request.BatchID + "/roster"
	page := productData[teaching.Page[teaching.Batch]](t, request("instructor", batches, 200))
	if len(page.Items) != 1 || page.Items[0].ID != f.request.BatchID {
		t.Fatal("assigned batch chooser", page)
	}
	for _, actor := range []string{"instructor", "admin", "super"} {
		raw := request(actor, path, 200)
		roster := productData[teaching.RosterPage](t, raw)
		if len(roster.Items) != 1 || roster.Items[0].AccountID != f.session.Account.ID || roster.BatchID != f.request.BatchID || roster.ClassID != nil {
			t.Fatal("original purchased learner missing from scoped roster", roster)
		}
		for _, field := range []string{"email", "phone", "payment_id", "grade"} {
			if strings.Contains(string(raw), field) {
				t.Fatal("excess roster data", field)
			}
		}
	}
	request("", path, 401)
	request("learner", path, 403)
	request("foreign", path, 404)
	if page := productData[teaching.Page[teaching.Batch]](t, request("foreign", batches, 200)); len(page.Items) != 0 {
		t.Fatal("foreign instructor received assigned batches", page)
	}
	request("instructor", batches+"/"+uuid.NewString()+"/roster", 404)
	request("admin", path+"?export=true", 422)
	request("admin", path+"?limit=1&limit=2", 422)
	request("instructor", "/v1/teaching/classes", 503)
	request("instructor", batches+"/"+f.request.BatchID+"/classes/"+uuid.NewString()+"/roster", 503)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	request("admin", path, 503)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	request("admin", path, 200)
	var course string
	if err := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	c, err := f.accounts.CatalogueCourse(f.ctx, super, course, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.accounts.CatalogueChange(f.ctx, super, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_revoke", CourseID: course, AssignmentID: assignment, ExpectedRevision: c.Revision, Reason: "Synthetic central roster revocation"}); err != nil {
		t.Fatal(err)
	}
	request("instructor", path, 404)
	request("admin", path, 200)
	payment.SetReady(false)
	if flags := productData[map[string]bool](t, request("", "/v1/capabilities", 200)); flags["instructor_roster"] {
		t.Fatal("unverified finance advertised teaching")
	}
	payment.SetReady(true)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	request("admin", path, 401)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET payment_id='foreign-teaching-payment' WHERE student_id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	request("super", path, 503)
}
