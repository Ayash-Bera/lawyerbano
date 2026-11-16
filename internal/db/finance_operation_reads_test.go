package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestDisposableFinanceOperationResourceAuthority(t *testing.T) {
	t.Run("document and grant", func(t *testing.T) {
		f := newFinanceFixture(t)
		d := readyDownloadDocument(t, f)
		key := uuid.NewString()
		if _, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, key, finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{*d.LastOperationID, key} {
			op, err := f.store.FinanceOperation(f.ctx, f.session, id)
			if err != nil || op.Status != "confirmed" || op.ResourceKind != "document" || op.ResourceID == nil || *op.ResourceID != d.ID {
				t.Fatal(op, err)
			}
		}
		foreign := f.actor(t, "student")
		if _, err := f.store.FinanceOperation(f.ctx, foreign, key); !errors.Is(err, checkout.ErrNotFound) {
			t.Fatal("foreign grant receipt", err)
		}
	})
	t.Run("export pending and owned history", func(t *testing.T) {
		f := exportFixture(t)
		id := uuid.NewString()
		f.journal.failStage = "intent"
		if _, err := f.store.CreateExport(f.ctx, f.session, id, exportRequest()); !errors.Is(err, checkout.ErrPending) {
			t.Fatal(err)
		}
		op, err := f.store.FinanceOperation(f.ctx, f.session, id)
		if err != nil || op.Status != "pending" || op.ResourceKind != "export" || op.ResourceID == nil || *op.ResourceID != id {
			t.Fatal(op, err)
		}
		foreign := f.actor(t, "super_admin")
		if _, err = f.store.FinanceOperation(f.ctx, foreign, id); !errors.Is(err, checkout.ErrNotFound) {
			t.Fatal("foreign export receipt", err)
		}
		if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.FinanceOperation(f.ctx, f.session, id); !errors.Is(err, identity.ErrSessionStale) {
			t.Fatal("stale receipt", err)
		}
	})
	t.Run("staff reports and disputes", func(t *testing.T) {
		f, sa := reportFixture(t)
		id := requestReport(t, f, sa)
		if err := f.store.RecordReconciliation(f.ctx, id, reportCollection()); err != nil {
			t.Fatal(err)
		}
		page, err := f.store.Disputes(f.ctx, sa, 10, "")
		if err != nil || len(page.Disputes) != 1 {
			t.Fatal(page, err)
		}
		d := page.Disputes[0]
		key := uuid.NewString()
		if _, err = f.store.ReviewDispute(f.ctx, sa, d.ID, key, finance.ReasonRequest{ExpectedRevision: d.Revision, Reason: "Local reviewed evidence"}); err != nil {
			t.Fatal(err)
		}
		admin := f.actor(t, "admin")
		for _, tc := range []struct{ id, kind, resource string }{{id, "reconciliation", id}, {key, "dispute", d.ID}} {
			op, err := f.store.FinanceOperation(f.ctx, admin, tc.id)
			if err != nil || op.Status != "confirmed" || op.ResourceKind != tc.kind || op.ResourceID == nil || *op.ResourceID != tc.resource {
				t.Fatal(op, err)
			}
			if _, err = f.store.FinanceOperation(f.ctx, f.session, tc.id); !errors.Is(err, identity.ErrForbidden) {
				t.Fatal("student staff receipt", err)
			}
		}
	})
}
