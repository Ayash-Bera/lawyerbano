package db_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type attendanceLocalReport struct {
	calls int
	raw   []byte
}

func (r *attendanceLocalReport) ReadAttendanceReportPage(ctx context.Context, occurrence live.AttendanceOccurrence, cursor string) (live.AttendanceReportPage, error) {
	r.calls++
	if err := ctx.Err(); err != nil {
		return live.AttendanceReportPage{}, err
	}
	if cursor != "" {
		return live.AttendanceReportPage{}, errors.New("unexpected cursor")
	}
	p, err := live.DecodeAttendanceReport(r.raw, occurrence, cursor)
	p.RequestedAt = time.Now().UTC()
	p.ReceivedAt = p.RequestedAt
	return p, err
}

type attendancePipelineFixture struct {
	f                registrationFixture
	store            *db.AttendanceStore
	inbox            *db.LiveInbox
	reports          *attendanceLocalReport
	registration     string
	registrationWork live.RegistrationWork
	teachingKey      string
}

func newAttendancePipelineFixture(t *testing.T) attendancePipelineFixture {
	t.Helper()
	f := newRegistrationFixture(t)
	fixtureContext, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	f.ctx = fixtureContext
	cipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{36}, 32))
	if err != nil {
		t.Fatal(err)
	}
	inbox := db.NewLiveInbox(f.pool, cipher, "synthetic-provider-account")
	s := db.NewAttendanceStore(f.pool, f.accounts, f.financeFixture.store, f.store, cipher)
	t.Cleanup(func() {
		if _, err := f.owner.Exec(context.Background(), "TRUNCATE app.attendance_command_candidates,app.live_webhook_receipts CASCADE"); err != nil {
			t.Error(err)
		}
	})
	registration, work := f.createRegistration(t)
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, registration); err != nil || !won {
		t.Fatal("registration claim", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, registration, live.RegistrationResult{Outcome: "approved", Status: "approved", RegistrantID: "attendance-approved", Email: work.Email, ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	scheduled, err := f.store.StaffClass(f.ctx, f.sa, f.class)
	if err != nil {
		t.Fatal(err)
	}
	if wait := time.Until(scheduled.StartsAt); wait > 0 {
		if wait > time.Minute {
			t.Fatal("fixture start is outside the bounded current window")
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-f.ctx.Done():
			t.Fatal(f.ctx.Err())
		}
	}
	started := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
	object := func() map[string]any {
		return map[string]any{"id": "98765432101", "uuid": "attendance-local-occurrence", "host_id": "access-owner", "type": 2, "start_time": started.Format(time.RFC3339Nano)}
	}
	activitySigned(t, f, inbox, "meeting.started", started, object())
	teachingKey := uuid.NewString()
	if _, err = f.store.ChangeTeaching(f.ctx, f.sa, teachingKey, f.class, live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Begin local evidence fixture"}); err != nil {
		t.Fatal("teaching start", err)
	}
	if _, err = f.store.ChangeTeaching(f.ctx, f.sa, uuid.NewString(), f.class, live.TeachingRequest{ExpectedRevision: 1, Action: "end", Reason: "End local evidence fixture"}); err != nil {
		t.Fatal("teaching end", err)
	}
	ended := time.Now().UTC().Truncate(time.Millisecond)
	endObject := object()
	endObject["end_time"] = ended.Format(time.RFC3339Nano)
	activitySigned(t, f, inbox, "meeting.ended", ended, endObject)
	reportRaw, err := json.Marshal(map[string]any{"total_records": 2, "page_count": 1, "page_size": 100, "next_page_token": "", "participants": []map[string]any{
		{"id": "retained-learner-provider", "user_id": "one-connection", "registrant_id": "attendance-approved", "status": "in_meeting", "join_time": started.Format(time.RFC3339Nano), "leave_time": ended.Format(time.RFC3339Nano)},
		{"id": "access-owner", "user_id": "owner-connection", "status": "in_meeting", "join_time": started.Format(time.RFC3339Nano), "leave_time": ended.Format(time.RFC3339Nano)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	reports := &attendanceLocalReport{raw: reportRaw}
	return attendancePipelineFixture{f, s, inbox, reports, registration, work, teachingKey}
}

func TestDisposableAttendancePipelineAndMountedHTTP(t *testing.T) {
	fixture := newAttendancePipelineFixture(t)
	f, s, reports := fixture.f, fixture.store, fixture.reports
	registration, work, teachingKey := fixture.registration, fixture.registrationWork, fixture.teachingKey
	key := uuid.NewString()
	reconcile := attendance.ReconcileRequest{ExpectedClassRevision: 1, Reason: "Reconcile retained local evidence"}
	if _, err := s.Reconcile(f.ctx, f.session, key, f.class, reconcile); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("learner reconciled", err)
	}
	if _, err := s.Reconcile(f.ctx, f.sa, key, f.class, reconcile); err != nil {
		t.Fatal("durable episode", err)
	}
	queue := db.NewAttendanceQueue(s)
	msg, err := queue.Next(f.ctx)
	if err != nil || msg == nil {
		t.Fatal("dedicated delivery", msg, err)
	}
	if msg.Kind != attendance.WorkKind || msg.ReadCount != 1 {
		t.Fatal("wrong queue contract", msg)
	}
	worker := attendance.Worker{Repository: s, Reports: reports}
	if err = worker.HandleWork(f.ctx, jobs.Message{}); err == nil {
		t.Fatal("missing delivery admitted")
	}
	if err = worker.HandleWork(f.ctx, *msg); err != nil {
		t.Fatalf("report publication, report_calls=%d: %v", reports.calls, err)
	}
	if reports.calls != 1 {
		t.Fatal("provider call count", reports.calls)
	}
	if err = queue.Archive(f.ctx, *msg); err != nil {
		t.Fatal("archive exact completion", err)
	}
	if err = queue.Archive(f.ctx, *msg); err != nil {
		t.Fatal("archive original replay", err)
	}
	if next, err := queue.Next(f.ctx); err != nil || next != nil {
		t.Fatal("duplicate delivery", next, err)
	}
	row, err := s.GetOwnClass(f.ctx, f.session, f.class)
	if err != nil || row.Status != attendance.Present || !row.Final || row.TeachingMS <= 0 || row.AttendedMS != row.TeachingMS {
		t.Fatal("durable verified evaluation", row, err)
	}
	cancelRegistration := uuid.NewString()
	if _, err = f.store.ChangeRegistration(f.ctx, f.sa, cancelRegistration, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "cancel", OriginalRequestID: registration}); err != nil {
		t.Fatal("later registration cancellation", err)
	}
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, cancelRegistration); err != nil || !won {
		t.Fatal("cancellation dispatch", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, cancelRegistration, live.RegistrationResult{Outcome: "canceled", Status: "absent", RegistrantID: "attendance-approved", Email: work.Email, ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal("cancellation result", err)
	}
	if _, err = s.Reconcile(f.ctx, f.sa, uuid.NewString(), f.class, reconcile); err != nil {
		t.Fatal("later cancellation erased historical binding", err)
	}
	refs, fence, err := s.ProofEnrollment(f.ctx, f.request.BatchID, f.order.Order.ID)
	if err != nil || len(refs) != 1 {
		t.Fatal("enrollment proof", refs, err)
	}
	if _, err = s.ResolveFinalAttendance(f.ctx, refs[0]); err != nil {
		t.Fatal("original final ref", err)
	}
	if _, err = s.PrepareCertificateFence(f.ctx, fence); err != nil {
		t.Fatal("current fence", err)
	}
	changedRef := refs[0]
	changedRef.AttendedMS++
	if _, err = s.ResolveFinalAttendance(f.ctx, changedRef); err == nil {
		t.Fatal("changed historical scalar accepted")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.attendance_class_heads SET review_revision=review_revision+1 WHERE logical_class_id=$1", row.LogicalClassID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ProofFinalization(f.ctx, f.request.BatchID); err == nil {
		t.Fatal("unproven class review counter accepted")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.attendance_class_heads SET review_revision=review_revision-1 WHERE logical_class_id=$1", row.LogicalClassID); err != nil {
		t.Fatal(err)
	}
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"learner": f.session, "super": f.sa, "admin": f.actor(t, "admin"), "foreign": f.actor(t, "student")}}
	options := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	router := chi.NewRouter()
	api.MountAttendance(router, options, &api.AttendanceOptions{Repository: s})
	request := func(actor, method, path, key, body, csrf string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		req.Header.Set("Origin", options.FrontendOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s code=%d body=%s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	own := "/v1/me/classes/" + f.class + "/attendance"
	private := request("learner", "GET", own, "", "", "", 200)
	for _, secret := range []string{"attendance-approved", "retained-learner-provider", "one-connection"} {
		if bytes.Contains(private, []byte(secret)) {
			t.Fatal("provider identity exposed")
		}
	}
	request("foreign", "GET", own, "", "", "", 403)
	request("learner", "GET", "/v1/me/attendance/batches", "", "", "", 200)
	review := attendance.ReviewRequest{Expected: attendance.Expected{Revision: row.Revision, ReviewRevision: row.ReviewRevision, SourceManifestSHA256: row.SourceManifestSHA256}, Reason: "Please review the original teaching boundary"}
	encoded, _ := json.Marshal(review)
	reviewKey := uuid.NewString()
	request("learner", "POST", own+"-review-requests", reviewKey, string(encoded), "bad-csrf", 403)
	duplicateRevision := strings.Replace(string(encoded), `"expected_revision":`, `"expected_revision":0,"expected_revision":`, 1)
	request("learner", "POST", own+"-review-requests", reviewKey, duplicateRevision, f.session.CSRFToken, 422)
	first := request("learner", "POST", own+"-review-requests", reviewKey, string(encoded), f.session.CSRFToken, 200)
	replay := request("learner", "POST", own+"-review-requests", reviewKey, string(encoded), f.session.CSRFToken, 200)
	var originalReceipt, replayReceipt struct {
		Data attendance.Receipt `json:"data"`
	}
	if json.Unmarshal(first, &originalReceipt) != nil || json.Unmarshal(replay, &replayReceipt) != nil || originalReceipt.Data != replayReceipt.Data {
		t.Fatal("original review result changed")
	}
	if _, err = s.PrepareCertificateFence(f.ctx, fence); err == nil {
		t.Fatal("review did not fence old candidate")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.attendance_heads SET pending_review=false WHERE logical_class_id=$1 AND enrollment_id=$2", row.LogicalClassID, row.EnrollmentID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetOwnClass(f.ctx, f.session, f.class); err == nil {
		t.Fatal("cleared review projection concealed immutable request")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.attendance_heads SET pending_review=true WHERE logical_class_id=$1 AND enrollment_id=$2", row.LogicalClassID, row.EnrollmentID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ProofFinalization(f.ctx, f.request.BatchID); err != nil {
		t.Fatal("one learner review blocked common disposition", err)
	}
	row, err = s.GetOwnClass(f.ctx, f.session, f.class)
	if err != nil || !row.PendingReview || row.Final {
		t.Fatal("pending review read", row, err)
	}
	correction := attendance.Correction{Expected: attendance.Expected{Revision: row.Revision, ReviewRevision: row.ReviewRevision, SourceManifestSHA256: row.SourceManifestSHA256}, EnrollmentID: row.EnrollmentID, Reason: "Original source confirms the teaching boundary", SourceRef: teachingKey, Change: attendance.CorrectionChange{Kind: "confirm_source"}}
	encoded, _ = json.Marshal(correction)
	correctionKey := uuid.NewString()
	path := "/v1/staff/classes/" + f.class + "/attendance-corrections"
	request("admin", "POST", path, correctionKey, string(encoded), auth.sessions["admin"].CSRFToken, 403)
	request("super", "POST", path, correctionKey, string(encoded), f.sa.CSRFToken, 200)
	request("super", "POST", path, correctionKey, string(encoded), f.sa.CSRFToken, 200)
	row, err = s.GetOwnClass(f.ctx, f.session, f.class)
	if err != nil || row.PendingReview || !row.Final || row.Revision != 2 {
		t.Fatal("correction successor", row, err)
	}
	if _, err = s.ResolveFinalAttendance(f.ctx, refs[0]); err != nil {
		t.Fatal("correction rewrote historical ref", err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.attendance_evaluations WHERE enrollment_id=$1", f.order.Order.ID).Scan(&count); err != nil || count != 2 {
		t.Fatal("immutable evaluation count", count, err)
	}
}
