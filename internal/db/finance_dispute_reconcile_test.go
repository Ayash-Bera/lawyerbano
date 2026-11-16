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
