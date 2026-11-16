package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/google/uuid"
)

func TestDisposableFinanceTaskDeliveryFences(t *testing.T) {
	for _, kind := range []string{"finance_report", "document_render", "export_csv"} {
		t.Run(kind, func(t *testing.T) {
			f := newFinanceFixture(t)
			q := db.NewStore(f.pool, nil)
			id := uuid.NewString()
			if _, err := f.owner.Exec(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',$1::text,'operation_key',$2::text))", kind, id); err != nil {
				t.Fatal(err)
			}
			m, err := q.Next(f.ctx)
			if err != nil || m == nil || m.Kind != kind {
				t.Fatal(m, err)
			}
			var seconds float64
			if err = f.owner.QueryRow(f.ctx, "SELECT extract(epoch from(vt-clock_timestamp())) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", m.ID).Scan(&seconds); err != nil || seconds < 80 {
				t.Fatal("render lease", seconds, err)
			}
			ctx, err := f.store.BeginPaymentDelivery(f.ctx, *m)
			if err != nil {
				t.Fatal(err)
			}
			if err = q.Archive(f.ctx, *m); !errors.Is(err, db.ErrStaleAttempt) {
				t.Fatal("uncompleted archived", err)
			}
			if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
				t.Fatal(err)
			}
			if err = f.store.CompletePaymentDelivery(ctx); !errors.Is(err, db.ErrStaleAttempt) {
				t.Fatal("expired completed", err)
			}
			next, err := q.Next(f.ctx)
			if err != nil || next == nil || next.ReadCount != m.ReadCount+1 {
				t.Fatal(next, err)
			}
			ctx, err = f.store.BeginPaymentDelivery(f.ctx, *next)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.store.CompletePaymentDelivery(ctx); err != nil {
				t.Fatal(err)
			}
			if err = q.Archive(f.ctx, *m); !errors.Is(err, db.ErrStaleAttempt) {
				t.Fatal("old archived", err)
			}
			if err = q.Archive(f.ctx, *next); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDisposableFinanceTaskDocumentGenerations(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	f.approveDocument(t, d.ID, f.documentSeries(t, "invoice"), o.Order.Quote.TotalPaise)
	first, second := uuid.NewString(), uuid.NewString()
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, first, finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.EnqueueFinanceTasks(f.ctx, false, false, 10); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_job_schedules").Scan(&n); err != nil || n != 0 {
		t.Fatal("disabled schedule", n, err)
	}
	if err := f.store.EnqueueFinanceTasks(f.ctx, false, true, 1); err != nil {
		t.Fatal(err)
	}
	q := db.NewStore(f.pool, nil)
	msg, err := q.Next(f.ctx)
	if err != nil || msg == nil || msg.Kind != "document_render" || msg.OperationKey != first {
		t.Fatal(msg, err)
	}
	ctx, err := f.store.BeginPaymentDelivery(f.ctx, *msg)
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.store.FinanceTask(ctx, *msg)
	if err != nil || task.ID != d.ID || task.RequestID != first {
		t.Fatal(task, err)
	}
	if err = f.store.RecordDocumentResult(f.ctx, d.ID, first, finance.DocumentResult{ErrorCode: "E_TEXT_FIDELITY"}); err != nil {
		t.Fatal(err)
	}
	d, err = f.store.Document(f.ctx, sa, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, second, finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
		t.Fatal(err)
	}
	if err = f.store.EnqueueFinanceTasks(f.ctx, false, true, 1); err != nil {
		t.Fatal(err)
	}
	current, err := q.Next(f.ctx)
	if err != nil || current == nil || current.OperationKey != second {
		t.Fatal("old scheduled generation starved new work", current, err)
	}
	unchanged, err := f.store.FinanceTask(ctx, *msg)
	if err != nil || unchanged.ID != task.ID || unchanged.RequestID != task.RequestID || !unchanged.Done {
		t.Fatal("delivery association changed", unchanged, err)
	}
	forged := *msg
	forged.OperationKey = second
	if _, err := f.store.FinanceTask(ctx, forged); err == nil {
		t.Fatal("foreign request accepted by old delivery")
	}
	if _, err := f.pool.Exec(f.ctx, "SELECT app.enqueue_finance_job('document_render',$1,$2)", uuid.NewString(), second); err == nil {
		t.Fatal("foreign target scheduled")
	}
}

func TestDisposableFinanceTaskExportSchedulesOnce(t *testing.T) {
	f := exportFixture(t)
	id := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, f.session, id, exportRequest()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.store.EnqueueFinanceTasks(f.ctx, false, true, 10); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_job_schedules WHERE kind='export_csv' AND target_id=$1 AND request_operation_id=$1", id).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	f.journal.mu.Lock()
	delete(f.journal.records, id+"applied")
	f.journal.mu.Unlock()
	if err := f.store.EnqueueFinanceTasks(f.ctx, false, true, 10); err == nil {
		t.Fatal("missing financial evidence scheduled")
	}
}

func TestDisposableFinanceTaskScheduleBindsOriginalRequest(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	for range 2 {
		if err := f.store.EnqueueFinanceTasks(f.ctx, true, false, 10); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE message->>'kind'='finance_report' AND message->>'operation_key'=$1", id).Scan(&n); err != nil || n != 1 {
		t.Fatal("duplicate job", n, err)
	}
	if err := f.store.RecordReconciliation(f.ctx, id, reportCollection()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.EnqueueFinanceTasks(f.ctx, true, false, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.EnqueueFinanceTasks(f.ctx, true, false, 10); err == nil {
		t.Fatal("held schedule accepted")
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE app.finance_job_schedules SET scheduled_at=$1", time.Now()); err == nil {
		t.Fatal("runtime rewrote schedule")
	}
}
