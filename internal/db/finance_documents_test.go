package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func documentFixtureContent(amount int64) finance.DocumentContent {
	return finance.DocumentContent{Seller: finance.DocumentParty{Name: "TEST ONLY Seller", AddressLines: []string{"TEST Address"}, TaxIdentifier: "TEST TAX"}, Buyer: finance.DocumentParty{Name: "TEST ONLY Buyer", AddressLines: []string{}, TaxIdentifier: ""}, Lines: []finance.DocumentLine{{Description: "TEST ONLY approved snapshot", QuantityDisplay: "1", UnitPricePaise: amount, NetPaise: amount, TaxLines: []finance.DocumentTaxLine{}, TotalPaise: amount}}, SubtotalPaise: amount, TaxLines: []finance.DocumentTaxLine{}, TotalPaise: amount, Currency: "INR", Notes: []string{"TEST ONLY, no operator tax configuration"}}
}

type documentBlockingJournal struct {
	recovery.EvidenceJournal
	op      string
	armed   bool
	blocked bool
	entered chan struct{}
	release chan struct{}
}

func (j *documentBlockingJournal) Record(ctx context.Context, e recovery.Evidence) error {
	if err := j.EvidenceJournal.Record(ctx, e); err != nil {
		return err
	}
	if e.OperationID == j.op && e.Stage == "intent" {
		j.armed = true
	}
	return nil
}
func (j *documentBlockingJournal) Verify(ctx context.Context, epoch int64, records []recovery.Evidence) error {
	if j.armed && !j.blocked {
		j.blocked = true
		close(j.entered)
		select {
		case <-j.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return j.EvidenceJournal.Verify(ctx, epoch, records)
}

func TestDisposableDocumentVerificationReleasesGuards(t *testing.T) {
	for _, mutation := range []string{"none", "revision", "epoch", "security"} {
		t.Run(mutation, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			d := f.invoiceDocument(t, o.Order.ID)
			f.approveDocument(t, d.ID, f.documentSeries(t, "invoice"), o.Order.Quote.TotalPaise)
			op := uuid.NewString()
			j := &documentBlockingJournal{EvidenceJournal: f.journal, op: op, entered: make(chan struct{}), release: make(chan struct{})}
			store := db.NewPaymentStore(f.pool, f.accounts, j, db.PaymentOptions{MerchantContext: "acc_test:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})
			finished := make(chan error, 1)
			go func() {
				_, err := store.RequestDocumentRender(f.ctx, sa, d.ID, op, finance.RevisionRequest{ExpectedRevision: 1})
				finished <- err
			}()
			select {
			case <-j.entered:
			case err := <-finished:
				t.Fatal("verification did not block", err)
			case <-f.ctx.Done():
				t.Fatal(f.ctx.Err())
			}
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				close(j.release)
				t.Fatal(err)
			}
			_, lockErr := tx.Exec(f.ctx, "SET LOCAL lock_timeout='250ms'; SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE; SELECT app.lock_recovery_epoch(); SELECT revision FROM app.financial_guard WHERE singleton FOR UPDATE")
			if lockErr == nil {
				switch mutation {
				case "revision":
					_, err = tx.Exec(f.ctx, "UPDATE app.financial_guard SET revision=revision+1")
				case "epoch":
					_, err = tx.Exec(f.ctx, "UPDATE app.recovery_barrier SET epoch=epoch+1")
				case "security":
					_, err = tx.Exec(f.ctx, "UPDATE app.security_operations SET result_body=$1", []byte(`{"changed":true}`))
				}
			}
			if lockErr == nil && err == nil {
				err = tx.Commit(f.ctx)
			} else {
				_ = tx.Rollback(f.ctx)
			}
			close(j.release)
			operationErr := <-finished
			if lockErr != nil {
				t.Fatal("verification retained global guards", lockErr)
			}
			if err != nil {
				t.Fatal(err)
			}
			if mutation == "none" && operationErr != nil {
				t.Fatal(operationErr)
			}
			if mutation != "none" && operationErr == nil {
				t.Fatal("stale verified history applied")
			}
			if mutation != "none" {
				var n int
				if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.document_allocations").Scan(&n); err != nil || n != 0 {
					t.Fatal(n, err)
				}
			}
		})
	}
}

func (f financeFixture) approveDocument(t *testing.T, id, series string, amount int64) {
	t.Helper()
	raw, _ := json.Marshal(documentFixtureContent(amount))
	hash := sha256.Sum256(raw)
	_, err := f.owner.Exec(f.ctx, `INSERT INTO app.document_approvals(document_id,order_id,refund_id,source_operation_id,tax_profile_version_id,approval_ref,content,content_hash,series_id,template_id,template_version,locale,image_id,manifest_sha256) SELECT d.id,d.order_id,d.refund_id,d.source_operation_id,q.tax_profile_version_id,'TEST ONLY explicit approval',$2,$3,$4,'lawyerbano-finance-v1',1,'en-IN',$5,$6 FROM app.finance_documents d JOIN app.checkout_orders o ON o.id=d.order_id JOIN app.payment_quotes q ON q.id=o.quote_id WHERE d.id=$1`, id, raw, hash[:], series, "sha256:"+strings.Repeat("b", 64), strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
}

func (f financeFixture) documentSeries(t *testing.T, kind string) string {
	t.Helper()
	id := uuid.NewString()
	_, err := f.owner.Exec(f.ctx, `INSERT INTO app.document_series(id,merchant_context,kind,financial_period,prefix,padding_width,valid_from,valid_until,next_sequence) VALUES($1,'acc_test:test',$2,'TEST-PERIOD','TEST-',4,clock_timestamp()-interval '1 day',clock_timestamp()+interval '1 day',1)`, id, kind)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f financeFixture) invoiceDocument(t *testing.T, order string) finance.Document {
	t.Helper()
	if err := f.store.SyncDocuments(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Documents(f.ctx, f.session, order, 20, "")
	if err != nil || len(page.Documents) != 1 {
		t.Fatal(page, err)
	}
	return page.Documents[0]
}

func documentFixtureArtifact(id string) finance.DocumentArtifact {
	return finance.DocumentArtifact{ObjectKey: "finance/documents/" + id + ".pdf", SHA256: strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64), ManifestSHA256: strings.Repeat("c", 64), Size: 100}
}

func TestDisposableDocumentApprovalRenderRetryAndFirstArtifact(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	if d.ID != uuid.NewSHA1(uuid.NameSpaceOID, []byte("purchase:"+o.Order.ID+":invoice")).String() || d.Status != "awaiting_approval" || d.Number != nil {
		t.Fatal(d)
	}
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: d.Revision}); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("missing approval", err)
	}
	series := f.documentSeries(t, "invoice")
	f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
	op := uuid.NewString()
	in := finance.RevisionRequest{ExpectedRevision: d.Revision}
	for i := 0; i < 2; i++ {
		v, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, in)
		if err != nil || v.Status != "confirmed" || v.ResourceKind != "document" {
			t.Fatal(v, err)
		}
	}
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, finance.RevisionRequest{ExpectedRevision: 99}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("changed key payload", err)
	}
	w, err := f.store.LoadDocumentWork(f.ctx, d.ID)
	if err != nil || w.OperationID != op {
		t.Fatal(w, err)
	}
	var snapshot finance.DocumentSnapshot
	if err = json.Unmarshal(w.Snapshot, &snapshot); err != nil || finance.ValidateDocumentSnapshot(snapshot) != nil || snapshot.Number != "TEST-0001" {
		t.Fatal(snapshot, err)
	}
	if _, err = f.store.DocumentArtifact(f.ctx, f.session, d.ID); err == nil {
		t.Fatal("premature artifact")
	}
	if err = f.store.RecordDocumentResult(f.ctx, d.ID, op, finance.DocumentResult{ErrorCode: "E_TEXT_FIDELITY"}); err != nil {
		t.Fatal(err)
	}
	d, err = f.store.Document(f.ctx, sa, d.ID)
	if err != nil || d.Status != "held" || *d.Number != snapshot.Number {
		t.Fatal(d, err)
	}
	retry := uuid.NewString()
	if _, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, retry, finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
		t.Fatal(err)
	}
	w2, err := f.store.LoadDocumentWork(f.ctx, d.ID)
	if err != nil || string(w2.Snapshot) != string(w.Snapshot) || w2.OperationID != retry {
		t.Fatal(w2, err)
	}
	artifact := documentFixtureArtifact(d.ID)
	for i := 0; i < 2; i++ {
		if err = f.store.RecordDocumentResult(f.ctx, d.ID, retry, finance.DocumentResult{Artifact: &artifact}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.store.DocumentArtifact(f.ctx, f.session, d.ID)
	if err != nil || got != artifact {
		t.Fatal(got, err)
	}
	artifact.SHA256 = strings.Repeat("d", 64)
	if err = f.store.RecordDocumentResult(f.ctx, d.ID, retry, finance.DocumentResult{Artifact: &artifact}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("changed first artifact", err)
	}
	d, err = f.store.Document(f.ctx, f.session, d.ID)
	if err != nil || d.Status != "ready" || d.SHA256 == nil || *d.SHA256 != strings.Repeat("a", 64) || !d.AllowedActions.Download {
		t.Fatal(d, err)
	}
	var next int64
	if err = f.pool.QueryRow(f.ctx, "SELECT next_sequence FROM app.document_series WHERE id=$1", series).Scan(&next); err != nil || next != 2 {
		t.Fatal("retry allocated number", next, err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableDocumentSchemaPrivileges(t *testing.T) {
	f := newFinanceFixture(t)
	for _, table := range []string{"document_series", "document_approvals", "finance_documents", "document_allocations", "document_render_requests", "document_render_results", "document_artifacts"} {
		var rls, del bool
		err := f.owner.QueryRow(f.ctx, `SELECT relrowsecurity,has_table_privilege('lawyerbano_app',oid,'DELETE') FROM pg_class WHERE oid=('app.'||$1)::regclass`, table).Scan(&rls, &del)
		if err != nil || !rls || del {
			t.Fatal(table, rls, del, err)
		}
	}
	for _, table := range []string{"document_series", "document_approvals"} {
		var insert bool
		if err := f.owner.QueryRow(f.ctx, `SELECT has_table_privilege('lawyerbano_app','app.'||$1,'INSERT')`, table).Scan(&insert); err != nil || insert {
			t.Fatal(table, insert, err)
		}
	}
	id := f.documentSeries(t, "invoice")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.document_series SET prefix='changed' WHERE id=$1", id); err == nil {
		t.Fatal("series metadata mutable")
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE app.document_series SET next_sequence=0 WHERE id=$1", id); err == nil {
		t.Fatal("sequence rewound")
	}
}

func TestDisposableDocumentSnapshotHash(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	series := f.documentSeries(t, "invoice")
	f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadDocumentWork(f.ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(w.Snapshot)
	var stored string
	var issued time.Time
	if err = f.pool.QueryRow(f.ctx, "SELECT encode(snapshot_hash,'hex'),issued_at FROM app.document_allocations WHERE document_id=$1", d.ID).Scan(&stored, &issued); err != nil || stored != hex.EncodeToString(sum[:]) || issued.IsZero() {
		t.Fatal(stored, err)
	}
}

func TestDisposableDocumentLateMutationRefusesAllocation(t *testing.T) {
	for _, mutation := range []string{"role", "revision", "receipt", "epoch"} {
		t.Run(mutation, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			d := f.invoiceDocument(t, o.Order.ID)
			series := f.documentSeries(t, "invoice")
			f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
			op := uuid.NewString()
			var hookErr error
			f.journal.hook = func(e recovery.Evidence) {
				if e.OperationID != op || e.Stage != "intent" {
					return
				}
				switch mutation {
				case "role":
					_, hookErr = f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID)
				case "revision":
					_, hookErr = f.owner.Exec(f.ctx, "UPDATE app.finance_documents SET revision=revision+1 WHERE id=$1", d.ID)
				case "epoch":
					_, hookErr = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET epoch=epoch+1")
				case "receipt":
					f.journal.mu.Lock()
					for k := range f.journal.records {
						if k != op+"intent" {
							delete(f.journal.records, k)
							break
						}
					}
					f.journal.mu.Unlock()
				}
			}
			_, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, finance.RevisionRequest{ExpectedRevision: d.Revision})
			if err == nil || hookErr != nil {
				t.Fatal("late mutation accepted", err, hookErr)
			}
			var count int
			var next int64
			if err = f.pool.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.document_allocations),(SELECT next_sequence FROM app.document_series WHERE id=$1)", series).Scan(&count, &next); err != nil || count != 0 || next != 1 {
				t.Fatal(count, next, err)
			}
		})
	}
}

func TestDisposableDocumentResultRequiresConfirmedReceipt(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	series := f.documentSeries(t, "invoice")
	f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
	request := uuid.NewString()
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, finance.RevisionRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	a := documentFixtureArtifact(d.ID)
	f.journal.failStage = "applied"
	if err := f.store.RecordDocumentResult(f.ctx, d.ID, request, finance.DocumentResult{Artifact: &a}); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	view, err := f.store.Document(f.ctx, f.session, d.ID)
	if err != nil || view.Status == "ready" || view.SHA256 != nil || view.AllowedActions.Download {
		t.Fatal(view, err)
	}
	if _, err = f.store.DocumentArtifact(f.ctx, f.session, d.ID); err == nil {
		t.Fatal("unconfirmed artifact")
	}
	f.journal.failStage = ""
	if err = f.store.RecordDocumentResult(f.ctx, d.ID, request, finance.DocumentResult{Artifact: &a}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.DocumentArtifact(f.ctx, f.session, d.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableDocumentReplacedRequestDeniesOldResult(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	series := f.documentSeries(t, "invoice")
	f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
	request := uuid.NewString()
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, finance.RevisionRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	result := finance.DocumentResult{ErrorCode: "E_STORAGE"}
	if err := f.store.RecordDocumentResult(f.ctx, d.ID, request, result); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.Document(f.ctx, sa, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordDocumentResult(f.ctx, d.ID, request, result); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("replaced request replay accepted", err)
	}
}

func TestDisposableDocumentCurrentInitiatorAndImmutability(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	series := f.documentSeries(t, "invoice")
	f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
	request := uuid.NewString()
	if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, finance.RevisionRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"UPDATE app.document_allocations SET number='changed' WHERE document_id=$1", "UPDATE app.document_approvals SET approval_ref='changed' WHERE document_id=$1", "UPDATE app.document_render_requests SET snapshot_hash=decode(repeat('00',32),'hex') WHERE document_id=$1", "DELETE FROM app.finance_documents WHERE id=$1"} {
		if _, err := f.owner.Exec(f.ctx, q, d.ID); err == nil {
			t.Fatal("mutable fact", q)
		}
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.LoadDocumentWork(f.ctx, d.ID); err == nil {
		t.Fatal("demoted initiating actor")
	}
	a := documentFixtureArtifact(d.ID)
	if err := f.store.RecordDocumentResult(f.ctx, d.ID, request, finance.DocumentResult{Artifact: &a}); err == nil {
		t.Fatal("demoted result actor")
	}
}

func TestDisposableDocumentConcurrentNumbering(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	second := f
	second.session = f.actor(t, "student")
	o := f.captured(t)
	q, err := f.quotes.CreateQuote(f.ctx, second.session, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	o2, _, err := f.store.PrepareOrder(f.ctx, second.session, uuid.NewString(), checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	if ok, e := f.store.ClaimDispatch(f.ctx, second.session, o2.Order.ID); e != nil || !ok {
		t.Fatal(ok, e)
	}
	observation := capturedObservation(o2)
	observation.Order.ID = "order_second"
	observation.Payment.ID = "pay_second"
	observation.Payment.OrderID = observation.Order.ID
	if err = f.store.Associate(f.ctx, o2.Order.ID, observation.Order); err != nil {
		t.Fatal(err)
	}
	if err = f.store.Observe(f.ctx, o2.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	d1 := f.invoiceDocument(t, o.Order.ID)
	d2 := second.invoiceDocument(t, o2.Order.ID)
	series := f.documentSeries(t, "invoice")
	for _, d := range []finance.Document{d1, d2} {
		f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, d := range []finance.Document{d1, d2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			op := uuid.NewString()
			var e error
			for attempt := 0; attempt < 20; attempt++ {
				_, e = f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, finance.RevisionRequest{ExpectedRevision: 1})
				if e == nil {
					break
				}
				if !errors.Is(e, checkout.ErrRecovery) && !errors.Is(e, checkout.ErrPending) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	var count, distinct int
	var next int64
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*),count(DISTINCT number),(SELECT next_sequence FROM app.document_series WHERE id=$1) FROM app.document_allocations", series).Scan(&count, &distinct, &next); err != nil || count != 2 || distinct != 2 || next != 3 {
		t.Fatal(count, distinct, next, err)
	}
}

func TestDisposableDocumentCreditRequiresReadyOriginalAndExactAmount(t *testing.T) {
	f := newFinanceFixture(t)
	sa, o, refund, _ := f.approvedRefund(t, payments.RefundRetain)
	claim := uuid.NewString()
	if _, err := f.store.ClaimRefundDispatch(f.ctx, sa, refund, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := f.store.AuthorizeRefundDispatch(f.ctx, sa, refund, claim)
	if err != nil {
		t.Fatal(err)
	}
	detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_document", PaymentID: dispatch.Request.PaymentID, Status: "processed", Total: dispatch.Request.Total}, Receipt: refund, MerchantContext: dispatch.MerchantContext}
	observation := capturedObservation(o)
	observation.Refunds = []payments.ProviderRefund{detail.Refund}
	observation.ProcessedRefundPaise = detail.Refund.Total.AmountPaise
	observation.Payment.AmountRefundedPaise = detail.Refund.Total.AmountPaise
	if err = f.store.ObserveRefunds(f.ctx, o.Order.ID, observation, []payments.RefundDetails{detail}); err != nil {
		t.Fatal(err)
	}
	if err = f.store.SyncDocuments(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Documents(f.ctx, f.session, o.Order.ID, 10, "")
	if err != nil || len(page.Documents) != 2 {
		t.Fatal(page, err)
	}
	var invoice, credit finance.Document
	for _, d := range page.Documents {
		if d.Kind == "invoice" {
			invoice = d
		} else {
			credit = d
		}
	}
	f.approveDocument(t, credit.ID, f.documentSeries(t, "credit_note"), detail.Refund.Total.AmountPaise)
	if _, err = f.store.RequestDocumentRender(f.ctx, sa, credit.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 1}); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("original not ready", err)
	}
	f.approveDocument(t, invoice.ID, f.documentSeries(t, "invoice"), o.Order.Quote.TotalPaise)
	request := uuid.NewString()
	if _, err = f.store.RequestDocumentRender(f.ctx, sa, invoice.ID, request, finance.RevisionRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	a := documentFixtureArtifact(invoice.ID)
	if err = f.store.RecordDocumentResult(f.ctx, invoice.ID, request, finance.DocumentResult{Artifact: &a}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.RequestDocumentRender(f.ctx, sa, credit.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadDocumentWork(f.ctx, credit.ID)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot finance.DocumentSnapshot
	if err = json.Unmarshal(w.Snapshot, &snapshot); err != nil || snapshot.OriginalDocument == nil || snapshot.OriginalDocument.DocumentID != invoice.ID || snapshot.TotalPaise != detail.Refund.Total.AmountPaise {
		t.Fatal(snapshot, err)
	}
}

func TestDisposableDocumentReplayRequiresCurrentReceiptHistory(t *testing.T) {
	for _, stage := range []string{"request", "result"} {
		t.Run(stage, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			d := f.invoiceDocument(t, o.Order.ID)
			f.approveDocument(t, d.ID, f.documentSeries(t, "invoice"), o.Order.Quote.TotalPaise)
			request := uuid.NewString()
			in := finance.RevisionRequest{ExpectedRevision: 1}
			if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, in); err != nil {
				t.Fatal(err)
			}
			result := finance.DocumentResult{ErrorCode: "E_STORAGE"}
			if stage == "result" {
				if err := f.store.RecordDocumentResult(f.ctx, d.ID, request, result); err != nil {
					t.Fatal(err)
				}
			}
			f.journal.mu.Lock()
			delete(f.journal.records, request+"applied")
			f.journal.mu.Unlock()
			var err error
			if stage == "request" {
				_, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, in)
			} else {
				err = f.store.RecordDocumentResult(f.ctx, d.ID, request, result)
			}
			if err == nil {
				t.Fatal("replay ignored missing predecessor receipt")
			}
		})
	}
}

func TestDisposableDocumentApprovalAmountAndSeriesGates(t *testing.T) {
	for _, gate := range []string{"amount", "future", "expired", "overflow", "length"} {
		t.Run(gate, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			d := f.invoiceDocument(t, o.Order.ID)
			series := uuid.NewString()
			from, until := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
			next := int64(1)
			prefix := "TEST-"
			switch gate {
			case "future":
				from = time.Now().Add(time.Hour)
				until = from.Add(time.Hour)
			case "expired":
				until = time.Now().Add(-time.Hour)
				from = until.Add(-time.Hour)
			case "overflow":
				next = 9223372036854775807
			case "length":
				prefix = strings.Repeat("X", 79)
				next = 10
			}
			if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.document_series(id,merchant_context,kind,financial_period,prefix,padding_width,valid_from,valid_until,next_sequence) VALUES($1,'acc_test:test','invoice','TEST',$2,1,$3,$4,$5)`, series, prefix, from, until, next); err != nil {
				t.Fatal(err)
			}
			amount := o.Order.Quote.TotalPaise
			if gate == "amount" {
				amount--
			}
			f.approveDocument(t, d.ID, series, amount)
			if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 1}); !errors.Is(err, checkout.ErrUnavailable) {
				t.Fatal(gate, err)
			}
			var count int
			if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.document_allocations").Scan(&count); err != nil || count != 0 {
				t.Fatal(count, err)
			}
		})
	}
}

func TestDisposableDocumentSeriesWindowAfterWait(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	series := uuid.NewString()
	var until time.Time
	if err := f.owner.QueryRow(f.ctx, `INSERT INTO app.document_series(id,merchant_context,kind,financial_period,prefix,padding_width,valid_from,valid_until,next_sequence) VALUES($1,'acc_test:test','invoice','TEST','TEST-',1,clock_timestamp()-interval '1 day',clock_timestamp()+interval '1 second',1) RETURNING valid_until`, series).Scan(&until); err != nil {
		t.Fatal(err)
	}
	f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "SELECT id FROM app.document_series WHERE id=$1 FOR UPDATE", series); err != nil {
		t.Fatal(err)
	}
	intent := make(chan struct{}, 1)
	op := uuid.NewString()
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID == op && e.Stage == "intent" {
			select {
			case intent <- struct{}{}:
			default:
			}
		}
	}
	finished := make(chan error, 1)
	go func() {
		_, e := f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, finance.RevisionRequest{ExpectedRevision: 1})
		finished <- e
	}()
	select {
	case <-intent:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	time.Sleep(time.Until(until.Add(30 * time.Millisecond)))
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-finished; !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("stale series window", err)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.document_allocations").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestDisposableDocumentPendingRequestRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			d := f.invoiceDocument(t, o.Order.ID)
			f.approveDocument(t, d.ID, f.documentSeries(t, "invoice"), o.Order.Quote.TotalPaise)
			op := uuid.NewString()
			in := finance.RevisionRequest{ExpectedRevision: 1}
			f.journal.failStage = stage
			v, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, in)
			if !errors.Is(err, checkout.ErrPending) || v.OperationID != op || v.Status != "pending" {
				t.Fatal(v, err)
			}
			if _, err = f.store.LoadDocumentWork(f.ctx, d.ID); err == nil {
				t.Fatal("pending request loaded")
			}
			f.journal.failStage = ""
			if _, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, op, in); err != nil {
				t.Fatal("recovery", err)
			}
			if _, err = f.store.LoadDocumentWork(f.ctx, d.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDisposableDocumentResultAbortRecovery(t *testing.T) {
	for _, terminal := range []string{"aborted", "forbidden"} {
		t.Run(terminal, func(t *testing.T) {
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			d := f.invoiceDocument(t, o.Order.ID)
			series := f.documentSeries(t, "invoice")
			f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
			request := uuid.NewString()
			if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, finance.RevisionRequest{ExpectedRevision: 1}); err != nil {
				t.Fatal(err)
			}
			before, err := f.store.LoadDocumentWork(f.ctx, d.ID)
			if err != nil {
				t.Fatal(err)
			}
			result := finance.DocumentResult{ErrorCode: "E_STORAGE"}
			if terminal == "aborted" {
				f.journal.failStage = "intent"
				if err = f.store.RecordDocumentResult(f.ctx, d.ID, request, result); !errors.Is(err, checkout.ErrPending) {
					t.Fatal(err)
				}
				f.journal.failStage = ""
				if _, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 2}); err == nil {
					t.Fatal("unconfirmed result replaced")
				}
				var last string
				if err = f.pool.QueryRow(f.ctx, "SELECT last_operation_id FROM app.finance_documents WHERE id=$1", d.ID).Scan(&last); err != nil {
					t.Fatal(err)
				}
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", last); err != nil {
					t.Fatal(err)
				}
				f.journal.failStage = "applied"
				if err = f.store.ReconcileFinancial(f.ctx); err == nil {
					t.Fatal("unconfirmed abort unexpectedly confirmed")
				}
				f.journal.failStage = ""
				if _, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 2}); err == nil {
					t.Fatal("applied but unconfirmed abort replaced")
				}
				if err = f.store.ReconcileFinancial(f.ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				f.journal.hook = func(e recovery.Evidence) {
					if e.Kind == "document_result" && e.Stage == "intent" {
						if _, e := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID); e != nil {
							t.Error(e)
						}
					}
				}
				if err = f.store.RecordDocumentResult(f.ctx, d.ID, request, result); err == nil {
					t.Fatal("late demotion accepted")
				}
				f.journal.hook = nil
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='super_admin' WHERE id=$1", sa.Account.ID); err != nil {
					t.Fatal(err)
				}
			}
			visible, e := f.store.Document(f.ctx, sa, d.ID)
			if e != nil || !visible.AllowedActions.Render || visible.AllowedActions.Download {
				t.Fatal("confirmed rejection hid explicit recovery", visible, e)
			}
			if _, e = f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 1}); !errors.Is(e, checkout.ErrConflict) {
				t.Fatal("stale recovery revision", e)
			}
			if terminal == "aborted" {
				failedRetry := uuid.NewString()
				f.journal.failStage = "intent"
				if _, e = f.store.RequestDocumentRender(f.ctx, sa, d.ID, failedRetry, finance.RevisionRequest{ExpectedRevision: 2}); !errors.Is(e, checkout.ErrPending) {
					t.Fatal(e)
				}
				f.journal.failStage = ""
				if _, e = f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 2}); e == nil {
					t.Fatal("unresolved recovery replaced")
				}
				if _, e = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", failedRetry); e != nil {
					t.Fatal(e)
				}
				if e = f.store.ReconcileFinancial(f.ctx); e != nil {
					t.Fatal(e)
				}
				f.journal.mu.Lock()
				saved := f.journal.records[failedRetry+"applied"]
				delete(f.journal.records, failedRetry+"applied")
				f.journal.mu.Unlock()
				if _, e = f.store.RequestDocumentRender(f.ctx, sa, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 2}); e == nil {
					t.Fatal("missing predecessor receipt accepted")
				}
				f.journal.mu.Lock()
				f.journal.records[failedRetry+"applied"] = saved
				f.journal.mu.Unlock()
			}
			retry := uuid.NewString()
			for i := 0; i < 2; i++ {
				if _, err = f.store.RequestDocumentRender(f.ctx, sa, d.ID, retry, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
					t.Fatal("confirmed rejection blocked explicit recovery", err)
				}
			}
			after, err := f.store.LoadDocumentWork(f.ctx, d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.ID != before.ID || after.OperationID != retry || !bytes.Equal(after.Snapshot, before.Snapshot) {
				t.Fatal("recovery changed allocation", after)
			}
			var next, count int
			if err = f.pool.QueryRow(f.ctx, "SELECT next_sequence,(SELECT count(*) FROM app.document_allocations WHERE document_id=$2) FROM app.document_series WHERE id=$1", series, d.ID).Scan(&next, &count); err != nil || next != 2 || count != 1 {
				t.Fatal(next, count, err)
			}
			if err = f.store.RecordDocumentResult(f.ctx, d.ID, request, result); !errors.Is(err, checkout.ErrConflict) {
				t.Fatal("old result accepted", err)
			}
			if err = f.store.RecordDocumentResult(f.ctx, d.ID, retry, result); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDisposableDocumentSyncAbortRecovery(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.captured(t)
	second := f
	second.session = f.actor(t, "student")
	q, err := f.quotes.CreateQuote(f.ctx, second.session, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	o2, _, err := f.store.PrepareOrder(f.ctx, second.session, uuid.NewString(), checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	if ok, e := f.store.ClaimDispatch(f.ctx, second.session, o2.Order.ID); e != nil || !ok {
		t.Fatal(ok, e)
	}
	observation := capturedObservation(o2)
	observation.Order.ID = "order_recovery_second"
	observation.Payment.ID = "pay_recovery_second"
	observation.Payment.OrderID = observation.Order.ID
	if err = f.store.Associate(f.ctx, o2.Order.ID, observation.Order); err != nil {
		t.Fatal(err)
	}
	if err = f.store.Observe(f.ctx, o2.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	f.journal.failStage = "intent"
	if err = f.store.SyncDocuments(f.ctx, 100); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	if err = f.store.SyncDocuments(f.ctx, 100); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("unresolved key replaced", err)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE kind='document_sync'").Scan(&count); err != nil || count != 1 {
		t.Fatal("parallel sync successor", count, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE kind='document_sync'"); err != nil {
		t.Fatal(err)
	}
	f.journal.failStage = ""
	if err = f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.failStage = "intent"
	for i := 0; i < 2; i++ {
		if err = f.store.SyncDocuments(f.ctx, 100); !errors.Is(err, checkout.ErrPending) {
			t.Fatal("unresolved successor replaced", err)
		}
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE kind='document_sync'").Scan(&count); err != nil || count != 2 {
		t.Fatal("duplicate active successor", count, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE kind='document_sync' AND state='prepared'"); err != nil {
		t.Fatal(err)
	}
	f.journal.failStage = ""
	if err = f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			var e error
			for attempt := 0; attempt < 20; attempt++ {
				e = f.store.SyncDocuments(f.ctx, 100)
				if e == nil {
					break
				}
				if !errors.Is(e, checkout.ErrRecovery) && !errors.Is(e, checkout.ErrPending) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			errs <- e
		}()
	}
	for i := 0; i < 2; i++ {
		if e := <-errs; e != nil {
			t.Fatal("concurrent recovery", e)
		}
	}
	for i := 0; i < 2; i++ {
		if err = f.store.SyncDocuments(f.ctx, 100); err != nil {
			t.Fatal("confirmed sync abort poisoned batch", err)
		}
	}
	for _, id := range []string{o.Order.ID, o2.Order.ID} {
		if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_documents WHERE order_id=$1 AND status='awaiting_approval'", id).Scan(&count); err != nil || count != 1 {
			t.Fatal(count, err)
		}
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.document_allocations").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE kind='document_sync'").Scan(&count); err != nil || count != 4 {
		t.Fatal("recovery generation", count, err)
	}
}

func TestDisposableDocumentOriginalAuthority(t *testing.T) {
	for _, change := range []string{"refresh", "expired_browser", "role", "reset", "provider", "blocked", "reset_during_intent", "reset_replay"} {
		t.Run(change, func(t *testing.T) {
			positive := change == "refresh" || change == "expired_browser"
			f := newFinanceFixture(t)
			sa := f.actor(t, "super_admin")
			o := f.captured(t)
			d := f.invoiceDocument(t, o.Order.ID)
			f.approveDocument(t, d.ID, f.documentSeries(t, "invoice"), o.Order.Quote.TotalPaise)
			request := uuid.NewString()
			if _, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, finance.RevisionRequest{ExpectedRevision: 1}); err != nil {
				t.Fatal(err)
			}
			result := finance.DocumentResult{ErrorCode: "E_STORAGE"}
			if change == "reset_replay" {
				if err := f.store.RecordDocumentResult(f.ctx, d.ID, request, result); err != nil {
					t.Fatal(err)
				}
			}
			if change == "reset_during_intent" {
				f.journal.hook = func(e recovery.Evidence) {
					if e.Kind == "document_result" && e.Stage == "intent" {
						if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET password_reset='changed-reset' WHERE issuer=$1 AND subject=$2", sa.Key.Issuer, sa.Key.Subject); err != nil {
							t.Error(err)
						}
					}
				}
			} else {
				state := identity.SecurityState{Exists: true}
				if change == "reset" || change == "reset_replay" {
					state.PasswordReset = "changed-reset"
				}
				if change == "blocked" {
					state.Blocked = true
				}
				key := sa.Key
				if change == "provider" {
					key.Subject = "auth0|" + uuid.NewString()
				}
				if _, err := f.accounts.EnsureSecurity(f.ctx, key, time.Now().UTC(), 0, func(context.Context) (identity.SecurityState, error) { return state, nil }); err != nil {
					t.Fatal(err)
				}
				if change == "expired_browser" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 minute',idle_expires_at=clock_timestamp()-interval '1 minute',absolute_expires_at=clock_timestamp()-interval '1 minute' WHERE id=$1", sa.ID); err != nil {
						t.Fatal(err)
					}
				}
				if change == "role" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID); err != nil {
						t.Fatal(err)
					}
				}
				if change == "provider" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET provider_subject=$2 WHERE id=$1", sa.Account.ID, key.Subject); err != nil {
						t.Fatal(err)
					}
				}
			}
			if change != "reset_during_intent" && change != "reset_replay" {
				_, err := f.store.LoadDocumentWork(f.ctx, d.ID)
				if positive && err != nil {
					t.Fatal("identical refresh revoked work", err)
				}
				if !positive && err == nil {
					t.Error("changed original authority loaded work")
				}
			}
			err := f.store.RecordDocumentResult(f.ctx, d.ID, request, result)
			if positive && err != nil {
				t.Fatal("identical refresh revoked result", err)
			}
			if !positive && err == nil {
				t.Fatal("changed original authority accepted result")
			}
			if !positive && change != "reset_replay" {
				var count int
				if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.document_render_results WHERE document_id=$1", d.ID).Scan(&count); err != nil || count != 0 {
					t.Fatal("revoked result persisted", count, err)
				}
			}
		})
	}
}

func TestDisposableDocumentRequestReplayOriginalAuthority(t *testing.T) {
	for _, status := range []string{"confirmed", "applied"} {
		for _, change := range []string{"refresh", "reset", "provider"} {
			t.Run(status+"/"+change, func(t *testing.T) {
				f := newFinanceFixture(t)
				sa := f.actor(t, "super_admin")
				o := f.captured(t)
				d := f.invoiceDocument(t, o.Order.ID)
				series := f.documentSeries(t, "invoice")
				f.approveDocument(t, d.ID, series, o.Order.Quote.TotalPaise)
				request := uuid.NewString()
				in := finance.RevisionRequest{ExpectedRevision: 1}
				if status == "applied" {
					f.journal.failStage = "applied"
				}
				_, err := f.store.RequestDocumentRender(f.ctx, sa, d.ID, request, in)
				if status == "confirmed" && err != nil || status == "applied" && !errors.Is(err, checkout.ErrPending) {
					t.Fatal(err)
				}
				f.journal.failStage = ""
				var before []byte
				if err = f.pool.QueryRow(f.ctx, "SELECT snapshot FROM app.document_allocations WHERE document_id=$1", d.ID).Scan(&before); err != nil {
					t.Fatal(err)
				}
				key := sa.Key
				state := identity.SecurityState{Exists: true}
				if change == "reset" {
					state.PasswordReset = "new-request-reset"
				}
				if change == "provider" {
					key.Subject = "auth0|" + uuid.NewString()
				}
				now := time.Now().UTC()
				security, err := f.accounts.EnsureSecurity(f.ctx, key, now, 0, func(context.Context) (identity.SecurityState, error) { return state, nil })
				if err != nil {
					t.Fatal(err)
				}
				if change == "provider" {
					if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET provider_subject=$2 WHERE id=$1", sa.Account.ID, key.Subject); err != nil {
						t.Fatal(err)
					}
				}
				var email string
				if err = f.pool.QueryRow(f.ctx, "SELECT email FROM app.accounts WHERE id=$1", sa.Account.ID).Scan(&email); err != nil {
					t.Fatal(err)
				}
				current, err := f.accounts.CreateSession(f.ctx, identity.LoginSession{
					AccessIssuedAt:   now,
					Profile:          identity.Profile{Key: key, Email: email, EmailVerified: true},
					SecurityRevision: security.Revision,
					Session:          identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("TEST ONLY reauthentication"), CSRFToken: "test", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute), PasswordResetBaseline: state.PasswordReset},
				})
				if err != nil || current.Account.ID != sa.Account.ID {
					t.Fatal("reauthentication", current.Account.ID, err)
				}
				if _, err = f.store.Document(f.ctx, current, d.ID); err != nil {
					t.Fatal("new current session invalid", err)
				}
				result, err := f.store.RequestDocumentRender(f.ctx, current, d.ID, request, in)
				if change == "refresh" {
					if err != nil || result.Status != "confirmed" {
						t.Fatal("identical refresh denied replay", result, err)
					}
				} else if !errors.Is(err, identity.ErrForbidden) {
					t.Fatal("revoked original request authority accepted", result, err)
				}
				var after []byte
				var next, count int
				if err = f.pool.QueryRow(f.ctx, "SELECT snapshot,(SELECT next_sequence FROM app.document_series WHERE id=$2),(SELECT count(*) FROM app.document_render_requests WHERE document_id=$1) FROM app.document_allocations WHERE document_id=$1", d.ID, series).Scan(&after, &next, &count); err != nil || !bytes.Equal(before, after) || next != 2 || count != 1 {
					t.Fatal("replay changed allocation", next, count, err)
				}
			})
		}
	}
}
