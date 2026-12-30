package db_test

import (
	"crypto/sha256"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestAssessmentLegacyPaidOrderAndIssuedCertificate(t *testing.T) {
	f := newAssessmentFixture(t)
	id, o, e := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID)
	if e != nil {
		t.Fatal("legacy history", e)
	}
	o, v := f.capture(t, o)
	c, e := db.IssueLegacyAssessmentForTest(f.ctx, f.api, f.session, id, o.ID)
	if e != nil || c.Status != "valid" {
		t.Fatal("legacy issued proof", c, e)
	}
	if _, e = f.api.Attempt(f.ctx, f.session, id); !errors.Is(e, assessments.ErrLegacy) {
		t.Fatal("legacy questions", e)
	}
	reused, e := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true})
	if e != nil || reused.ID != o.ID || reused.Status != "paid" {
		t.Fatal("legacy repurchase", reused, e)
	}
	current := f.pass(t, f.offers[1].ID)
	if !current.Bound {
		t.Fatal("legacy paid item not reusable")
	}
	if _, e = f.api.Issue(f.ctx, f.session, current.OfferID, uuid.NewString()); e != nil {
		t.Fatal("new paid item certificate", e)
	}
	v.Payment.AmountRefundedPaise = 100
	v.ProcessedRefundPaise = 100
	v.Refunds = []payments.ProviderRefund{{ID: "legacy_refund", PaymentID: v.Payment.ID, Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}}
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	if public, e := f.api.PublicCertificate(f.ctx, c.ID); e != nil || public.Status != "revoked" || public.Name != "" {
		t.Fatal("legacy refund verification", public, e)
	}
}

func TestAssessmentPaidAccessBeforeQuestions(t *testing.T) {
	f := newAssessmentFixture(t)
	start := assessments.Start{OfferID: f.offers[0].ID, Name: "Paid practice learner"}
	if a, e := f.api.Start(f.ctx, f.session, uuid.NewString(), start); !errors.Is(e, assessments.ErrAccess) || len(a.Questions) != 0 {
		t.Fatal("unpaid access", a, e)
	}
	provider := &assessmentProvider{}
	service := assessments.NewService(f.api, provider)
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true}
	o, e := service.Create(f.ctx, f.session, uuid.NewString(), in)
	if e != nil || o.Status != "pending" || o.Checkout == nil {
		t.Fatal(o, e)
	}
	for n := 0; n < 2; n++ {
		reused, e := service.Create(f.ctx, f.session, uuid.NewString(), in)
		if e != nil || reused.ID != o.ID || provider.calls != 1 {
			t.Fatal("new-key duplicate checkout", reused, e, provider.calls)
		}
	}
	orders, e := f.api.Orders(f.ctx, f.session)
	if e != nil || len(orders) != 1 || orders[0].ID != o.ID {
		t.Fatal("order recovery", orders, e)
	}
	items, e := f.api.Entitlements(f.ctx, f.session)
	if e != nil || len(items) != 2 || items[0].State != "pending" || items[0].Passed {
		t.Fatal("pending entitlements", items, e)
	}
	choices, e := f.api.Choices(f.ctx, start.OfferID)
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range choices {
		if c.Kind == "single" {
			if _, e = f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: c.ID, AcceptTerms: true}); !errors.Is(e, checkout.ErrPurchaseExists) {
				t.Fatal("overlap charged", e)
			}
		}
	}
	v := payments.VerifiedObservation{Order: provider.order, Payment: payments.ProviderPayment{ID: "payment_paid_gate", OrderID: provider.order.ID, MerchantContext: provider.order.MerchantContext, Total: provider.order.Total, Status: "failed"}}
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	failed, e := f.api.Order(f.ctx, f.session, o.ID)
	if e != nil || failed.PaymentState != "failed" {
		t.Fatal("failed payment state", failed, e)
	}
	if a, e := f.api.Start(f.ctx, f.session, uuid.NewString(), start); !errors.Is(e, assessments.ErrAccess) || len(a.Questions) != 0 {
		t.Fatal("failed payment questions", a, e)
	}
	v.Payment.Captured = true
	v.Payment.Status = "captured"
	v.RefundsComplete = true
	v.CaptureTiming = payments.CaptureEvidence{Kind: payments.ServerObserved, CapturedBy: time.Now().UTC(), Reference: "nonproduction gate fixture"}
	if e = f.api.Observe(f.ctx, o.ID, v); e != nil {
		t.Fatal(e)
	}
	key := uuid.NewString()
	a, e := f.api.Start(f.ctx, f.session, key, start)
	if e != nil || !a.Bound || len(a.Questions) != 3 || a.Result != nil {
		t.Fatal("paid start", a, e)
	}
	replayed, e := f.api.Start(f.ctx, f.session, key, start)
	if e != nil || !replayed.DeadlineAt.Equal(a.DeadlineAt) {
		t.Fatal("start retry", replayed, e)
	}
	start.Name = "Changed identity"
	if _, e = f.api.Start(f.ctx, f.session, key, start); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("tampered start replay", e)
	}
	other := f.actor(t, "student")
	if _, e = f.api.Attempt(f.ctx, other, a.ID); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("foreign read", e)
	}
	if _, e = f.api.Save(f.ctx, other, a.ID, assessments.Save{Revision: a.Revision}); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("foreign save", e)
	}
	if _, e = f.api.Submit(f.ctx, other, a.ID, assessments.Submit{Revision: a.Revision}); !errors.Is(e, assessments.ErrNotFound) {
		t.Fatal("foreign submit", e)
	}
	if history, e := f.api.Orders(f.ctx, other); e != nil || len(history) != 0 {
		t.Fatal("foreign history", history, e)
	}
	items, e = f.api.Entitlements(f.ctx, f.session)
	if e != nil || items[0].State != "active" || items[0].AttemptID == nil || *items[0].AttemptID != a.ID || items[0].Passed {
		t.Fatal("resume without automatic pass", items, e)
	}
	if _, e = f.api.Issue(f.ctx, f.session, a.OfferID, uuid.NewString()); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("purchase granted pass", e)
	}
	if e = f.api.Revoke(f.ctx, f.staff, o.ID, uuid.NewString(), assessments.Revocation{Reason: "Nonproduction revocation"}); e != nil {
		t.Fatal(e)
	}
	for name, run := range map[string]func() (assessments.Attempt, error){
		"read": func() (assessments.Attempt, error) { return f.api.Attempt(f.ctx, f.session, a.ID) },
		"save": func() (assessments.Attempt, error) {
			return f.api.Save(f.ctx, f.session, a.ID, assessments.Save{Revision: a.Revision})
		},
		"submit": func() (assessments.Attempt, error) {
			return f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision})
		},
		"start": func() (assessments.Attempt, error) { return f.api.Start(f.ctx, f.session, uuid.NewString(), start) },
	} {
		got, e := run()
		if !errors.Is(e, assessments.ErrAccess) || len(got.Questions) != 0 {
			t.Fatal("revoked "+name, got, e)
		}
	}
	if reused, e := service.Create(f.ctx, f.session, uuid.NewString(), in); e != nil || reused.Status != "revoked" || provider.calls != 1 {
		t.Fatal("revoked checkout retry", reused, e)
	}
}

func TestAssessmentPaidDeadlineAndImmutableResult(t *testing.T) {
	f := newAssessmentDurationFixture(t, 30)
	f.paid(t)
	a, session := f.start(t, f.offers[0].ID)
	saved, e := f.api.Save(f.ctx, session, a.ID, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: "q1", OptionID: "a"}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.Submit(f.ctx, session, a.ID, assessments.Submit{Revision: a.Revision}); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("stale submit", e)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE app.assessment_attempts SET deadline_at=deadline_at+interval '1 second' WHERE id=$1", a.ID); e == nil {
		t.Fatal("deadline changed")
	}
	time.Sleep(time.Until(saved.DeadlineAt.Add(25 * time.Millisecond)))
	timed, e := f.api.Save(f.ctx, session, a.ID, assessments.Save{Revision: saved.Revision, Answers: []assessments.Answer{{QuestionID: "q2", OptionID: "a"}}})
	if e != nil || timed.Status != "timed_out" || timed.Result == nil || timed.Result.Score != 1 || !timed.DeadlineAt.Equal(a.DeadlineAt) {
		t.Fatal("server deadline", timed, e)
	}
	if _, e = f.api.Submit(f.ctx, session, a.ID, assessments.Submit{Revision: a.Revision}); e != nil {
		t.Fatal("terminal retry", e)
	}
	for _, query := range []string{
		`UPDATE app.assessment_attempts SET result='{"score":3,"total":3,"passed":true}' WHERE id=$1`,
		`UPDATE app.assessment_attempts SET account_id=NULL WHERE id=$1`,
		`UPDATE app.assessment_attempts SET status='in_progress',result=NULL WHERE id=$1`,
	} {
		if _, e = f.owner.Exec(f.ctx, query, a.ID); e == nil {
			t.Fatal("immutable attempt changed", query)
		}
	}
	if _, e = f.api.Issue(f.ctx, session, a.OfferID, uuid.NewString()); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("failed result issued certificate", e)
	}
}

func TestAssessmentPaidMigrationAndLegacyAttempt(t *testing.T) {
	f := newAssessmentFixture(t)
	down, e := os.ReadFile("migrations/000053_assessment_paid_access.down.sql")
	if e != nil {
		t.Fatal(e)
	}
	up, e := os.ReadFile("migrations/000053_assessment_paid_access.up.sql")
	if e != nil {
		t.Fatal(e)
	}
	selectionDown, e := os.ReadFile("migrations/000055_assessment_selection.down.sql")
	if e != nil {
		t.Fatal(e)
	}
	selectionUp, e := os.ReadFile("migrations/000055_assessment_selection.up.sql")
	if e != nil {
		t.Fatal(e)
	}
	tx, e := f.owner.Begin(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(f.ctx, string(selectionDown)); e != nil {
		t.Fatal("selection down", e)
	}
	if _, e = tx.Exec(f.ctx, string(down)); e != nil {
		t.Fatal("empty down", e)
	}
	legacy := uuid.NewString()
	hash := sha256.Sum256([]byte("nonproduction legacy attempt"))
	query := `INSERT INTO app.assessment_attempts(id,browser_hash,offer_id,request_hash,name,started_at,deadline_at) VALUES($1,$2,$3,$2,'Legacy learner',statement_timestamp(),statement_timestamp()+interval '120 seconds')`
	if _, e = tx.Exec(f.ctx, query, legacy, hash[:], f.offers[0].ID); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(f.ctx, string(up)); e != nil {
		t.Fatal("legacy upgrade", e)
	}
	if _, e = tx.Exec(f.ctx, string(selectionUp)); e != nil {
		t.Fatal("selection upgrade", e)
	}
	if e = tx.Commit(f.ctx); e != nil {
		t.Fatal(e)
	}
	if a, e := f.api.Attempt(f.ctx, f.session, legacy); !errors.Is(e, assessments.ErrLegacy) || len(a.Questions) != 0 {
		t.Fatal("legacy free questions", a, e)
	}
	if _, e = f.api.Bind(f.ctx, f.session, legacy, uuid.NewString()); !errors.Is(e, assessments.ErrLegacy) {
		t.Fatal("legacy rebound", e)
	}
	f.paid(t)
	f.pass(t, f.offers[0].ID)
	if _, e = f.owner.Exec(f.ctx, string(down)); e == nil {
		t.Fatal("paid-history rollback accepted")
	}
	var preserved bool
	if e = f.owner.QueryRow(f.ctx, "SELECT access_order_id IS NULL AND account_id IS NULL FROM app.assessment_attempts WHERE id=$1", legacy).Scan(&preserved); e != nil || !preserved {
		t.Fatal("legacy row reinterpreted", e)
	}
}
