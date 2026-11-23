package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/google/uuid"
)

func TestDisposableOperationalSignals(t *testing.T) {
	f := newFinanceFixture(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.owner.Exec(f.ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("TRUNCATE app.operational_observations,app.job_failures,pgmq.q_lawyerbano_jobs")
	t.Cleanup(func() {
		if _, err := f.owner.Exec(f.ctx, "TRUNCATE app.operational_observations,app.job_failures"); err != nil {
			t.Error(err)
		}
	})
	s := db.NewOperationalStore(f.pool, f.accounts)
	at := time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)
	o := observability.Observation{Key: observability.Key{Signal: observability.WorkerHeartbeat, Component: observability.Main}, Value: 1, ObservedAt: at, Complete: true}
	if err := s.WriteObservation(f.ctx, o); err != nil {
		t.Fatal(err)
	}
	older := o
	older.ObservedAt = at.Add(-time.Minute)
	older.Complete = false
	if err := s.WriteObservation(f.ctx, older); err != nil {
		t.Fatal(err)
	}
	var persisted time.Time
	var complete bool
	if err := f.pool.QueryRow(f.ctx, "SELECT observed_at,complete FROM app.operational_observations").Scan(&persisted, &complete); err != nil || !persisted.Equal(at) || !complete {
		t.Fatal("old observation replaced new", err)
	}
	o.Complete = false
	if err := s.WriteObservation(f.ctx, o); err != nil {
		t.Fatal(err)
	}
	o.Complete = true
	if err := s.WriteObservation(f.ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, "SELECT complete FROM app.operational_observations").Scan(&complete); err != nil || complete {
		t.Fatal("same-time completion erased incomplete evidence", err)
	}
	gauge := observability.Observation{Key: observability.Key{Signal: observability.QueueAge, Component: observability.Main}, Value: 1, ObservedAt: at, Complete: true}
	if err := s.WriteObservation(f.ctx, gauge); err != nil {
		t.Fatal(err)
	}
	gauge.Value = 2
	if err := s.WriteObservation(f.ctx, gauge); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(f.ctx, "SELECT complete FROM app.operational_observations WHERE signal='queue_age_seconds'").Scan(&complete); err != nil || complete {
		t.Fatal("same-time conflict stayed complete", err)
	}
	future := o
	future.ObservedAt = time.Now().Add(time.Hour)
	if err := s.WriteObservation(f.ctx, future); err == nil {
		t.Fatal("future observation accepted")
	}
	for _, query := range []string{
		"DELETE FROM app.operational_observations",
		"UPDATE app.operational_observations SET signal='queue_age_seconds'",
		"INSERT INTO app.operational_observations VALUES('raw-token','main',1,clock_timestamp(),true)",
		"UPDATE app.operational_observations SET observed_at=observed_at-interval '1 hour'",
	} {
		if _, err := f.pool.Exec(f.ctx, query); err == nil {
			t.Fatal("unsafe runtime write accepted", query)
		}
	}
	var forced bool
	if err := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity AND relforcerowsecurity FROM pg_class WHERE oid='app.operational_observations'::regclass").Scan(&forced); err != nil || !forced {
		t.Fatal("RLS absent", err)
	}
	var publicExecute bool
	if err := f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_proc p CROSS JOIN LATERAL aclexplode(p.proacl) a WHERE p.oid='app.operational_queue_sample()'::regprocedure AND a.grantee=0 AND a.privilege_type='EXECUTE')").Scan(&publicExecute); err != nil || publicExecute {
		t.Fatal("public queue metrics", err)
	}

	samples, err := s.QueueObservations(f.ctx)
	if err != nil || len(samples) != 2 || samples[0].Value != 0 || !samples[0].Complete {
		t.Fatal("empty queue measurement", samples, err)
	}
	var message int64
	if err := f.owner.QueryRow(f.ctx, `SELECT pgmq.send('lawyerbano_jobs','{"kind":"private-test","operation_key":"private-key"}')`).Scan(&message); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE pgmq.q_lawyerbano_jobs SET enqueued_at=clock_timestamp()-interval '2 minutes' WHERE msg_id=$1", message)
	exec("INSERT INTO app.job_failures(msg_id,read_count,reason,terminal) VALUES($1,1,'handler_failed',false)", message)
	samples, err = s.QueueObservations(f.ctx)
	if err != nil || samples[0].Value < 120 || samples[1].Value != 1 || !samples[0].Complete || samples[0].Component != observability.Main {
		t.Fatal("reached age/failure missing", samples, err)
	}
	var reads int
	if err := f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", message).Scan(&reads); err != nil || reads != 0 {
		t.Fatal("monitor consumed message", err)
	}
	exec("UPDATE app.job_failures SET recorded_at=clock_timestamp()-interval '16 minutes' WHERE msg_id=$1", message)
	samples, err = s.QueueObservations(f.ctx)
	if err != nil || samples[1].Value != 0 {
		t.Fatal("failure window not enforced", samples, err)
	}
	exec(`SELECT pgmq.send('lawyerbano_jobs','{"kind":"private-test"}') FROM generate_series(1,10000)`)
	samples, err = s.QueueObservations(f.ctx)
	if err != nil || samples[0].Complete || samples[1].Complete {
		t.Fatal("saturated inventory reported complete", samples, err)
	}
	exec("TRUNCATE pgmq.q_lawyerbano_jobs")

	exec("UPDATE app.recovery_barrier SET held=false")
	if _, err := s.OperationalObservations(f.ctx, f.session); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("student read monitoring", err)
	}
	if _, err := f.accounts.Bootstrap(f.ctx, f.session.Account.ID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	rows, err := s.OperationalObservations(f.ctx, f.session)
	if err != nil || len(rows) != 2 || rows[0].Complete || rows[1].Complete {
		t.Fatal("authorized current snapshot", rows, err)
	}
	exec("UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
	if _, err := s.OperationalObservations(f.ctx, f.session); err == nil {
		t.Fatal("blocked account read monitoring")
	}
	exec("UPDATE app.accounts SET blocked=false WHERE id=$1", f.session.Account.ID)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.OperationalObservations(f.ctx, f.session); done <- err }()
	waited := false
	for i := 0; i < 100; i++ {
		var waiting bool
		err = f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pid<>pg_backend_pid() AND usename=current_user AND wait_event_type='Lock' AND query LIKE '%security_guard%FOR UPDATE%')`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			waited = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waited {
		t.Fatal("operational guard wait not reached")
	}
	bounded, cancel := context.WithTimeout(f.ctx, time.Second)
	_, err = tx.Exec(bounded, "UPDATE app.recovery_barrier SET held=true")
	cancel()
	if err != nil {
		t.Fatal("monitor inverted security/recovery lock order", err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, identity.ErrRecoveryUnavailable) {
			t.Fatal("post-wait recovery hold missed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked monitoring read did not finish")
	}
	if _, err := s.OperationalObservations(f.ctx, f.session); !errors.Is(err, identity.ErrRecoveryUnavailable) {
		t.Fatal("held recovery read monitoring", err)
	}
}
