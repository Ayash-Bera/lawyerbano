package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
)

func TestDisposablePGMQGenericAndProductReadRetryArchive(t *testing.T) {
	f := newFinanceFixture(t)
	q := db.NewStore(f.pool, nil)
	if e := q.EnqueueCleanup(f.ctx); e != nil {
		t.Fatal(e)
	}
	old, e := q.Next(f.ctx)
	if e != nil || old == nil {
		t.Fatal(old, e)
	}
	var first, lease time.Time
	if e = f.owner.QueryRow(f.ctx, "SELECT last_read_at,vt FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", old.ID).Scan(&first, &lease); e != nil {
		t.Fatal("generic reader did not write metadata", e)
	}
	if lease.Sub(first) < 29*time.Second || lease.Sub(first) > 31*time.Second {
		t.Fatal("generic lease", lease.Sub(first))
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", old.ID); e != nil {
		t.Fatal(e)
	}
	current := *old
	if e = f.pool.QueryRow(f.ctx, "SELECT msg_id,read_count FROM app.read_product_job(false,false,false,false,false)").Scan(&current.ID, &current.ReadCount); e != nil {
		t.Fatal("product retry", e)
	}
	var second time.Time
	if e = f.owner.QueryRow(f.ctx, "SELECT last_read_at,vt FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", current.ID).Scan(&second, &lease); e != nil {
		t.Fatal(e)
	}
	if current.ID != old.ID || current.ReadCount != old.ReadCount+1 || !second.After(first) || lease.Sub(second) < 29*time.Second || lease.Sub(second) > 31*time.Second {
		t.Fatal("product metadata/lease did not advance", current, first, second, lease)
	}
	if e = q.Archive(f.ctx, *old); !errors.Is(e, db.ErrStaleAttempt) {
		t.Fatal("stale archive accepted", e)
	}
	if e = q.Archive(f.ctx, current); e != nil {
		t.Fatal("current archive", e)
	}
	var reads int
	var remains bool
	if e = f.owner.QueryRow(f.ctx, "SELECT read_ct,EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1) FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1", current.ID).Scan(&reads, &remains); e != nil || reads != 2 || remains {
		t.Fatal("archive evidence", reads, remains, e)
	}
	t.Log("generic/product claims set last_read_at, retry advances timestamp/count/lease, stale archive denied, current delivery archived")
}

func TestDisposablePGMQAttendanceReadDeadlineRetryArchive(t *testing.T) {
	fixture := newAttendancePipelineFixture(t)
	f, s := fixture.f, fixture.store
	if _, e := s.Reconcile(f.ctx, f.sa, uuid.NewString(), f.class, attendance.ReconcileRequest{ExpectedClassRevision: 1, Reason: "Queue delivery metadata check"}); e != nil {
		t.Fatal(e)
	}
	q := db.NewAttendanceQueue(s)
	old, e := q.Next(f.ctx)
	if e != nil || old == nil {
		t.Fatal(old, e)
	}
	var first, lease time.Time
	if e = f.owner.QueryRow(f.ctx, "SELECT last_read_at,vt FROM pgmq.q_attendance_reports WHERE msg_id=$1", old.ID).Scan(&first, &lease); e != nil {
		t.Fatal("attendance reader did not write metadata", e)
	}
	deadline, e := s.DeliveryDeadline(f.ctx, *old)
	if e != nil || deadline.Sub(first) != 60*time.Second || lease.Sub(first) < 74*time.Second || lease.Sub(first) > 76*time.Second {
		t.Fatal("attendance deadline consumer", deadline.Sub(first), lease.Sub(first), e)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE pgmq.q_attendance_reports SET last_read_at=NULL WHERE msg_id=$1", old.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.DeliveryDeadline(f.ctx, *old); !errors.Is(e, db.ErrStaleAttempt) {
		t.Fatal("missing read timestamp admitted", e)
	}
	worker := attendance.Worker{Repository: s, Reports: fixture.reports}
	if e = worker.HandleWork(f.ctx, *old); e == nil || fixture.reports.calls != 0 {
		t.Fatal("missing timestamp reached report provider", e, fixture.reports.calls)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE pgmq.q_attendance_reports SET last_read_at=$2 WHERE msg_id=$1", old.ID, first); e != nil {
		t.Fatal(e)
	}
	var claimed *time.Time
	if e = f.pool.QueryRow(f.ctx, "SELECT app.claim_attendance_delivery($1,$2,$3)", old.ID, old.ReadCount, old.OperationKey).Scan(&claimed); e != nil || claimed == nil {
		t.Fatal("claim retryable delivery", claimed, e)
	}
	if e = q.Fail(f.ctx, *old, "provider_unavailable", false); e != nil {
		t.Fatal("retain retryable delivery", e)
	}
	if premature, e := q.Next(f.ctx); e != nil || premature != nil {
		t.Fatal("retry became visible before lease expiry", premature, e)
	}
	var retainedRead, retainedLease time.Time
	if e = f.owner.QueryRow(f.ctx, "SELECT last_read_at,vt FROM pgmq.q_attendance_reports WHERE msg_id=$1", old.ID).Scan(&retainedRead, &retainedLease); e != nil || !retainedRead.Equal(first) || !retainedLease.Equal(lease) {
		t.Fatal("retry changed original timing", retainedRead, retainedLease, e)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE pgmq.q_attendance_reports SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", old.ID); e != nil {
		t.Fatal(e)
	}
	current, e := q.Next(f.ctx)
	if e != nil || current == nil || current.ID != old.ID || current.ReadCount != old.ReadCount+1 {
		t.Fatal("attendance retry", current, e)
	}
	var second time.Time
	if e = f.owner.QueryRow(f.ctx, "SELECT last_read_at,vt FROM pgmq.q_attendance_reports WHERE msg_id=$1", current.ID).Scan(&second, &lease); e != nil {
		t.Fatal(e)
	}
	deadline, e = s.DeliveryDeadline(f.ctx, *current)
	if e != nil || !second.After(first) || deadline.Sub(second) != 60*time.Second || lease.Sub(second) < 74*time.Second || lease.Sub(second) > 76*time.Second {
		t.Fatal("retry deadline consumer", deadline.Sub(second), lease.Sub(second), e)
	}
	if _, e = s.DeliveryDeadline(f.ctx, *old); !errors.Is(e, db.ErrStaleAttempt) {
		t.Fatal("stale deadline accepted", e)
	}
	if e = worker.HandleWork(f.ctx, *current); e != nil {
		t.Fatal("actual attendance processing", e)
	}
	if e = q.Archive(f.ctx, *old); !errors.Is(e, db.ErrStaleAttempt) {
		t.Fatal("stale attendance archive accepted", e)
	}
	if e = q.Archive(f.ctx, *current); e != nil {
		t.Fatal("current attendance archive", e)
	}
	if e = q.Archive(f.ctx, *current); e != nil {
		t.Fatal("original archive replay", e)
	}
	var reads int
	var remains bool
	if e = f.owner.QueryRow(f.ctx, "SELECT read_ct,EXISTS(SELECT 1 FROM pgmq.q_attendance_reports WHERE msg_id=$1) FROM pgmq.a_attendance_reports WHERE msg_id=$1", current.ID).Scan(&reads, &remains); e != nil || reads != 2 || remains {
		t.Fatal("attendance archive evidence", reads, remains, e)
	}
	t.Log("attendance claims set last_read_at, delivery deadline equals timestamp plus60s, retry advances timestamp/count/lease, stale deadline/archive denied, current delivery processed and archived")
}

func TestDisposablePGMQAttendanceDeliveryLimit(t *testing.T) {
	fixture := newAttendancePipelineFixture(t)
	f, s := fixture.f, fixture.store
	if _, err := s.Reconcile(f.ctx, f.sa, uuid.NewString(), f.class, attendance.ReconcileRequest{ExpectedClassRevision: 1, Reason: "Bound queue redelivery"}); err != nil {
		t.Fatal(err)
	}
	q := db.NewAttendanceQueue(s)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	if message, err := q.Next(f.ctx); err != nil || message != nil {
		t.Fatal("recovery hold admitted delivery", message, err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	var id int64
	for delivery := 1; delivery <= attendance.MaxPageDeliveries; delivery++ {
		message, err := q.Next(f.ctx)
		if err != nil || message == nil || message.ReadCount != delivery || (id != 0 && message.ID != id) {
			t.Fatal("bounded redelivery", delivery, message, err)
		}
		id = message.ID
		var claimed *time.Time
		if err = f.pool.QueryRow(f.ctx, "SELECT app.claim_attendance_delivery($1,$2,$3)", id, delivery, message.OperationKey).Scan(&claimed); err != nil || claimed == nil {
			t.Fatal("claim delivery", claimed, err)
		}
		if err = q.Fail(f.ctx, *message, "provider_unavailable", false); err != nil {
			t.Fatal("retry delivery", err)
		}
		if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_attendance_reports SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", id); err != nil {
			t.Fatal(err)
		}
	}
	if message, err := q.Next(f.ctx); err != nil || message != nil {
		t.Fatal("delivery limit exceeded", message, err)
	}
	var retired bool
	if err := f.owner.QueryRow(f.ctx, `SELECT s.state='held' AND s.reason='delivery_limit' AND a.read_ct=5
 AND NOT EXISTS(SELECT 1 FROM pgmq.q_attendance_reports WHERE msg_id=$1)
 FROM app.attendance_task_state s JOIN pgmq.a_attendance_reports a ON a.msg_id=s.message_id
 WHERE s.message_id=$1`, id).Scan(&retired); err != nil || !retired {
		t.Fatal("delivery limit did not retain archive evidence", retired, err)
	}
}
