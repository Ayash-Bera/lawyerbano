package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func readyDownloadDocument(t *testing.T, f financeFixture) finance.Document {
	t.Helper()
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	f.approveDocument(t, d.ID, f.documentSeries(t, "invoice"), o.Order.Quote.TotalPaise)
	op := uuid.NewString()
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
		t.Fatal(err)
	}
	a := documentFixtureArtifact(d.ID)
	if err := f.store.RecordDocumentResult(f.ctx, d.ID, op, finance.DocumentResult{Artifact: &a}); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.Document(f.ctx, f.session, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDisposableDownloadGrantResumeRequiresPredecessorEvidence(t *testing.T) {
	f := newFinanceFixture(t)
	d := readyDownloadDocument(t, f)
	key := uuid.NewString()
	in := finance.RevisionRequest{ExpectedRevision: d.Revision}
	f.journal.failStage = "intent"
	if _, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, key, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	f.journal.failStage = ""
	var predecessor string
	if err := f.pool.QueryRow(f.ctx, "SELECT source_operation_id FROM app.finance_documents WHERE id=$1", d.ID).Scan(&predecessor); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	evidence := f.journal.records[predecessor+"applied"]
	delete(f.journal.records, predecessor+"applied")
	f.journal.mu.Unlock()
	if _, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, key, in); err == nil {
		t.Fatal("missing predecessor accepted")
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_downloads WHERE id=$1", key).Scan(&count); err != nil || count != 0 {
		t.Fatal("grant applied without predecessor evidence", count, err)
	}
	f.journal.mu.Lock()
	f.journal.records[predecessor+"applied"] = evidence
	f.journal.mu.Unlock()
	if _, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, key, in); err != nil {
		t.Fatal("healthy original replay", err)
	}
}

func TestDisposableDownloadGrantRealClockExpiryAndExplicitRenewal(t *testing.T) {
	f := newFinanceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	f.ctx = ctx
	d := readyDownloadDocument(t, f)
	key := uuid.NewString()
	in := finance.RevisionRequest{ExpectedRevision: d.Revision}
	g, err := f.store.CreateDocumentDownload(ctx, f.session, d.ID, key, in)
	if err != nil {
		t.Fatal(err)
	}
	var remaining float64
	var lifetime bool
	if err = f.pool.QueryRow(ctx, "SELECT extract(epoch FROM expires_at-clock_timestamp()),expires_at-created_at=interval '120 seconds' FROM app.finance_downloads WHERE id=$1", key).Scan(&remaining, &lifetime); err != nil || !lifetime || remaining <= 0 || remaining > 120 {
		t.Fatal(remaining, lifetime, err)
	}
	if _, err = f.store.DownloadWork(ctx, f.session, key); err != nil {
		t.Fatal("live grant", err)
	}
	timer := time.NewTimer(time.Duration(remaining*float64(time.Second)) + 20*time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = f.store.DownloadWork(ctx, f.session, key); !errors.Is(err, finance.ErrDownloadExpired) {
		t.Fatal("expired grant", err)
	}
	replay, err := f.store.CreateDocumentDownload(ctx, f.session, d.ID, key, in)
	if err != nil || replay != g {
		t.Fatal("expired creation replay changed grant", replay, g, err)
	}
	renewed, err := f.store.CreateDocumentDownload(ctx, f.session, d.ID, uuid.NewString(), in)
	if err != nil || !renewed.ExpiresAt.After(g.ExpiresAt) {
		t.Fatal("explicit renewal", renewed, err)
	}
	if _, err = f.owner.Exec(ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DownloadWork(ctx, f.session, key); !errors.Is(err, identity.ErrSessionStale) {
		t.Fatal("expiry revealed before current authority", err)
	}
}

func TestDisposableDownloadGrantReplayOwnershipAndReceipt(t *testing.T) {
	f := newFinanceFixture(t)
	d := readyDownloadDocument(t, f)
	key := uuid.NewString()
	in := finance.RevisionRequest{ExpectedRevision: d.Revision}
	f.journal.failStage = "applied"
	if _, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, key, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	if _, err := f.store.DownloadWork(f.ctx, f.session, key); err == nil {
		t.Fatal("unconfirmed grant served")
	}
	f.journal.failStage = ""
	first, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, key, in)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, key, in)
	if err != nil || first != second || first.DownloadID != key || first.ContentPath != "/v1/downloads/"+key {
		t.Fatal(first, second, err)
	}
	w, err := f.store.DownloadWork(f.ctx, f.session, key)
	if err != nil || w.Artifact.ObjectKey != "finance/documents/"+d.ID+".pdf" || w.ResourceID != d.ID || w.Grant != first {
		t.Fatal(w, err)
	}
	foreign := f.actor(t, "student")
	if _, err = f.store.DownloadWork(f.ctx, foreign, key); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("foreign grant", err)
	}
	if _, err = f.store.CreateDocumentDownload(f.ctx, foreign, d.ID, key, in); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("foreign replay", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DownloadWork(f.ctx, f.session, key); !errors.Is(err, identity.ErrUnauthenticated) && !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrSessionStale) {
		t.Fatal("blocked grant", err)
	}
}

func TestDisposableExportDownloadRechecksExplicitGrant(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "admin")
	in := exportRequest()
	permission := exportGrant(t, f, actor, in.Scope, nil)
	id := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, actor, id, in); err != nil {
		t.Fatal(err)
	}
	objectKey, _ := finance.ExportObjectKey(id)
	a := finance.ExportArtifact{ObjectKey: objectKey, SHA256: documentFixtureArtifact(id).SHA256, Size: 10, RowCount: 0}
	if err := f.store.RecordExportResult(f.ctx, id, id, finance.ExportResult{Artifact: &a}); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	g, err := f.store.CreateExportDownload(f.ctx, actor, id, key)
	if err != nil || g.DownloadID != key {
		t.Fatal(g, err)
	}
	if _, err = f.store.DownloadWork(f.ctx, actor, key); err != nil {
		t.Fatal(err)
	}
	revokeExportGrant(t, f, actor, permission)
	if _, err = f.store.DownloadWork(f.ctx, actor, key); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("revoked export served", err)
	}
}
