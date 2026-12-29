package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestAssessmentPublicationAndAccountLimits(t *testing.T) {
	f := newAssessmentFixture(t)
	if e := f.api.Publish(f.ctx, f.session, uuid.NewString(), assessments.Publication{Kind: "offer", ID: f.offers[0].ID, Published: false, ApprovalRef: "unauthorized"}); !errors.Is(e, identity.ErrForbidden) {
		t.Fatal("student publication", e)
	}
	production := db.NewAssessmentStore(f.store, true)
	if list, e := production.Offers(f.ctx); e != nil || len(list) != 0 {
		t.Fatal("preview leaked to production", list, e)
	}
	if e := production.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: f.offers[0].ID, Published: true, ApprovalRef: "not-commercial-approval"}); !errors.Is(e, assessments.ErrValidation) {
		t.Fatal("production fixture publication", e)
	}
	a, b := f.start(t, f.offers[0].ID)
	for n := 1; n < 4; n++ {
		if n > 1 {
			var e error
			a, e = f.api.Start(f.ctx, b, uuid.NewString(), assessments.Start{OfferID: f.offers[0].ID, Name: "Same browser"})
			if e != nil {
				t.Fatal(e)
			}
		}
		if _, e := f.api.Submit(f.ctx, b, a.ID, assessments.Submit{Revision: a.Revision}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := f.api.Start(f.ctx, b, uuid.NewString(), assessments.Start{OfferID: f.offers[0].ID, Name: "Fourth"}); !errors.Is(e, assessments.ErrLimit) {
		t.Fatal("browser limit", e)
	}
	for n := 0; n < 3; n++ {
		f.pass(t, f.offers[0].ID)
	}
	a, b = f.start(t, f.offers[0].ID)
	if _, e := f.api.Submit(f.ctx, b, a.ID, assessments.Submit{Revision: a.Revision}); e != nil {
		t.Fatal(e)
	}
	if _, e := f.api.Bind(f.ctx, f.session, b, a.ID, uuid.NewString()); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("account limit after cookie replacement", e)
	}
	if e := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: f.offers[0].ID, Published: false, ApprovalRef: "withdrawn fixture"}); e != nil {
		t.Fatal(e)
	}
	if _, e := f.api.Offer(f.ctx, f.offers[0].ID); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("withdrawn offer", e)
	}
}

func TestAssessmentPaymentEventsAndLateEvidence(t *testing.T) {
	f := newAssessmentFixture(t)
	o, v := f.paid(t)
	event := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", BodySHA256: sha256.Sum256([]byte("original fixture event")), Payment: &v.Payment, Order: &v.Order}
	if duplicate, e := f.store.Intake(f.ctx, "assessment_fixture_event", event); e != nil || duplicate {
		t.Fatal("intake", e)
	}
	if duplicate, e := f.store.Intake(f.ctx, "assessment_fixture_event", event); e != nil || !duplicate {
		t.Fatal("duplicate intake", e)
	}
	var id string
	if e := f.pool.QueryRow(f.ctx, "SELECT id FROM app.payment_events WHERE event_id='assessment_fixture_event'").Scan(&id); e != nil {
		t.Fatal(e)
	}
	if got, e := f.store.EventOrder(f.ctx, id); e != nil || got != o.ID {
		t.Fatal("routed payment", got, e)
	}
	if yes, e := f.store.IsAssessmentOrder(f.ctx, o.ID); e != nil || !yes {
		t.Fatal("worker dispatch", e)
	}
	if e := f.store.CompleteEvent(f.ctx, id); e != nil {
		t.Fatal(e)
	}
	refund := payments.ProviderRefund{ID: "refund_fixture_route", PaymentID: v.Payment.ID, Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}
	event = payments.VerifiedWebhook{AccountID: "acc_test", Type: "refund.processed", BodySHA256: sha256.Sum256([]byte("fixture refund")), Refund: &refund}
	if _, e := f.store.Intake(f.ctx, "assessment_fixture_refund", event); e != nil {
		t.Fatal(e)
	}
	if e := f.pool.QueryRow(f.ctx, "SELECT id FROM app.payment_events WHERE event_id='assessment_fixture_refund'").Scan(&id); e != nil {
		t.Fatal(e)
	}
	if got, e := f.store.EventOrder(f.ctx, id); e != nil || got != o.ID {
		t.Fatal("refund routing", got, e)
	}
	event.BodySHA256 = sha256.Sum256([]byte("changed event"))
	if _, e := f.store.Intake(f.ctx, "assessment_fixture_refund", event); !errors.Is(e, checkout.ErrConflict) {
		t.Fatal("conflicting duplicate", e)
	}
	if _, e := f.api.Work(f.ctx, o.ID); e == nil {
		t.Fatal("conflict did not hold financial authority")
	}
}

func TestAssessmentLateCaptureAndResultTamper(t *testing.T) {
	f := newAssessmentFixture(t)
	a := f.pass(t, f.offers[0].ID)
	o, e := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: a.ID, AcceptTerms: true})
	if e != nil {
		t.Fatal(e)
	}
	w, _, e := f.api.Claim(f.ctx, f.session, o.ID)
	if e != nil {
		t.Fatal(e)
	}
	p := payments.ProviderOrder{ID: "late_order", Receipt: w.Receipt, MerchantContext: w.Merchant, Total: payments.Money{AmountPaise: o.Choice.TotalPaise, Currency: "INR"}}
	if e = f.api.Associate(f.ctx, o.ID, p); e != nil {
		t.Fatal(e)
	}
	v := payments.VerifiedObservation{Order: p, Payment: payments.ProviderPayment{ID: "late_payment", OrderID: p.ID, MerchantContext: p.MerchantContext, Total: p.Total, Captured: true, Status: "captured"}, Refunds: []payments.ProviderRefund{}, RefundsComplete: true, CaptureTiming: payments.CaptureEvidence{Kind: payments.ServerObserved, CapturedBy: o.ExpiresAt, Reference: "late evidence fixture"}}
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	held, e := f.api.Order(f.ctx, f.session, o.ID)
	if e != nil || held.Status != "held" {
		t.Fatal("late capture granted", held, e)
	}
	if _, e = f.api.Issue(f.ctx, f.session, a.OfferID, uuid.NewString()); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("held payment certificate", e)
	}
	if _, e = f.owner.Exec(f.ctx, `UPDATE app.assessment_attempts SET result='{"score":0,"total":3,"passed":true}' WHERE id=$1`, a.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.Entitlements(f.ctx, f.session); !errors.Is(e, checkout.ErrRecovery) {
		t.Fatal("forged score", e)
	}
}

func TestAssessmentJournalRetryAndSchemaBoundary(t *testing.T) {
	f := newAssessmentFixture(t)
	a, b := f.start(t, f.offers[0].ID)
	if _, e := f.api.Submit(f.ctx, b, a.ID, assessments.Submit{Revision: a.Revision}); e != nil {
		t.Fatal(e)
	}
	key := uuid.NewString()
	f.journal.mu.Lock()
	f.journal.failStage = "applied"
	f.journal.mu.Unlock()
	if _, e := f.api.Bind(f.ctx, f.session, b, a.ID, key); !errors.Is(e, checkout.ErrPending) {
		t.Fatal("missing receipt", e)
	}
	if _, e := f.api.Attempt(f.ctx, b, a.ID); e == nil {
		t.Fatal("unconfirmed binding visible")
	}
	f.journal.mu.Lock()
	f.journal.failStage = ""
	f.journal.mu.Unlock()
	if _, e := f.api.Bind(f.ctx, f.session, b, a.ID, key); e != nil {
		t.Fatal("binding original retry", e)
	}
	for _, table := range []string{"assessment_banks", "assessment_offers", "assessment_choices", "assessment_publications", "assessment_attempts", "assessment_orders", "assessment_order_items", "assessment_certificates", "assessment_revocations"} {
		var rls bool
		if e := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&rls); e != nil || !rls {
			t.Fatal("RLS", table, e)
		}
		if _, e := f.pool.Exec(f.ctx, "DELETE FROM app."+table); e == nil {
			t.Fatal("runtime delete", table)
		}
	}
	limiter := db.NewStore(f.pool, []byte("original-assessment-fixture-rate-key"))
	for n := 0; n < 6; n++ {
		if e := limiter.AllowAssessmentRequest(context.Background(), "start", "192.0.2.91"); e != nil {
			t.Fatal(e)
		}
	}
	if e := limiter.AllowAssessmentRequest(context.Background(), "start", "192.0.2.91"); !errors.Is(e, assessments.ErrRateLimited) {
		t.Fatal("start abuse limit", e)
	}
}

type assessmentFixture struct {
	financeFixture
	api    *db.AssessmentStore
	staff  identity.Session
	offers []assessments.Offer
	choice assessments.Choice
}

func newAssessmentFixture(t *testing.T) assessmentFixture {
	t.Helper()
	f := newFinanceBaseFixture(t)
	staff := f.actor(t, "super_admin")
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); e != nil {
		t.Fatal(e)
	}
	a := assessmentFixture{financeFixture: f, api: db.NewAssessmentStore(f.store, false), staff: staff}
	for _, title := range []string{"NONPRODUCTION shape practice", "NONPRODUCTION number practice"} {
		b := assessments.Bank{ID: uuid.NewString(), SubjectID: uuid.NewString(), Version: 1, Questions: []assessments.KeyedQuestion{{Question: assessments.Question{ID: "q1", Prompt: "Which shape has three sides?", Options: []assessments.Option{{ID: "a", Text: "Triangle"}, {ID: "b", Text: "Square"}}}, CorrectOptionID: "a"}, {Question: assessments.Question{ID: "q2", Prompt: "Which number follows four?", Options: []assessments.Option{{ID: "a", Text: "Five"}, {ID: "b", Text: "Three"}}}, CorrectOptionID: "a"}, {Question: assessments.Question{ID: "q3", Prompt: "Which item names a colour?", Options: []assessments.Option{{ID: "a", Text: "Blue"}, {ID: "b", Text: "Table"}}}, CorrectOptionID: "a"}}}
		if e := a.api.Draft(f.ctx, staff, uuid.NewString(), assessments.Draft{Bank: &b}); e != nil {
			t.Fatal("bank", e)
		}
		o := assessments.Offer{ID: uuid.NewString(), SubjectID: b.SubjectID, Version: 1, Title: title, Summary: "Original disposable practice fixture. Not a commercial course.", BankID: b.ID, QuestionCount: 3, DurationSeconds: 120, PassPercent: 67, MaxAttempts: 3, Terms: "Nonproduction test only", Nonproduction: true}
		if e := a.api.Draft(f.ctx, staff, uuid.NewString(), assessments.Draft{Offer: &o}); e != nil {
			t.Fatal("offer", e)
		}
		if e := a.api.Publish(f.ctx, staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "disposable-fixture"}); e != nil {
			t.Fatal("publish", e)
		}
		a.offers = append(a.offers, o)
	}
	a.choice = assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION practice bundle", Kind: "bundle", Currency: "INR", TotalPaise: 700, Terms: "Disposable fixture, no real purchase", Nonproduction: true, Items: []assessments.Item{{OfferID: a.offers[0].ID, Title: a.offers[0].Title, AmountPaise: 300}, {OfferID: a.offers[1].ID, Title: a.offers[1].Title, AmountPaise: 400}}}
	if e := a.api.Draft(f.ctx, staff, uuid.NewString(), assessments.Draft{Choice: &a.choice}); e != nil {
		t.Fatal(e)
	}
	if e := a.api.Publish(f.ctx, staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: a.choice.ID, Published: true, ApprovalRef: "disposable-fixture"}); e != nil {
		t.Fatal(e)
	}
	for _, item := range a.choice.Items {
		single := assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION single practice", Kind: "single", Currency: "INR", TotalPaise: item.AmountPaise, Items: []assessments.Item{item}, Terms: "Disposable fixture, no real purchase", Nonproduction: true}
		if e := a.api.Draft(f.ctx, staff, uuid.NewString(), assessments.Draft{Choice: &single}); e != nil {
			t.Fatal(e)
		}
		if e := a.api.Publish(f.ctx, staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: single.ID, Published: true, ApprovalRef: "disposable-fixture"}); e != nil {
			t.Fatal(e)
		}
	}
	return a
}
func (f assessmentFixture) start(t *testing.T, offer string) (assessments.Attempt, []byte) {
	t.Helper()
	hash := sha256.Sum256([]byte(uuid.NewString()))
	a, e := f.api.Start(f.ctx, hash[:], uuid.NewString(), assessments.Start{OfferID: offer, Name: "Practice Learner"})
	if e != nil {
		t.Fatal(e)
	}
	return a, hash[:]
}
func (f assessmentFixture) pass(t *testing.T, offer string) assessments.Attempt {
	t.Helper()
	a, b := f.start(t, offer)
	a, e := f.api.Save(f.ctx, b, a.ID, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: "q1", OptionID: "a"}, {QuestionID: "q2", OptionID: "a"}, {QuestionID: "q3", OptionID: "a"}}})
	if e != nil {
		t.Fatal(e)
	}
	a, e = f.api.Submit(f.ctx, b, a.ID, assessments.Submit{Revision: a.Revision})
	if e != nil || !a.Result.Passed {
		t.Fatal(a, e)
	}
	key := uuid.NewString()
	a, e = f.api.Bind(f.ctx, f.session, b, a.ID, key)
	if e != nil {
		t.Fatal("bind", e)
	}
	if _, e = f.api.Bind(f.ctx, f.session, b, a.ID, key); e != nil {
		t.Fatal("bind replay", e)
	}
	return a
}
func (f assessmentFixture) paid(t *testing.T) (assessments.Order, payments.VerifiedObservation) {
	t.Helper()
	a := f.pass(t, f.offers[0].ID)
	id := uuid.NewString()
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: a.ID, AcceptTerms: true}
	o, e := f.api.Prepare(f.ctx, f.session, id, in)
	if e != nil {
		t.Fatal("prepare", e)
	}
	if _, e = f.api.Prepare(f.ctx, f.session, id, in); e != nil {
		t.Fatal("order replay", e)
	}
	w, claimed, e := f.api.Claim(f.ctx, f.session, id)
	if e != nil || !claimed {
		t.Fatal("claim", e, claimed)
	}
	if _, claimed, e = f.api.Claim(f.ctx, f.session, id); e != nil || claimed {
		t.Fatal("duplicate dispatch", e, claimed)
	}
	p := payments.ProviderOrder{ID: "order_" + id, Receipt: w.Receipt, MerchantContext: w.Merchant, Total: payments.Money{AmountPaise: o.Choice.TotalPaise, Currency: "INR"}}
	if e = f.api.Associate(f.ctx, id, p); e != nil {
		t.Fatal("associate", e)
	}
	v := payments.VerifiedObservation{Order: p, Payment: payments.ProviderPayment{ID: "pay_" + id, OrderID: p.ID, MerchantContext: w.Merchant, Status: "captured", Captured: true, Total: p.Total}, Refunds: []payments.ProviderRefund{}, RefundsComplete: true, RefundsObservedAt: time.Now().UTC(), CaptureTiming: payments.CaptureEvidence{Kind: payments.ServerObserved, CapturedBy: time.Now().UTC(), Reference: "local provider observation"}}
	if e = f.api.Observe(f.ctx, id, v); e != nil {
		t.Fatal("observe", e)
	}
	o, e = f.api.Order(f.ctx, f.session, id)
	if e != nil || o.Status != "paid" {
		t.Fatal("paid", o, e)
	}
	return o, v
}
func TestAssessmentSavedDeadlineAndConcurrentSubmit(t *testing.T) {
	f := newAssessmentFixture(t)
	a, b := f.start(t, f.offers[0].ID)
	wrong := sha256.Sum256([]byte("wrong"))
	if _, e := f.api.Attempt(f.ctx, wrong[:], a.ID); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("cookie isolation", e)
	}
	in := assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: "q1", OptionID: "a"}}}
	saved, e := f.api.Save(f.ctx, b, a.ID, in)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.Save(f.ctx, b, a.ID, in); e != nil {
		t.Fatal("save retry", e)
	}
	in.Answers[0].OptionID = "b"
	if _, e = f.api.Save(f.ctx, b, a.ID, in); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("stale save", e)
	}
	refreshed, e := f.api.Attempt(f.ctx, b, a.ID)
	if e != nil || !refreshed.DeadlineAt.Equal(a.DeadlineAt) || len(refreshed.Answers) != 1 {
		t.Fatal("refresh", e)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := f.api.Submit(f.ctx, b, a.ID, assessments.Submit{Revision: saved.Revision})
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal("concurrent submit", e)
		}
	}
	if _, e = f.api.Save(f.ctx, b, a.ID, assessments.Save{Revision: saved.Revision + 1, Answers: []assessments.Answer{}}); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("final mutation", e)
	}
	a, b = f.start(t, f.offers[0].ID)
	if _, e = f.owner.Exec(f.ctx, "UPDATE app.assessment_attempts SET started_at=started_at-interval '3 minutes',deadline_at=deadline_at-interval '3 minutes' WHERE id=$1", a.ID); e != nil {
		t.Fatal(e)
	}
	timed, e := f.api.Save(f.ctx, b, a.ID, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: "q1", OptionID: "a"}}})
	if e != nil || timed.Status != "timed_out" || timed.Result.Score != 0 {
		t.Fatal("deadline", timed, e)
	}
}
func TestAssessmentBundlePerItemAndRefund(t *testing.T) {
	f := newAssessmentFixture(t)
	other := f.actor(t, "student")
	o, v := f.paid(t)
	if _, e := f.api.Order(f.ctx, other, o.ID); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("order ownership", e)
	}
	items, e := f.api.Entitlements(f.ctx, f.session)
	if e != nil || len(items) != 2 || !items[0].Passed || items[1].Passed {
		t.Fatal("per-item passes", items, e)
	}
	if _, e = f.api.Issue(f.ctx, f.session, f.offers[1].ID, uuid.NewString()); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("unpased certificate", e)
	}
	c, e := f.api.Issue(f.ctx, f.session, f.offers[0].ID, uuid.NewString())
	if e != nil {
		t.Fatal("issue", e)
	}
	public, e := f.api.PublicCertificate(f.ctx, c.ID)
	if e != nil || public.Name != "" || public.Status != "valid" {
		t.Fatal("public", public, e)
	}
	if _, e = f.api.Certificate(f.ctx, other, c.ID); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("certificate ownership", e)
	}
	f.pass(t, f.offers[1].ID)
	if _, e = f.api.Issue(f.ctx, f.session, f.offers[1].ID, uuid.NewString()); e != nil {
		t.Fatal("second certificate", e)
	}
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal("duplicate capture", e)
	}
	v.Payment.AmountRefundedPaise = 100
	v.ProcessedRefundPaise = 100
	v.Refunds = []payments.ProviderRefund{{ID: "refund_fixture", PaymentID: v.Payment.ID, Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}}
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal("refund", e)
	}
	public, e = f.api.PublicCertificate(f.ctx, c.ID)
	if e != nil || public.Status != "revoked" {
		t.Fatal("refund revocation", public, e)
	}
	v.Payment.AmountRefundedPaise = 0
	v.ProcessedRefundPaise = 0
	v.Refunds = nil
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal("delayed capture", e)
	}
	public, e = f.api.PublicCertificate(f.ctx, c.ID)
	if e != nil || public.Status != "revoked" {
		t.Fatal("reinstated by old event", e)
	}
}
func TestAssessmentTamperAndRecovery(t *testing.T) {
	f := newAssessmentFixture(t)
	o, _ := f.paid(t)
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.assessment_orders SET status='pending' WHERE id=$1", o.ID); e != nil {
		t.Fatal(e)
	}
	if _, e := f.api.Order(f.ctx, f.session, o.ID); !errors.Is(e, checkout.ErrRecovery) {
		t.Fatal("tampered projection", e)
	}
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.assessment_orders SET status='paid' WHERE id=$1", o.ID); e != nil {
		t.Fatal(e)
	}
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.assessment_orders SET snapshot=jsonb_set(snapshot,'{total_paise}','1') WHERE id=$1", o.ID); e == nil {
		t.Fatal("immutable order price changed")
	}
	if e := f.api.Revoke(f.ctx, f.staff, o.ID, uuid.NewString(), assessments.Revocation{Reason: "Fixture revocation"}); e != nil {
		t.Fatal(e)
	}
	items, e := f.api.Entitlements(f.ctx, f.session)
	if e != nil || items[0].State != "revoked" {
		t.Fatal(items, e)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.Offers(f.ctx); e == nil {
		t.Fatal("held history exposed catalog")
	}
}
