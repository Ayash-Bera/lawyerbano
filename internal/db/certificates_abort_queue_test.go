package db

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type certificateAbortDrainTrace struct {
	once    sync.Once
	pid     chan uint32
	proceed chan struct{}
}

func (tr *certificateAbortDrainTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == "SELECT app.exhaust_aborted_certificate_task($1)" {
		tr.once.Do(func() {
			tr.pid <- conn.PgConn().PID()
			select {
			case <-tr.proceed:
			case <-ctx.Done():
			}
		})
	}
	return ctx
}

func (*certificateAbortDrainTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func certificateQueuedPreparation(t *testing.T, kind string) (certificateLifecycleFixture, jobs.Message, certificateOperation) {
	t.Helper()
	f := newCertificateLifecycleFixture(t)
	if _, err := f.cert.Change(f.ctx, f.session, f.finalization); err != nil {
		t.Fatal(err)
	}
	task, operationKind := f.finalization.Key, "evaluate"
	if kind == "render" {
		f.run(t, task)
		evaluation := certificateTaskID(f.finalization.Key, "enrollment", f.order)
		f.run(t, evaluation)
		if err := f.owner.QueryRow(f.ctx, "SELECT id FROM app.certificate_tasks WHERE source_operation=$1 AND kind='certificate_render'", certificateTaskID(evaluation, "operation", "evaluate")).Scan(&task); err != nil {
			t.Fatal(err)
		}
		operationKind = "render_reserve"
	}
	m := f.read(t, task)
	j := f.cert.journal.(*liveTestJournal)
	j.fail = "intent"
	if err := f.worker.HandleWork(f.ctx, m); !errors.Is(err, certificates.ErrRecovery) {
		t.Fatal("prepared queue intent interruption", err)
	}
	op := certificateHistoricalWindow(t, f.ctx, f.owner, j, certificateTaskID(task, "operation", operationKind))
	if op.TaskID != task || op.State != "prepared" {
		t.Fatal("original queued preparation", op.TaskID, op.State)
	}
	return f, m, op
}

func certificateQueueState(t *testing.T, f certificateLifecycleFixture, m jobs.Message) (bool, bool, string) {
	t.Helper()
	var active, archived bool
	var state string
	err := f.owner.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1),
 EXISTS(SELECT 1 FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1),state FROM app.certificate_tasks WHERE id=$2`, m.ID, m.OperationKey).Scan(&active, &archived, &state)
	if err != nil {
		t.Fatal(err)
	}
	return active, archived, state
}

func TestDisposableCertificateQueuedAbortRecovery(t *testing.T) {
	for _, kind := range []string{"evaluate", "render"} {
		t.Run(kind, func(t *testing.T) {
			f, m, original := certificateQueuedPreparation(t, kind)
			j := f.cert.journal.(*liveTestJournal)
			j.fail = "applied"
			if err := f.cert.ReconcileCertificates(f.ctx); err == nil {
				t.Fatal("missing abort receipt succeeded")
			}
			if active, archived, state := certificateQueueState(t, f, m); !active || archived || state != "running" {
				t.Fatal("unconfirmed abort drained task", active, archived, state)
			}
			j.fail = ""
			if err := f.cert.ReconcileCertificates(f.ctx); err != nil {
				t.Fatal("original queued abort recovery", err)
			}
			if active, archived, state := certificateQueueState(t, f, m); active || !archived || state != "exhausted" {
				t.Fatal("confirmed queued abort left active message", active, archived, state)
			}
			closed, err := scanCertificateOperation(f.owner.QueryRow(f.ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", original.ID))
			if err != nil || closed.State != "confirmed" || !bytes.Equal(original.Intent, closed.Intent) || closed.TaskID != m.OperationKey {
				t.Fatal("original abort history changed", closed.State, err)
			}
			var count int
			if err = f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1 AND message=jsonb_build_object('kind',$2::text,'operation_key',$3::text)", m.ID, m.Kind, m.OperationKey).Scan(&count); err != nil || count != m.ReadCount {
				t.Fatal("original delivery archive changed", count, err)
			}
			if err = f.cert.ReconcileCertificates(f.ctx); err != nil {
				t.Fatal("repeated reconciliation", err)
			}
			if _, err = f.cert.proof(f.ctx, "", ""); err != nil {
				t.Fatal("retained abort receipts", err)
			}
			if err = f.worker.HandleWork(f.ctx, m); err == nil {
				t.Fatal("aborted task executed again")
			}
			if len(f.objects.bodies) != 0 {
				t.Fatal("aborted task stored artifact")
			}
		})
	}
}

func TestDisposableCertificateAbortDrainGuards(t *testing.T) {
	f, m, original := certificateQueuedPreparation(t, "evaluate")
	j := f.cert.journal.(*liveTestJournal)
	if _, err := f.cert.pool.Exec(f.ctx, "SELECT app.exhaust_aborted_certificate_task($1)", original.ID); err == nil {
		t.Fatal("unconfirmed abort authorized drain")
	}
	j.fail = "applied"
	if err := f.cert.ReconcileCertificates(f.ctx); err == nil {
		t.Fatal("missing abort receipt succeeded")
	}
	stale := m
	stale.ReadCount++
	if err := f.cert.Fail(f.ctx, stale, "TEST ONLY stale delivery", true); !errors.Is(err, certificates.ErrStale) {
		t.Fatal("foreign delivery drained original", err)
	}
	var foreign int64
	if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind','certificate_evaluate','operation_key',$1::text))", uuid.NewString()).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	j.fail = ""
	for _, attack := range []struct{ name, query string }{
		{"foreign task", "UPDATE pgmq.q_lawyerbano_jobs SET message=jsonb_set(message,'{operation_key}',to_jsonb($2::text)) WHERE msg_id=$1"},
		{"foreign kind", "UPDATE pgmq.q_lawyerbano_jobs SET message=jsonb_set(message,'{kind}',to_jsonb($2::text)) WHERE msg_id=$1"},
		{"rewound delivery", "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=0 WHERE msg_id=$1 AND $2::text<>''"},
	} {
		if _, err := f.owner.Exec(f.ctx, attack.query, m.ID, uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		if err := f.cert.ReconcileCertificates(f.ctx); err == nil {
			t.Fatal("invalid queue association drained", attack.name)
		}
		if active, archived, state := certificateQueueState(t, f, m); !active || archived || state != "running" {
			t.Fatal("failed drain committed", attack.name, active, archived, state)
		}
		if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET message=jsonb_build_object('kind',$2::text,'operation_key',$3::text),read_ct=$4 WHERE msg_id=$1", m.ID, m.Kind, m.OperationKey, m.ReadCount); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(f.ctx)
	if _, err = lock.Exec(f.ctx, "SELECT msg_id FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1 FOR UPDATE", m.ID); err != nil {
		t.Fatal(err)
	}
	tr := &certificateAbortDrainTrace{pid: make(chan uint32, 1), proceed: make(chan struct{})}
	config := f.cert.pool.Config()
	config.ConnConfig.Tracer = tr
	pool, err := pgxpool.NewWithConfig(f.ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	originalPool := f.cert.pool
	f.cert.pool = pool
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.cert.ReconcileCertificates(ctx) }()
	var target uint32
	select {
	case target = <-tr.pid:
	case err = <-done:
		t.Fatal("drain query not reached", err)
	case <-ctx.Done():
		t.Fatal("drain query deadline", ctx.Err())
	}
	if target == f.owner.PgConn().PID() || config.ConnConfig.User == f.owner.Config().User {
		t.Fatal("drain requires distinct owner and runtime backends")
	}
	reached := false
	observe := func() error {
		return lock.QueryRow(f.ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1))", int32(target)).Scan(&reached)
	}
	if err = observe(); err != nil || reached {
		t.Fatal("pre-query blocker observation", reached, err)
	}
	close(tr.proceed)
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); {
		if err = observe(); err != nil {
			t.Fatal(err)
		}
		if reached {
			break
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	cancel()
	if err = <-done; !reached || err == nil {
		t.Fatal("queue lock cancellation boundary", reached, err)
	}
	f.cert.pool = originalPool
	if err = lock.Rollback(f.ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal(err)
	}
	if active, archived, state := certificateQueueState(t, f, m); !active || archived || state != "running" {
		t.Fatal("canceled drain committed", active, archived, state)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
		t.Fatal(err)
	}
	if err = f.cert.Fail(f.ctx, m, "TEST ONLY expired lease", true); !errors.Is(err, certificates.ErrStale) {
		t.Fatal("expired worker lease became cleanup authority", err)
	}
	if err = f.cert.ReconcileCertificates(f.ctx); err != nil {
		t.Fatal("confirmed abort drains without worker lease", err)
	}
	if active, archived, state := certificateQueueState(t, f, m); active || !archived || state != "exhausted" {
		t.Fatal("restored original drain", active, archived, state)
	}
	results := make(chan error, 2)
	for n := 0; n < 2; n++ {
		go func() {
			_, err := f.cert.pool.Exec(f.ctx, "SELECT app.exhaust_aborted_certificate_task($1)", original.ID)
			results <- err
		}()
	}
	for n := 0; n < 2; n++ {
		if err = <-results; err != nil {
			t.Fatal("concurrent original drain replay", err)
		}
	}
	var retained bool
	if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1)", foreign).Scan(&retained); err != nil || !retained {
		t.Fatal("unrelated message removed", retained, err)
	}
	if _, err = f.cert.pool.Exec(f.ctx, "SELECT app.exhaust_aborted_certificate_task($1)", f.finalization.Key); err == nil {
		t.Fatal("successful foreign original authorized drain")
	}
}
