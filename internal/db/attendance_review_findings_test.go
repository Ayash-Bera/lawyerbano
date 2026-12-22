package db_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func attendanceWaitUntil(t *testing.T, ctx context.Context, deadline time.Time) {
	t.Helper()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func attendanceWaitBlocked(t *testing.T, ctx context.Context, holder pgx.Tx, runtime *pgxpool.Pool, query string, validUntil time.Time) {
	t.Helper()
	var holderPID int
	if err := holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		var waiterPID, count int
		var observedAt time.Time
		err := runtime.QueryRow(ctx, `SELECT coalesce(min(pid),0),count(*),clock_timestamp() FROM pg_stat_activity
 WHERE usename=current_user AND $1=ANY(pg_blocking_pids(pid)) AND query LIKE $2`, holderPID, "%SELECT app."+query+"(%").Scan(&waiterPID, &count, &observedAt)
		if err != nil {
			t.Fatal(err)
		}
		if count > 1 || !observedAt.Before(validUntil) {
			t.Fatal("required waiter was ambiguous or already expired", query, count, observedAt, validUntil)
		}
		if count == 1 {
			t.Logf("reached %s waiter=%d holder=%d before original expiry=%s", query, waiterPID, holderPID, validUntil.UTC().Format(time.RFC3339Nano))
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("did not reach required final wait", query)
		}
		attendanceWaitUntil(t, ctx, time.Now().Add(5*time.Millisecond))
	}
}

func attendanceOriginalBytes(t *testing.T, f registrationFixture) []byte {
	t.Helper()
	var raw []byte
	err := f.owner.QueryRow(f.ctx, `SELECT jsonb_build_object(
 'operations',(SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM app.live_operations x),
 'reservations',(SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM app.live_capacity_reservations x),
 'charges',(SELECT jsonb_agg(to_jsonb(x) ORDER BY operation_id) FROM app.live_capacity_charges x),
 'episodes',(SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM app.attendance_episodes x),
 'scans',(SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM app.attendance_scans x),
 'tasks',(SELECT jsonb_agg(to_jsonb(x) ORDER BY id) FROM app.attendance_tasks x))`).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDisposableAttendanceReviewFindings(t *testing.T) {
	fixture := newAttendancePipelineFixture(t)
	f, store := fixture.f, fixture.store
	key := uuid.NewString()
	request := attendance.ReconcileRequest{ExpectedClassRevision: 1, Reason: "Exercise original final dispatch"}
	original, err := store.Reconcile(f.ctx, f.sa, key, f.class, request)
	if err != nil || original.WorkID == nil {
		t.Fatal("confirmed episode prerequisite", original, err)
	}
	task := *original.WorkID
	for _, expired := range []string{"session", "security"} {
		t.Run("AT036_3_final_enqueue_"+expired, func(t *testing.T) {
			// Restore the confirmed-but-undispatched crash boundary, retaining every original proof byte.
			if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_attendance_reports WHERE message->>'operation_key'=$1", task); err != nil {
				t.Fatal(err)
			}
			if _, err := f.owner.Exec(f.ctx, "DELETE FROM app.attendance_task_state WHERE task_id=$1", task); err != nil {
				t.Fatal(err)
			}
			before := attendanceOriginalBytes(t, f)
			deadline := time.Now().UTC().Add(3 * time.Second)
			if expired == "session" {
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", f.sa.ID, deadline)
			} else {
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", f.sa.Key.Issuer, f.sa.Key.Subject, deadline.Add(-5*time.Minute))
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", f.sa.ID, f.sa.AccessExpiresAt); err != nil {
					t.Error(err)
				}
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp() WHERE issuer=$1 AND subject=$2", f.sa.Key.Issuer, f.sa.Key.Subject); err != nil {
					t.Error(err)
				}
			}()
			lock, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(context.Background())
			if _, err = lock.Exec(f.ctx, "SELECT pg_advisory_xact_lock(hashtextextended('attendance-task:'||$1,736036))", task); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, e := store.Reconcile(ctx, f.sa, key, f.class, request); done <- e }()
			joined := false
			defer func() {
				cancel()
				_ = lock.Rollback(context.Background())
				if !joined {
					<-done
				}
			}()
			attendanceWaitBlocked(t, ctx, lock, f.pool, "enqueue_attendance_task", deadline)
			attendanceWaitUntil(t, ctx, deadline.Add(30*time.Millisecond))
			if err = lock.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			err, joined = <-done, true
			if err == nil || !errors.Is(err, identity.ErrSessionStale) && !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrSecurityUnavailable) {
				t.Error("expired original browser authority dispatched", err)
			}
			var count int
			if err = f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.attendance_task_state WHERE task_id=$1)
 +(SELECT count(*) FROM pgmq.q_attendance_reports WHERE message->>'operation_key'=$1::text)`, task).Scan(&count); err != nil || count != 0 {
				t.Error("expired dispatch changed queue/state", count, err)
			}
			if !bytes.Equal(before, attendanceOriginalBytes(t, f)) {
				t.Error("dispatch wait changed original journal, reservation or task")
			}
		})
	}
	if retried, err := store.Reconcile(f.ctx, f.sa, key, f.class, request); err != nil || retried.WorkID == nil || *retried.WorkID != task || retried.OperationID != original.OperationID {
		t.Fatal("fresh authority exact original retry", retried, err)
	}
	queue := db.NewAttendanceQueue(store)
	message, err := queue.Next(f.ctx)
	if err != nil || message == nil || message.OperationKey != task {
		t.Fatal("original delivery prerequisite", message, err)
	}
	worker := attendance.Worker{Repository: store, Reports: fixture.reports}
	if err = worker.HandleWork(f.ctx, *message); err != nil {
		t.Fatal("original HandleWork prerequisite", err)
	}
	var lease time.Time
	if err = f.owner.QueryRow(f.ctx, "SELECT vt FROM pgmq.q_attendance_reports WHERE msg_id=$1", message.ID).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	t.Run("AT036_2_original_review_scope", func(t *testing.T) {
		rowA, err := store.GetOwnClass(f.ctx, f.session, f.class)
		if err != nil || !rowA.Final || rowA.EvaluationID == nil {
			t.Fatal("first verified evaluation prerequisite", rowA, err)
		}
		refsA, _, err := store.ProofEnrollment(f.ctx, f.request.BatchID, rowA.EnrollmentID)
		if err != nil || len(refsA) != 1 {
			t.Fatal("first immutable reference prerequisite", refsA, err)
		}
		classB := attendanceSecondClass(t, fixture)
		second, err := store.Reconcile(f.ctx, f.sa, uuid.NewString(), classB, request)
		if err != nil || second.WorkID == nil {
			t.Fatal("second original episode prerequisite", second, err)
		}
		secondMessage, err := queue.Next(f.ctx)
		if err != nil || secondMessage == nil || secondMessage.OperationKey != *second.WorkID {
			t.Fatal("second delivery prerequisite", secondMessage, err)
		}
		if err = worker.HandleWork(f.ctx, *secondMessage); err != nil {
			t.Fatal("second evaluation prerequisite", err)
		}
		if err = queue.Archive(f.ctx, *secondMessage); err != nil {
			t.Fatal("fresh lease acknowledgement", err)
		}
		if err = queue.Archive(f.ctx, *secondMessage); err != nil {
			t.Fatal("terminal acknowledgement replay", err)
		}
		rowB, err := store.GetOwnClass(f.ctx, f.session, classB)
		if err != nil || rowB.EvaluationID == nil || rowB.LogicalClassID == rowA.LogicalClassID || rowB.StudentID != rowA.StudentID || rowB.EnrollmentID != rowA.EnrollmentID {
			t.Fatal("second valid same-learner evaluation prerequisite", rowB, err)
		}
		reviewKey := uuid.NewString()
		review := attendance.ReviewRequest{Expected: attendance.Expected{Revision: rowA.Revision, ReviewRevision: rowA.ReviewRevision, SourceManifestSHA256: rowA.SourceManifestSHA256}, Reason: "Review the first class only"}
		for i := 0; i < 2; i++ {
			if _, err = store.RequestReview(f.ctx, f.session, reviewKey, f.class, review); err != nil {
				t.Fatal("original review/retry prerequisite", err)
			}
		}
		for _, row := range []attendance.Row{rowA, rowB} {
			history, err := store.GetHistory(f.ctx, f.sa, row.ClassID, row.EnrollmentID, attendance.Query{Limit: 100})
			if err != nil {
				t.Fatal("valid original history prerequisite", err)
			}
			found := false
			for _, entry := range history.Items {
				found = found || entry.Kind == "evaluation" && entry.EvaluationID == *row.EvaluationID
			}
			if !found {
				t.Fatal("original evaluation missing from its own history", row.ClassID)
			}
		}
		move := func(target string) {
			t.Helper()
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err = tx.Exec(f.ctx, "ALTER TABLE app.attendance_reviews DISABLE TRIGGER USER"); err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, `UPDATE app.attendance_reviews r SET evaluation_id=e.id,batch_id=e.batch_id,
 logical_class_id=e.logical_class_id,enrollment_id=e.enrollment_id,student_id=e.student_id
 FROM app.attendance_evaluations e WHERE r.id=$1 AND e.id=$2`, reviewKey, target); err != nil {
				t.Fatal("FK-valid controlled association substitution", err)
			}
			if _, err = tx.Exec(f.ctx, "ALTER TABLE app.attendance_reviews ENABLE TRIGGER USER"); err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
		}
		const retainedReview = `SELECT jsonb_build_object('body',body,'digest',body_sha256,'actor',actor_id,
 'operation',operation_id,'revision',revision,'kind',kind,'reason',reason,'source',source_ref) FROM app.attendance_reviews WHERE id=$1`
		var originalBody []byte
		if err = f.owner.QueryRow(f.ctx, retainedReview, reviewKey).Scan(&originalBody); err != nil {
			t.Fatal(err)
		}
		originalJournal := attendanceOriginalBytes(t, f)
		move(*rowB.EvaluationID)
		defer move(*rowA.EvaluationID)
		var retainedBody []byte
		if err = f.owner.QueryRow(f.ctx, retainedReview, reviewKey).Scan(&retainedBody); err != nil || !bytes.Equal(originalBody, retainedBody) || !bytes.Equal(originalJournal, attendanceOriginalBytes(t, f)) {
			t.Fatal("substitution changed original command bytes", err)
		}
		if history, err := store.GetHistory(f.ctx, f.sa, classB, rowB.EnrollmentID, attendance.Query{Limit: 100}); err == nil {
			t.Error("foreign original review accepted in class B history", history)
		}
		if _, err = store.ResolveFinalAttendance(f.ctx, refsA[0]); err == nil {
			t.Error("relocated review passed complete inventory verification")
		}
		move(*rowA.EvaluationID)
		if _, err = store.GetHistory(f.ctx, f.sa, f.class, rowA.EnrollmentID, attendance.Query{Limit: 100}); err != nil {
			t.Fatal("restored original history", err)
		}
		current, err := store.GetOwnClass(f.ctx, f.session, f.class)
		if err != nil {
			t.Fatal(err)
		}
		correction := attendance.Correction{
			Expected:     attendance.Expected{Revision: current.Revision, ReviewRevision: current.ReviewRevision, SourceManifestSHA256: current.SourceManifestSHA256},
			EnrollmentID: current.EnrollmentID, Reason: "Reconfirm the retained original source", SourceRef: fixture.teachingKey,
			Change: attendance.CorrectionChange{Kind: "confirm_source"},
		}
		if _, err = store.Correct(f.ctx, f.sa, uuid.NewString(), f.class, correction); err != nil {
			t.Fatal("legitimate correction successor", err)
		}
		if _, err = store.RequestReview(f.ctx, f.session, reviewKey, f.class, review); err != nil {
			t.Fatal("original request replay after a later evaluation", err)
		}
		if _, err = store.GetHistory(f.ctx, f.sa, f.class, rowA.EnrollmentID, attendance.Query{Limit: 100}); err != nil {
			t.Fatal("historical review after a later correction", err)
		}
		if _, err = store.ResolveFinalAttendance(f.ctx, refsA[0]); err != nil {
			t.Fatal("later correction changed the original historical reference", err)
		}
	})
	t.Run("AT036_1_final_acknowledgement_lease", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		attendanceWaitUntil(t, ctx, lease.Add(-1500*time.Millisecond))
		lock, err := f.owner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback(context.Background())
		if _, err = lock.Exec(ctx, `SELECT q.msg_id FROM pgmq.q_attendance_reports q
 JOIN app.attendance_task_state s ON s.message_id=q.msg_id WHERE q.msg_id=$1 FOR UPDATE OF q,s`, message.ID); err != nil {
			t.Fatal(err)
		}
		var before []byte
		if err = lock.QueryRow(ctx, `SELECT jsonb_build_array(to_jsonb(q),to_jsonb(s)) FROM pgmq.q_attendance_reports q
 JOIN app.attendance_task_state s ON s.message_id=q.msg_id WHERE q.msg_id=$1`, message.ID).Scan(&before); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- queue.Archive(ctx, *message) }()
		joined := false
		defer func() {
			cancel()
			_ = lock.Rollback(context.Background())
			if !joined {
				<-done
			}
		}()
		attendanceWaitBlocked(t, ctx, lock, f.pool, "finish_attendance_delivery", lease)
		attendanceWaitUntil(t, ctx, lease.Add(30*time.Millisecond))
		if err = lock.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		err, joined = <-done, true
		if !errors.Is(err, db.ErrStaleAttempt) {
			t.Error("expired original acknowledgement admitted", err)
		}
		var after []byte
		if err = f.owner.QueryRow(ctx, `SELECT jsonb_build_array(to_jsonb(q),to_jsonb(s)) FROM pgmq.q_attendance_reports q
 JOIN app.attendance_task_state s ON s.message_id=q.msg_id WHERE q.msg_id=$1`, message.ID).Scan(&after); err != nil || !bytes.Equal(before, after) {
			t.Error("expired acknowledgement changed original queue/task bytes", err)
			return
		}
		redelivery, err := queue.Next(ctx)
		if err != nil || redelivery == nil || redelivery.ID != message.ID || redelivery.OperationKey != task || redelivery.ReadCount != message.ReadCount+1 {
			t.Fatal("fresh original terminal redelivery", redelivery, err)
		}
		calls := fixture.reports.calls
		if err = worker.HandleWork(ctx, *redelivery); err != nil || fixture.reports.calls != calls {
			t.Fatal("terminal redelivery changed candidate or fetched report again", err)
		}
		for i := 0; i < 2; i++ {
			if err = queue.Archive(ctx, *redelivery); err != nil {
				t.Fatal("valid terminal redelivery/replay", err)
			}
		}
	})
}

func attendanceSecondClass(t *testing.T, fixture attendancePipelineFixture) string {
	t.Helper()
	f := fixture.f
	first, err := f.store.StaffClass(f.ctx, f.sa, f.class)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	start := first.EndsAt.Add(time.Hour)
	owner, instructor := f.actor(t, "super_admin"), f.actor(t, "instructor")
	course, err := f.accounts.CatalogueCourse(f.ctx, f.sa, first.CourseID, false)
	if err != nil {
		t.Fatal(err)
	}
	assignmentEnd := start.Add(24 * time.Hour)
	if _, err = f.accounts.CatalogueChange(f.ctx, f.sa, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_create", CourseID: first.CourseID, ExpectedRevision: course.Revision, Reason: "Independent second class instructor", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "course", ID: first.CourseID}, StartsAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond), ExpiresAt: &assignmentEnd}}); err != nil {
		t.Fatal("second instructor assignment", err)
	}
	host := func(account, provider string) string {
		t.Helper()
		hostID, requestID := uuid.NewString(), uuid.NewString()
		if _, err := f.store.ChangeHost(f.ctx, f.sa, requestID, hostID, scheduling.HostChange{AccountID: account, ProviderUserID: provider, Label: "Second class host", Enabled: true, Reason: "Independent second class provider binding"}); err != nil {
			t.Fatal(err)
		}
		yes, capacity := true, 100
		facts := live.HostFacts{UserID: provider, AccountID: "synthetic-provider-account", Email: provider + "@example.test", Active: true, Licensed: true, Capacity: &capacity, CloudRecording: &yes, AutomaticCloudRecording: &yes, ParticipantNotice: &yes, HostConfirmation: &yes, VoiceNotice: &yes, ObservedAt: time.Now().UTC()}
		if err := f.store.RecordHostFacts(f.ctx, requestID, facts); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.SetHostReadiness(f.ctx, f.sa, uuid.NewString(), hostID, scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "synthetic-approved", Reason: "Independent second class capacity"}); err != nil {
			t.Fatal(err)
		}
		return hostID
	}
	hostID := host(owner.Account.ID, "attendance-second-owner")
	host(instructor.Account.ID, "attendance-second-instructor")
	change := scheduling.Change{OperationID: id, Kind: "create", BatchID: first.BatchID, Reason: "Independent second class history", Proposal: scheduling.Proposal{Title: "Second attendance class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: hostID, InstructorID: instructor.Account.ID}}
	if _, err = f.store.ScheduleChange(f.ctx, f.sa, change); err != nil {
		t.Fatal("second schedule", err)
	}
	work, won, err := f.store.ClaimScheduleDispatch(f.ctx, id)
	if err != nil || !won {
		t.Fatal("second schedule dispatch", won, err)
	}
	no, approval, cloud := false, 1, "cloud"
	now := time.Now().UTC()
	result := scheduling.Result{Outcome: "scheduled", ObservedAt: now, Meeting: live.MeetingSnapshot{ID: "98765432102", OwnerID: work.ProviderOwnerID, Topic: work.Proposal.Title, Correlation: work.CorrelationID, Status: "waiting", Timezone: "UTC", Type: 2, StartsAt: start, DurationMinutes: 60, ObservedAt: now, Settings: live.MeetingSettings{UsePMI: &no, JoinBeforeHost: &no, ApprovalType: &approval, AutoRecording: &cloud, AlternativeHosts: []string{work.ProviderInstructorEmail}, RegistrantNotifications: &no, RegistrantConfirmation: &no, AlternativeHostNotifications: &no}}}
	if err = f.store.RecordScheduleResult(f.ctx, id, result); err != nil {
		t.Fatal("second original schedule result", err)
	}
	second := f
	second.class = id
	second.currentWindow(t, start)
	now = time.Now().UTC().Truncate(time.Millisecond)
	current, err := f.store.StaffClass(f.ctx, f.sa, id)
	if err != nil || now.Add(-time.Second).Before(current.StartsAt.Add(-scheduling.PrepareWindow)) || !now.Before(current.EndsAt) || current.HostAccountID == first.HostAccountID || current.InstructorID == first.InstructorID {
		t.Fatal("second independent current occurrence prerequisite", current, err)
	}
	for _, event := range []string{"meeting.started", "meeting.ended"} {
		object := map[string]any{"id": "98765432102", "uuid": "attendance-second-occurrence", "host_id": work.ProviderOwnerID, "type": 2, "start_time": now.Add(-time.Second).Format(time.RFC3339Nano)}
		if strings.HasSuffix(event, "ended") {
			object["end_time"] = now.Format(time.RFC3339Nano)
		}
		activitySigned(t, f, fixture.inbox, event, now, object)
	}
	return id
}
