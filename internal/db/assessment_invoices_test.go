package db_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/workbookinvoice"
	"github.com/google/uuid"
)

func invoiceApprovalFixture(t *testing.T, f assessmentFixture, merchants ...string) assessments.BillingApproval {
	t.Helper()
	f.api.SetInvoiceOptions(db.AssessmentInvoiceOptions{ImageID: "sha256:" + strings.Repeat("b", 64), ManifestSHA256: strings.Repeat("c", 64), AppOrigin: "http://127.0.0.1:3000", DeliveryEnabled: true})
	content := documentFixtureContent(f.choice.TotalPaise)
	if err := f.owner.QueryRow(f.ctx, "SELECT name FROM app.accounts WHERE id=$1", f.session.Account.ID).Scan(&content.Buyer.Name); err != nil {
		t.Fatal(err)
	}
	content.Buyer.AddressLines = []string{"NONPRODUCTION customer address"}
	content.Lines = []finance.DocumentLine{}
	add := func(title string, amount int64) {
		content.Lines = append(content.Lines, finance.DocumentLine{Description: title, QuantityDisplay: "1", UnitPricePaise: amount, NetPaise: amount, TaxLines: []finance.DocumentTaxLine{}, TotalPaise: amount})
	}
	for _, item := range f.choice.Items {
		add(item.Title, item.AmountPaise)
	}
	if f.choice.Commercial != nil {
		for _, r := range f.choice.Commercial.Resources {
			add(r.Title, r.AmountPaise)
		}
	}
	merchant := "acc_test:test"
	if len(merchants) == 1 {
		merchant = merchants[0]
	}
	invoiceSeries, creditSeries := uuid.NewString(), uuid.NewString()
	for kind, id := range map[string]string{"invoice": invoiceSeries, "credit_note": creditSeries} {
		if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.document_series(id,merchant_context,kind,financial_period,prefix,padding_width,valid_from,valid_until,next_sequence) VALUES($1,$2,$3,'TEST-PERIOD',$4,4,clock_timestamp()-interval '1 day',clock_timestamp()+interval '1 day',1)`, id, merchant, kind, "TEST-"+id[:8]+"-"); err != nil {
			t.Fatal(err)
		}
	}
	return assessments.BillingApproval{Profile: workbookinvoice.Profile{ApprovalRef: "TEST seller approval", TaxTreatmentRef: "TEST explicit untaxed fixture", NumberingApprovalRef: "TEST numbering approval", Seller: content.Seller, Nonproduction: true}, Content: content, InvoiceSeriesID: invoiceSeries, CreditSeriesID: creditSeries}
}

type invoiceRecordingSender struct {
	calls []announcements.SendRequest
	fail  bool
}

func (*invoiceRecordingSender) Binding() string { return "recording-nonproduction-mail" }
func (s *invoiceRecordingSender) Send(_ context.Context, in announcements.SendRequest) (string, error) {
	s.calls = append(s.calls, in)
	if s.fail {
		return "", announcements.ErrDelivery
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(in.IdempotencyKey)).String(), nil
}

func TestAssessmentInvoiceApprovalDeliveryAndCredit(t *testing.T) {
	f := newCommercialFixture(t)
	o, v := f.paid(t)
	if list, e := f.api.Invoices(f.ctx, f.session, o.ID); e != nil || len(list) != 0 {
		t.Fatal("missing approved billing", list, e)
	}
	in := invoiceApprovalFixture(t, f)
	if e := f.api.ApproveBilling(f.ctx, f.staff, o.ID, uuid.NewString(), in); !errors.Is(e, assessments.ErrAccess) {
		t.Fatal("missing capture timestamp", e)
	}
	capturedAssessmentTime(t, f, o, v, time.Now().Add(-time.Second))
	if e := f.api.ApproveBilling(f.ctx, f.session, o.ID, uuid.NewString(), in); !errors.Is(e, identity.ErrForbidden) {
		t.Fatal("student billing", e)
	}
	bad := in
	bad.Content.Lines = append([]finance.DocumentLine{}, in.Content.Lines...)
	bad.Content.Lines[0].Description = "altered purchased item"
	if e := f.api.ApproveBilling(f.ctx, f.staff, o.ID, uuid.NewString(), bad); !errors.Is(e, assessments.ErrValidation) {
		t.Fatal("price/item binding", e)
	}
	key := uuid.NewString()
	if e := f.api.ApproveBilling(f.ctx, f.staff, o.ID, key, in); e != nil {
		t.Fatal("approval", e)
	}
	if e := f.api.ApproveBilling(f.ctx, f.staff, o.ID, key, in); e != nil {
		t.Fatal("approval replay", e)
	}
	list, e := f.api.Invoices(f.ctx, f.session, o.ID)
	if e != nil || len(list) != 1 || list[0].Status != "pending" {
		t.Fatal("pending invoice", list, e)
	}
	id := list[0].ID
	foreign := f.actor(t, "student")
	if _, e = f.api.Invoices(f.ctx, foreign, o.ID); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("foreign invoice list", e)
	}
	if _, e = f.api.InvoiceFile(f.ctx, foreign, id); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("foreign invoice download", e)
	}
	if _, e = f.api.RequestInvoiceDelivery(f.ctx, foreign, id, uuid.NewString()); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("foreign invoice delivery", e)
	}
	work, e := f.api.LoadDocumentWork(f.ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	var snapshot finance.DocumentSnapshot
	if json.Unmarshal(work.Snapshot, &snapshot) != nil || snapshot.TotalPaise != 39900 || len(snapshot.Lines) != 4 || !strings.Contains(snapshot.Notes[0], "NONPRODUCTION") {
		t.Fatal("itemized snapshot", snapshot)
	}
	if e = f.api.RecordDocumentResult(f.ctx, id, id, finance.DocumentResult{ErrorCode: "E_RENDER"}); e != nil {
		t.Fatal(e)
	}
	list, e = f.api.Invoices(f.ctx, f.session, o.ID)
	if e != nil || list[0].Status != "unavailable" {
		t.Fatal("render failure", list, e)
	}
	artifact := documentFixtureArtifact(id)
	if e = f.api.RecordDocumentResult(f.ctx, id, id, finance.DocumentResult{Artifact: &artifact}); e != nil {
		t.Fatal("artifact", e)
	}
	original, e := f.api.InvoiceFile(f.ctx, f.session, id)
	if e != nil || original.Invoice.Status != "ready" {
		t.Fatal(original, e)
	}
	sender := &invoiceRecordingSender{fail: true}
	if e = f.api.DeliverAssessmentDocument(f.ctx, id, sender); !errors.Is(e, announcements.ErrDelivery) {
		t.Fatal("unknown delivery", e)
	}
	list, e = f.api.Invoices(f.ctx, f.session, o.ID)
	if e != nil || list[0].DeliveryState != "failed" {
		t.Fatal("unknown not sent", list, e)
	}
	retry := uuid.NewString()
	if _, e = f.api.RequestInvoiceDelivery(f.ctx, f.session, id, retry); e != nil {
		t.Fatal(e)
	}
	sender.fail = false
	if e = f.api.DeliverAssessmentDocument(f.ctx, id, sender); e != nil {
		t.Fatal("delivery retry", e)
	}
	if len(sender.calls) != 2 || !reflect.DeepEqual(sender.calls[0], sender.calls[1]) {
		t.Fatal("delivery key/body changed")
	}
	if e = f.api.DeliverAssessmentDocument(f.ctx, id, sender); e != nil || len(sender.calls) != 2 {
		t.Fatal("duplicate sent dispatch", e)
	}
	request := assessments.RefundInput{Reason: "change_of_mind", Details: "NONPRODUCTION full refund proof"}
	refund, e := f.api.RequestRefund(f.ctx, f.session, o.ID, uuid.NewString(), request)
	if e != nil {
		t.Fatal(e)
	}
	workRefund, claimed, e := f.api.ClaimAssessmentRefund(f.ctx, f.session, o.ID)
	if e != nil || !claimed {
		t.Fatal(claimed, e)
	}
	detail := payments.RefundDetails{Receipt: refund.ID, MerchantContext: workRefund.Payment.Merchant, Refund: payments.ProviderRefund{ID: "rfnd_fixture", PaymentID: workRefund.Request.PaymentID, Total: workRefund.Request.Total, Status: "processed"}}
	if e = f.api.RecordAssessmentRefund(f.ctx, f.session, o.ID, detail); e != nil {
		t.Fatal(e)
	}
	if e = f.api.SyncAssessmentDocuments(f.ctx); e != nil {
		t.Fatal("credit sync", e)
	}
	list, e = f.api.Invoices(f.ctx, f.session, o.ID)
	if e != nil || len(list) != 2 {
		t.Fatal("credit note", list, e)
	}
	var credit assessments.Invoice
	for _, item := range list {
		if item.Kind == "credit_note" {
			credit = item
		}
	}
	if credit.RelatedDocumentID != id || credit.ID == id || credit.Number == snapshot.Number {
		t.Fatal("credit identity", credit)
	}
	after, e := f.api.LoadDocumentWork(f.ctx, id)
	if e != nil || string(after.Snapshot) != string(work.Snapshot) {
		t.Fatal("original changed", e)
	}
	originalAfter, e := f.api.InvoiceFile(f.ctx, f.session, id)
	if e != nil || originalAfter.Artifact != original.Artifact {
		t.Fatal("refunded owner lost invoice", e)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE app.assessment_documents SET body='{}' WHERE id=$1", id); e == nil {
		t.Fatal("mutable issued snapshot")
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.InvoiceFile(f.ctx, f.session, id); !errors.Is(e, checkout.ErrRecovery) {
		t.Fatal("recovery held download", e)
	}
}

func TestAssessmentInvoiceQueueFence(t *testing.T) {
	f := newCommercialFixture(t)
	o, v := f.paid(t)
	capturedAssessmentTime(t, f, o, v, time.Now().Add(-time.Second))
	if e := f.api.ApproveBilling(f.ctx, f.staff, o.ID, uuid.NewString(), invoiceApprovalFixture(t, f)); e != nil {
		t.Fatal(e)
	}
	queue := db.NewStore(f.pool, []byte(strings.Repeat("x", 32)))
	msg, e := queue.Next(f.ctx)
	if e != nil || msg == nil {
		t.Fatal(msg, e)
	}
	id, found, e := f.api.AssessmentDocumentTask(f.ctx, *msg)
	if e != nil || !found {
		t.Fatal("task binding", msg, e)
	}
	if e = queue.Archive(f.ctx, *msg); e == nil {
		t.Fatal("archived incomplete document delivery")
	}
	ctx, e := f.store.BeginPaymentDelivery(f.ctx, *msg)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.LoadDocumentWork(ctx, id); e != nil {
		t.Fatal(e)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", msg.ID); e != nil {
		t.Fatal(e)
	}
	artifact := documentFixtureArtifact(id)
	if e = f.api.RecordDocumentResult(ctx, id, id, finance.DocumentResult{Artifact: &artifact}); !errors.Is(e, db.ErrStaleAttempt) {
		t.Fatal("stale artifact result", e)
	}
	sender := &invoiceRecordingSender{}
	if e = f.api.DeliverAssessmentDocument(ctx, id, sender); !errors.Is(e, db.ErrStaleAttempt) || len(sender.calls) != 0 {
		t.Fatal("stale email dispatch", e)
	}
}

func TestAssessmentInvoiceDashboardRefundProgression(t *testing.T) {
	f := newCommercialFixture(t)
	o, v := f.paid(t)
	capturedAssessmentTime(t, f, o, v, time.Now().Add(-time.Second))
	if e := f.api.ApproveBilling(f.ctx, f.staff, o.ID, uuid.NewString(), invoiceApprovalFixture(t, f)); e != nil {
		t.Fatal(e)
	}
	for _, amount := range []int64{100, o.Choice.TotalPaise} {
		observed := v
		observed.Payment.AmountRefundedPaise = amount
		observed.ProcessedRefundPaise = amount
		observed.Refunds = []payments.ProviderRefund{{ID: "dashboard-original", PaymentID: v.Payment.ID, Total: payments.Money{AmountPaise: amount, Currency: "INR"}, Status: "processed"}}
		if amount == o.Choice.TotalPaise {
			invalid := observed
			invalid.Payment.Status = "failed"
			if e := f.api.Observe(f.ctx, o.ID, invalid); e != nil {
				t.Fatal(e)
			}
			if e := f.api.SyncAssessmentDocuments(f.ctx); e != nil {
				t.Fatal(e)
			}
			docs, e := f.api.Invoices(f.ctx, f.session, o.ID)
			if e != nil || len(docs) != 1 {
				t.Fatal("invalid captured status issued credit", docs, e)
			}
		}
		if e := f.api.Observe(f.ctx, o.ID, observed); e != nil {
			t.Fatal("delayed provider refund", amount, e)
		}
		current, e := f.api.Order(f.ctx, f.session, o.ID)
		if e != nil || current.Status != "revoked" {
			t.Fatal("revoked access", current, e)
		}
		if e = f.api.SyncAssessmentDocuments(f.ctx); e != nil {
			t.Fatal("dashboard credit sync", e)
		}
		docs, e := f.api.Invoices(f.ctx, f.session, o.ID)
		count := 1
		if amount == o.Choice.TotalPaise {
			count = 2
		}
		if e != nil || len(docs) != count {
			t.Fatal("confirmed full amount only", amount, docs, e)
		}
	}
	if e := f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal("delayed capture must remain a safe replay", e)
	}
	order, e := f.api.Order(f.ctx, f.session, o.ID)
	if e != nil || order.Status != "revoked" {
		t.Fatal("delayed capture restored access", order, e)
	}
	if e = f.api.SyncAssessmentDocuments(f.ctx); e != nil {
		t.Fatal(e)
	}
	docs, e := f.api.Invoices(f.ctx, f.session, o.ID)
	if e != nil || len(docs) != 2 {
		t.Fatal("delayed capture changed credit evidence", docs, e)
	}
}
