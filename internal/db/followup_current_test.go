package db_test

import (
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"sync"
	"testing"
)

func TestDisposableFollowupRefundPreservesHistoricalCapture(t *testing.T) {
	f := newFinanceFixture(t)
	super, o, id, _ := f.approvedRefund(t, payments.RefundRevoke)
	claim := uuid.NewString()
	if _, err := f.store.ClaimRefundDispatch(f.ctx, super, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	d, err := f.store.AuthorizeRefundDispatch(f.ctx, super, id, claim)
	if err != nil {
		t.Fatal(err)
	}
	detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_followup", PaymentID: d.Request.PaymentID, Status: "processed", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
	v := capturedObservation(o)
	v.Refunds = []payments.ProviderRefund{detail.Refund}
	v.ProcessedRefundPaise = 5000
	v.Payment.AmountRefundedPaise = 5000
	if err = f.store.ObserveRefunds(f.ctx, o.Order.ID, v, []payments.RefundDetails{detail}); err != nil {
		t.Fatal(err)
	}
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	p, err := s.Leads(f.ctx, super, followupQuery())
	if err != nil || len(p.Leads) != 0 {
		t.Fatal("refund manufactured unpaid lead", p, err)
	}
	history, err := s.Purchases(f.ctx, super, followupQuery())
	if err != nil || len(history.Purchases) != 1 {
		t.Fatal(history, err)
	}
	got := history.Purchases[0]
	if got.State != "captured" || got.EnrollmentState != "revoked" || got.RefundedPaise == nil || *got.RefundedPaise != 5000 || got.CapturedAt == nil {
		t.Fatal("lost historical capture", got)
	}
}

func TestDisposableFollowupDisputePreservesFinancialClassification(t *testing.T) {
	f, super := reportFixture(t)
	o := f.captured(t)
	c := reportCollection()
	c.Disputes[0].PaymentID = "pay_local"
	c.Disputes[0].Total = payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}
	if e := f.store.RecordReconciliation(f.ctx, requestReport(t, f, super), c); e != nil {
		t.Fatal(e)
	}
	page, e := f.store.Disputes(f.ctx, super, 10, "")
	if e != nil || len(page.Disputes) != 1 {
		t.Fatal(page, e)
	}
	d := page.Disputes[0]
	if _, e = f.store.ChangeDisputeAccess(f.ctx, super, d.ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: d.Revision, Decision: "suspend", Reason: "Current reviewed dispute"}); e != nil {
		t.Fatal(e)
	}
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	p, e := s.Purchases(f.ctx, super, followupQuery())
	if e != nil || len(p.Purchases) != 1 {
		t.Fatal(p, e)
	}
	v := p.Purchases[0]
	if v.State != "captured" || v.PaymentState != "captured" || v.OrderState != "review_required" || v.EnrollmentState != "suspended" || len(v.ReviewReasons) == 0 {
		t.Fatal("dispute changed or hid financial facts", v)
	}
	q := followupQuery()
	q.State = "review_required"
	p, e = s.Purchases(f.ctx, super, q)
	if e != nil || len(p.Purchases) != 1 {
		t.Fatal("captured review filter", p, e)
	}
}

func TestDisposableFollowupOriginalPurchaseOwnerCannotBecomeUnpaid(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	other := f.actor(t, "student")
	o := f.captured(t)
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.checkout_orders SET student_id=$2 WHERE id=$1", o.Order.ID, other.Account.ID); e != nil {
		t.Fatal(e)
	}
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	p, e := s.Leads(f.ctx, super, followupQuery())
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, v := range p.Leads {
		if v.SourceID == "account:"+f.session.Account.ID {
			found = true
			if v.State != "unknown" {
				t.Fatal("tampered order ownership manufactured unpaid fact", v.State)
			}
		}
	}
	if !found {
		t.Fatal("uncertain original purchaser absent")
	}
}
func TestDisposableFollowupContactDuplicateScopeAndProofDrift(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	staff := f.actor(t, "admin")
	f.order(t)
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	for i := 0; i < 2; i++ {
		if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.callback_requests(id,name,phone,email,course_id) SELECT $1,'Callback','+919876543210','example@example.test',course_id FROM app.batches WHERE id=$2`, uuid.NewString(), f.request.BatchID); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.Leads(f.ctx, staff, followupQuery())
	if err != nil || len(p.Leads) != 3 {
		t.Fatal("sources merged", p, err)
	}
	for _, l := range p.Leads {
		if l.Source == "callback" && (len(l.Related) != 1 || l.State != "callback_interest") {
			t.Fatal("related callback identity", l)
		}
	}
	q := followupQuery()
	q.Scope = followup.Scope{Kind: "batch", ID: f.request.BatchID}
	p, err = s.Leads(f.ctx, staff, q)
	if err != nil || len(p.Leads) != 1 || p.Leads[0].Source != "account" {
		t.Fatal("course callback manufactured batch scope", p, err)
	}
	grant := followupGrant(t, f, super, staff, models.Scope{Kind: "batch", ID: f.request.BatchID})
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET resource_type='platform',resource_id=NULL WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateExport(f.ctx, staff, uuid.NewString(), followup.ExportRequest{Query: followupQuery()}); err == nil {
		t.Fatal("grant row expanded without receipt")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", staff.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Purchases(f.ctx, staff, q); !errors.Is(err, identity.ErrSessionStale) {
		t.Fatal("revoked session read", err)
	}
}
func TestDisposableFollowupConcurrentExportAndReadEffects(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	f.order(t)
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	key := uuid.NewString()
	var wg sync.WaitGroup
	results := make(chan followup.Export, 4)
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := s.CreateExport(f.ctx, super, key, followup.ExportRequest{Query: followupQuery()})
			results <- e
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for e := range results {
		if e.ID != key || e.RowCount != 1 {
			t.Fatal("duplicate export identity", e)
		}
	}
	p, err := s.Events(f.ctx, super, followupQuery())
	if err != nil || len(p.Events) == 0 {
		t.Fatal(p, err)
	}
	e := p.Events[0]
	in := followup.ReadRequest{Query: followupQuery(), EventID: e.ID, Version: e.Version, Read: true}
	errs = make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.MarkRead(f.ctx, super, uuid.NewString(), in); errs <- err }()
	}
	wg.Wait()
	close(errs)
	success, conflict := 0, 0
	for err := range errs {
		if err == nil {
			success++
		} else if errors.Is(err, followup.ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal("read CAS", success, conflict)
	}
}
