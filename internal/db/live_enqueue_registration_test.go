package db_test

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func TestDisposableLiveEnqueueRegistrationStages(t *testing.T) {
	f := newRegistrationFixture(t)
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_jobs,app.live_job_schedules,app.live_delivery_attempts"); err != nil {
		t.Fatal(err)
	}
	permit := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal(err)
	}
	assert := func(stage int64, want int) {
		t.Helper()
		var count int
		if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_job_schedules s JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=s.message_id WHERE s.kind='live_permit_registration' AND s.operation_key=$1 AND s.generation=$2 AND q.message=jsonb_build_object('kind',s.kind,'operation_key',s.operation_key::text)", permit, stage).Scan(&count); err != nil || count != want {
			t.Fatal("permit stage", stage, count, err)
		}
	}
	if err := f.store.EnqueueLiveTasks(f.ctx, true, true, false, 100); err != nil {
		t.Fatal(err)
	}
	assert(0, 0)
	for range 2 {
		if err := f.store.EnqueueLiveTasks(f.ctx, true, true, true, 100); err != nil {
			t.Fatal(err)
		}
	}
	assert(0, 1)
	assert(1, 0)
	create, err := f.store.PrepareRegistration(f.ctx, permit)
	if err != nil {
		t.Fatal(err)
	}
	w, won, err := f.store.ClaimRegistrationDispatch(f.ctx, create)
	if err != nil || !won {
		t.Fatal("create permission", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, create, live.RegistrationResult{Outcome: "pending", RegistrantID: "enqueue-student", Email: w.Email, Status: "pending", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = f.store.EnqueueLiveTasks(f.ctx, true, true, true, 100); err != nil {
			t.Fatal(err)
		}
	}
	assert(0, 1)
	assert(1, 1)
	approve, err := f.store.PrepareRegistration(f.ctx, permit)
	if err != nil || approve == create {
		t.Fatal("separate approval", err)
	}
	w, won, err = f.store.ClaimRegistrationDispatch(f.ctx, approve)
	if err != nil || !won || w.Action != "approve" {
		t.Fatal("approve permission", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, approve, live.RegistrationResult{Outcome: "approved", RegistrantID: "enqueue-student", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ConsumePermit(f.ctx, f.session, permit); err != nil {
		t.Fatal(err)
	}
	if err = f.store.EnqueueLiveTasks(f.ctx, true, true, true, 100); err != nil {
		t.Fatal(err)
	}
	assert(1, 1)
	if _, err = f.pool.Exec(f.ctx, "SELECT app.enqueue_live_job('live_permit_registration',$1,2)", permit); err == nil {
		t.Fatal("unbounded permit stage")
	}
}

func TestDisposableLiveEnqueueRegistrationUncertain(t *testing.T) {
	f := newRegistrationFixture(t)
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_jobs,app.live_job_schedules,app.live_delivery_attempts"); err != nil {
		t.Fatal(err)
	}
	permit := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal(err)
	}
	request, err := f.store.PrepareRegistration(f.ctx, permit)
	if err != nil {
		t.Fatal(err)
	}
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, request); err != nil || !won {
		t.Fatal(won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, request, live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err = f.store.EnqueueLiveTasks(f.ctx, true, true, true, 100); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_job_schedules").Scan(&count); err != nil || count != 0 {
		t.Fatal("uncertain registration minted continuation", count, err)
	}
}
