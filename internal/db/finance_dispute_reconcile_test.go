package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestDisposableDisputeReconciliationQueuesBoundDayAndPreservesAccess(t *testing.T) {
	f, sa := reportFixture(t)
	c := reportCollection()
	if err := f.store.RecordReconciliation(f.ctx, requestReport(t, f, sa), c); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Disputes(f.ctx, sa, 10, "")
	if err != nil || len(page.Disputes) != 1 {
		t.Fatal(page, err)
	}
	d := page.Disputes[0]
	key := uuid.NewString()
	in := finance.RevisionRequest{ExpectedRevision: d.Revision}
	admin := f.actor(t, "admin")
	if _, err = f.store.QueueDisputeReconciliation(f.ctx, admin, d.ID, key, in); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("admin queued", err)
	}
	f.journal.failStage = "intent"
	op, err := f.store.QueueDisputeReconciliation(f.ctx, sa, d.ID, key, in)
	if !errors.Is(err, checkout.ErrPending) || op.OperationID != key || op.ResourceKind != "dispute" || op.ResourceID == nil || *op.ResourceID != d.ID {
		t.Fatal(op, err)
	}
	if _, err = f.store.QueueDisputeReconciliation(f.ctx, sa, d.ID, uuid.NewString(), in); err == nil {
		t.Fatal("unresolved successor")
	}
	f.journal.failStage = ""
	for range 2 {
		op, err = f.store.QueueDisputeReconciliation(f.ctx, sa, d.ID, key, in)
		if err != nil || op.Status != "confirmed" {
			t.Fatal(op, err)
		}
	}
	w, err := f.store.LoadReconciliationWork(f.ctx, key)
	if err != nil || w.Date != c.Date || w.MerchantContext != c.MerchantContext {
		t.Fatal(w, err)
	}
	current, err := f.store.Dispute(f.ctx, sa, d.ID)
	if err != nil || current.ProviderStatus != d.ProviderStatus || current.AccessSuspended != d.AccessSuspended || current.Revision != d.Revision+1 {
		t.Fatal(current, err)
	}
	c.ObservedAt = time.Now().UTC()
	c.Disputes[0].Status = "under_review"
	if err = f.store.RecordReconciliation(f.ctx, key, c); err != nil {
		t.Fatal(err)
	}
	current, err = f.store.Dispute(f.ctx, sa, d.ID)
	if err != nil || current.ProviderStatus != "under_review" || current.AccessSuspended {
		t.Fatal(current, err)
	}
	if _, err = f.store.QueueDisputeReconciliation(f.ctx, sa, d.ID, uuid.NewString(), in); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("stale revision", err)
	}
}

func TestDisposableDisputeDetailAuthorityAfterActionWait(t *testing.T) {
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "live", true: "expired"}[expire], func(t *testing.T) {
			f, sa := reportFixture(t)
			if err := f.store.RecordReconciliation(f.ctx, requestReport(t, f, sa), reportCollection()); err != nil {
				t.Fatal(err)
			}
			page, err := f.store.Disputes(f.ctx, sa, 10, "")
			if err != nil || len(page.Disputes) != 1 {
				t.Fatal(page, err)
			}
			if expire {
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", sa.ID, time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			lock, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(f.ctx)
			var blocker int
			if err = lock.QueryRow(f.ctx, "SELECT pg_backend_pid()").Scan(&blocker); err != nil {
				t.Fatal(err)
			}
			if _, err = lock.Exec(f.ctx, "SELECT request_id FROM app.finance_report_dates FOR UPDATE"); err != nil {
				t.Fatal(err)
			}
			type result struct {
				d   finance.Dispute
				err error
			}
			done := make(chan result, 1)
			go func() { d, err := f.store.Dispute(f.ctx, sa, page.Disputes[0].ID); done <- result{d, err} }()
			deadline := time.Now().Add(3 * time.Second)
			blocked := false
			for time.Now().Before(deadline) {
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))", blocker).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !blocked {
				t.Fatal("detail never reached action lock")
			}
			if expire {
				time.Sleep(1100 * time.Millisecond)
				var expiry time.Time
				if err = f.owner.QueryRow(f.ctx, "SELECT access_expires_at FROM app.identity_sessions WHERE id=$1", sa.ID).Scan(&expiry); err != nil {
					t.Fatal(err)
				}
				if time.Now().Before(expiry) {
					t.Fatal("expiry control not elapsed", time.Until(expiry))
				}
			}
			if err = lock.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			out := <-done
			if expire {
				if !errors.Is(out.err, identity.ErrSessionStale) || out.d.ID != "" {
					t.Fatal("expired detail returned", out.d.ID, out.err)
				}
			} else if out.err != nil || out.d.ID != page.Disputes[0].ID {
				t.Fatal("live detail denied", out.err)
			}
		})
	}
}
