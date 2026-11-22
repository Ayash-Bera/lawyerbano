package db_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestDisposableProductCourseworkHTTPJourney(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, instructor, outsider := f.actor(t, "super_admin"), f.actor(t, "instructor"), f.actor(t, "student")
	assignment := discussionAssign(t, f, super, instructor, "batch")
	if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_lawyerbano_jobs"); err != nil {
		t.Fatal(err)
	}
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"learner": f.session, "instructor": instructor, "outsider": outsider, "super": super, "admin": f.actor(t, "admin")}}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	account.SetReady(f.accounts.CheckHistory(f.ctx) == nil)
	payment := &api.PaymentOptions{Repository: f.store}
	payment.SetReady(f.store.CheckHistory(f.ctx) == nil)
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	store := db.NewAttachmentStore(f.pool, course)
	objects := &productObjects{content: []byte("The deed is recorded.\n")}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	service, err := attachments.NewService(store, objects, &retryScanner{}, attachments.Options{TempDir: dir, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "desired", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}})
	if err != nil {
		t.Fatal(err)
	}
	options := api.Options{Identity: account, Payments: payment, Origins: []string{account.FrontendOrigin}, Coursework: &api.CourseworkOptions{Enabled: true, Repository: course}}
	requester := func(handler http.Handler) func(string, string, string, string, any, int) []byte {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return func(actor, method, path, key string, body any, want int) []byte {
			t.Helper()
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(f.ctx, method, server.URL+path, bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			if actor != "" {
				req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
			}
			req.Header.Set("Origin", account.FrontendOrigin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", auth.sessions[actor].CSRFToken)
			req.Header.Set("Idempotency-Key", key)
			response, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			data, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != want {
				t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.StatusCode, want, data)
			}
			return data
		}
	}
	request := requester(api.New(options))
	flags := productData[map[string]bool](t, request("", "GET", "/v1/capabilities", "", nil, 200))
	if !flags["coursework"] || !flags["assignments"] || flags["attachments"] || flags["live_classes"] || flags["checkout"] {
		t.Fatal("metadata requires processing or providers", flags)
	}
	for _, actor := range []string{"learner", "instructor"} {
		page := productData[coursework.BatchPage](t, request(actor, "GET", "/v1/coursework/batches", "", nil, 200))
		if len(page.Batches) != 1 || page.Batches[0].ID != f.request.BatchID || page.Batches[0].CanUpload != (actor == "instructor") {
			t.Fatal("current owned/assigned chooser", actor, page)
		}
	}
	if page := productData[coursework.BatchPage](t, request("outsider", "GET", "/v1/coursework/batches", "", nil, 200)); len(page.Batches) != 0 {
		t.Fatal("foreign batch choice", page)
	}
	request("", "GET", "/v1/coursework/batches", "", nil, 401)
	assignmentsPath := "/v1/batches/" + f.request.BatchID + "/assignments"
	now := time.Now().UTC().Truncate(time.Microsecond)
	assignmentInput := coursework.AssignmentInput{Title: "Mounted exercise", Instructions: "Explain the rule.", OpensAt: now.Add(-time.Minute), DueAt: now.Add(10 * time.Second), MaximumMarks: "12.3456"}
	request("learner", "POST", assignmentsPath, uuid.NewString(), assignmentInput, 403)
	request("admin", "POST", assignmentsPath, uuid.NewString(), assignmentInput, 403)
	request("outsider", "GET", assignmentsPath, "", nil, 404)
	assignmentKey := uuid.NewString()
	created := productData[coursework.AssignmentOperation](t, request("instructor", "POST", assignmentsPath, assignmentKey, assignmentInput, 201))
	again := productData[coursework.AssignmentOperation](t, request("instructor", "POST", assignmentsPath, assignmentKey, assignmentInput, 201))
	if created != again || created.AssignmentID != assignmentKey || created.Revision != 1 {
		t.Fatal("assignment creation replay changed original command", created, again)
	}
	assignmentPath := "/v1/assignments/" + created.AssignmentID
	request("learner", "GET", assignmentPath, "", nil, 403)
	if page := productData[coursework.AssignmentPage](t, request("learner", "GET", assignmentsPath, "", nil, 200)); len(page.Assignments) != 0 {
		t.Fatal("learner listed draft assignment", page)
	}
	assignmentInput.ExpectedRevision = 1
	assignmentInput.Title = "Revised mounted exercise"
	request("instructor", "PATCH", assignmentPath, uuid.NewString(), assignmentInput, 200)
	request("instructor", "POST", assignmentPath+"/publish", uuid.NewString(), map[string]int{"expected_revision": 1}, 409)
	publishKey := uuid.NewString()
	published := productData[coursework.AssignmentOperation](t, request("instructor", "POST", assignmentPath+"/publish", publishKey, map[string]int{"expected_revision": 2}, 200))
	if replay := productData[coursework.AssignmentOperation](t, request("instructor", "POST", assignmentPath+"/publish", publishKey, map[string]int{"expected_revision": 2}, 200)); replay != published || published.Revision != 3 {
		t.Fatal("assignment publication replay changed original command", published, replay)
	}
	if view := productData[coursework.Assignment](t, request("learner", "GET", assignmentPath, "", nil, 200)); view.Revision != 3 || !view.Published || view.MaximumMarks != "12.3456" {
		t.Fatal("mounted published assignment view", view)
	}
	request("outsider", "GET", assignmentPath, "", nil, 404)
	if op := productData[coursework.AssignmentOperation](t, request("instructor", "GET", "/v1/coursework/assignment-operations/"+publishKey, "", nil, 200)); op != published {
		t.Fatal("assignment operation recovery lost original result", op)
	}
	base := "/v1/batches/" + f.request.BatchID + "/materials"
	request("outsider", "GET", base, "", nil, 404)
	material := productData[coursework.Operation](t, request("instructor", "POST", base, uuid.NewString(), coursework.MaterialInput{Title: "Mounted material"}, 201))
	path := "/v1/materials/" + material.MaterialID
	request("learner", "GET", path, "", nil, 403)
	key := uuid.NewString()
	input := attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: int64(len(objects.content))}
	request("instructor", "POST", path+"/uploads", key, input, 503)
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.attachment_work").Scan(&count); err != nil || count != 0 {
		t.Fatal("disabled producer enqueued work", count, err)
	}
	options.Attachments = &api.AttachmentOptions{Enabled: true, Service: service}
	request = requester(api.New(options))
	upload := productData[attachments.Upload](t, request("instructor", "POST", path+"/uploads", key, input, 202))
	replay := productData[attachments.Upload](t, request("instructor", "POST", path+"/uploads", key, input, 202))
	if upload.ID != replay.ID || upload.OperationID != key || upload.Receipt != nil {
		t.Fatal("upload intent identity/receipt", upload, replay)
	}
	queue := db.NewProductQueue(db.NewLiveQueue(db.NewStore(f.pool, bytes.Repeat([]byte{8}, 32)), nil, false, false, false), course, true)
	if result := runProductAttachment(t, f.ctx, queue, service); result.failure != "" {
		t.Fatal(result.failure)
	}
	uploadPath := "/v1/uploads/" + upload.ID
	request("outsider", "GET", uploadPath, "", nil, 404)
	status := productData[attachments.Upload](t, request("instructor", "GET", uploadPath, "", nil, 200))
	if status.State != attachments.Uploading || status.Receipt != nil {
		t.Fatal("initiation mistaken for receipt", status)
	}
	if _, _, err = store.AuthorizePart(f.ctx, instructor, upload.ID, uuid.NewString(), attachments.PartInput{ExpectedRevision: 2, Number: 1}); err != nil {
		t.Fatal(err)
	}
	receipt := uuid.NewString()
	complete := attachments.CompleteInput{ExpectedRevision: 2, Parts: []attachments.Part{{Number: 1, Bytes: int64(len(objects.content)), ETag: "original-part"}}}
	accepted := productData[attachments.Upload](t, request("instructor", "POST", uploadPath+"/complete", receipt, complete, 202))
	if accepted.Receipt != nil {
		t.Fatal("accepted completion invented receipt")
	}
	for range 2 {
		if result := runProductAttachment(t, f.ctx, queue, service); result.failure != "" {
			t.Fatal(result.failure)
		}
	}
	status = productData[attachments.Upload](t, request("instructor", "GET", uploadPath, "", nil, 200))
	if status.State != attachments.InspectionRequired || status.Receipt == nil || status.Receipt.ID != receipt || service.ReleaseReady() {
		t.Fatal("held inspection lost", status)
	}
	request("instructor", "POST", path+"/publish", uuid.NewString(), coursework.PublishInput{ExpectedRevision: 1, ReceiptIDs: []string{receipt}}, 409)
	request("instructor", "POST", "/v1/files/"+receipt+"/download-grants", uuid.NewString(), map[string]int{"expected_revision": 1}, 503)
	if remaining := time.Until(assignmentInput.DueAt); remaining > 0 {
		time.Sleep(remaining + time.Millisecond)
	}
	reopen := coursework.ReopenInput{ExpectedRevision: 3, OpensAt: now, DueAt: now.Add(time.Hour), Reason: "Audited extension"}
	request("instructor", "POST", assignmentPath+"/reopen", uuid.NewString(), reopen, 403)
	reopenKey := uuid.NewString()
	reopened := productData[coursework.AssignmentOperation](t, request("super", "POST", assignmentPath+"/reopen", reopenKey, reopen, 200))
	if replay := productData[coursework.AssignmentOperation](t, request("super", "POST", assignmentPath+"/reopen", reopenKey, reopen, 200)); replay != reopened || reopened.Revision != 4 {
		t.Fatal("audited reopening lost original result", reopened, replay)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.coursework_assignment_reopens WHERE operation_id=$1 AND previous_revision=3 AND revision=4", reopenKey).Scan(&count); err != nil || count != 1 {
		t.Fatal("reopen audit missing or duplicated", count, err)
	}
	payment.SetReady(false)
	flags = productData[map[string]bool](t, request("", "GET", "/v1/capabilities", "", nil, 200))
	if flags["coursework"] || flags["assignments"] || flags["attachments"] {
		t.Fatal("unready workflow advertised")
	}
	request("instructor", "GET", uploadPath, "", nil, 503)
	request("learner", "GET", "/v1/coursework/batches", "", nil, 503)
	request("learner", "GET", assignmentPath, "", nil, 503)
	payment.SetReady(true)
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET revoked_at=clock_timestamp() WHERE id=$1", assignment); err != nil {
		t.Fatal(err)
	}
	if page := productData[coursework.BatchPage](t, request("instructor", "GET", "/v1/coursework/batches", "", nil, 200)); len(page.Batches) != 0 {
		t.Fatal("revoked assignment remained navigable", page)
	}
	request("instructor", "GET", uploadPath, "", nil, 403)
	request("instructor", "POST", assignmentsPath, assignmentKey, coursework.AssignmentInput{Title: "Mounted exercise", Instructions: "Explain the rule.", OpensAt: now.Add(-time.Minute), DueAt: now.Add(10 * time.Second), MaximumMarks: "12.3456"}, 403)
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID); err != nil {
		t.Fatal(err)
	}
	request("learner", "GET", "/v1/coursework/batches", "", nil, 401)
}
