package db_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
)

func quizDraftFixture(audience, field, status string) (assessments.Bank, assessments.Offer, assessments.Choice) {
	b := assessments.Bank{ID: uuid.NewString(), SubjectID: uuid.NewString(), Version: 1}
	for topic := 0; topic < 5; topic++ {
		for n := 0; n < 5; n++ {
			b.Questions = append(b.Questions, assessments.KeyedQuestion{Question: assessments.Question{ID: fmt.Sprintf("t%dq%d", topic, n), Prompt: fmt.Sprintf("NONPRODUCTION topic %d exercise %d: choose the word for a square.", topic+1, n+1), Options: []assessments.Option{{ID: "square", Text: "Square"}, {ID: "circle", Text: "Circle"}}}, CorrectOptionID: "square", TopicID: fmt.Sprintf("topic%d", topic), ReviewStatus: status})
		}
	}
	o := assessments.Offer{ID: uuid.NewString(), SubjectID: b.SubjectID, BankID: b.ID, Version: 1, Title: "NONPRODUCTION " + audience + " " + field + " exercise", Summary: "Original disposable practice questions, no commercial claim.", QuestionCount: 15, DurationSeconds: 600, PassPercent: 50, MaxAttempts: 3, Terms: "Disposable fixture only. Three total attempts; no real payment.", Quiz: &assessments.QuizPolicy{Version: 1, Audience: audience, AdvocateField: field, TopicCount: 5, QuestionsPerTopic: 3, PassCount: 8, CertificateTitle: "NONPRODUCTION " + audience + " " + field + " result", CertificatePrefix: "TEST-"}}
	c := assessments.Choice{ID: uuid.NewString(), Version: 1, Title: o.Title, Kind: "single", Currency: "INR", TotalPaise: 99900, Items: []assessments.Item{{OfferID: o.ID, Title: o.Title, AmountPaise: 99900}}, Terms: o.Terms}
	return b, o, c
}

func storeQuizDraft(t *testing.T, f assessmentFixture, b assessments.Bank, o assessments.Offer, c assessments.Choice, publish bool) {
	t.Helper()
	for _, d := range []assessments.Draft{{Bank: &b}, {Offer: &o}, {Choice: &c}} {
		if err := f.api.Draft(f.ctx, f.staff, uuid.NewString(), d); err != nil {
			t.Fatal("quiz draft", err)
		}
	}
	if publish {
		for _, p := range []assessments.Publication{{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "original-nonproduction-fixture"}, {Kind: "choice", ID: c.ID, Published: true, ApprovalRef: "original-nonproduction-fixture"}} {
			if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), p); err != nil {
				t.Fatal("fixture publication", err)
			}
		}
	}
}

func newQuizFixture(t *testing.T) (assessmentFixture, assessments.Bank, *cashfreeFixtureProvider, *assessments.Service) {
	t.Helper()
	f := cashfreeFixtureStore(newAssessmentFixture(t))
	b, o, c := quizDraftFixture("student", "", "Approved")
	storeQuizDraft(t, f, b, o, c, true)
	f.offers, f.choice = []assessments.Offer{o}, c
	p := newCashfreeFixtureProvider()
	return f, b, p, cashfreeFixtureService(t, f, p)
}

func payQuiz(t *testing.T, f assessmentFixture, p *cashfreeFixtureProvider, service *assessments.Service) assessments.Order {
	t.Helper()
	id := uuid.NewString()
	o, err := service.Create(f.ctx, f.session, id, assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true, CustomerPhone: "9876543210"})
	if err != nil || o.Choice.TotalPaise != 99900 || o.Checkout == nil || o.Checkout.Provider != "cashfree" {
		t.Fatal("cashfree quiz checkout", err)
	}
	if err := p.setState(id, "success"); err != nil {
		t.Fatal(err)
	}
	o, err = service.ReconcileAccount(f.ctx, f.session, id)
	if err != nil || o.Status != "paid" {
		t.Fatal("cashfree quiz confirmation", err)
	}
	return o
}

func TestQuizPaidSelectionRecoveryAndCertificates(t *testing.T) {
	f, bank, provider, service := newQuizFixture(t)
	in := assessments.Start{OfferID: f.offers[0].ID, Name: "Quiz fixture learner"}
	if _, err := f.api.Start(f.ctx, f.session, uuid.NewString(), in); !errors.Is(err, assessments.ErrAccess) {
		t.Fatal("unpaid quiz started", err)
	}
	order := payQuiz(t, f, provider, service)
	key := uuid.NewString()
	f.journal.mu.Lock()
	f.journal.failID, f.journal.failStage = key, "applied"
	f.journal.mu.Unlock()
	if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("uncertain start", err)
	}
	var original []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT selection FROM app.assessment_attempts WHERE id=$1", key).Scan(&original); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	f.journal.failID, f.journal.failStage = "", ""
	f.journal.mu.Unlock()
	a, err := f.api.Start(f.ctx, f.session, key, in)
	if err != nil || len(a.Questions) != 15 || a.DeadlineAt.Sub(a.StartedAt) != 600*time.Second {
		t.Fatal("recovered selection", err)
	}
	var recovered []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT selection FROM app.assessment_attempts WHERE id=$1", key).Scan(&recovered); err != nil || string(original) != string(recovered) {
		t.Fatal("selection changed on recovery", err)
	}
	for n := 0; n < 2; n++ {
		replay, err := f.api.Start(f.ctx, f.session, key, in)
		if err != nil || !reflect.DeepEqual(a.Questions, replay.Questions) || !a.DeadlineAt.Equal(replay.DeadlineAt) {
			t.Fatal("start replay", err)
		}
	}
	restarted, err := db.NewAssessmentStore(f.store, false).Attempt(f.ctx, f.session, key)
	if err != nil || !reflect.DeepEqual(a.Questions, restarted.Questions) || !a.DeadlineAt.Equal(restarted.DeadlineAt) {
		t.Fatal("fresh repository lost persisted selection", err)
	}
	if _, err := f.api.Attempt(f.ctx, f.actor(t, "student"), key); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("foreign account", err)
	}
	changed := in
	changed.Name = "Changed learner"
	if _, err := f.api.Start(f.ctx, f.session, key, changed); err == nil {
		t.Fatal("changed start body accepted")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.assessment_attempts SET selection=jsonb_set(selection,'{seed}',to_jsonb(repeat('f',64))) WHERE id=$1", key); err == nil {
		t.Fatal("immutable selection mutated")
	}
	seen := map[string]bool{}
	answers := []assessments.Answer{}
	for n, q := range a.Questions {
		seen[q.ID] = true
		if n < 8 {
			answers = append(answers, assessments.Answer{QuestionID: q.ID, OptionID: "square"})
		}
	}
	for _, q := range bank.Questions {
		if !seen[q.ID] {
			if _, err := f.api.Save(f.ctx, f.session, key, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: q.ID, OptionID: "square"}}}); !errors.Is(err, assessments.ErrValidation) {
				t.Fatal("unselected answer accepted", err)
			}
			break
		}
	}
	a, err = f.api.Save(f.ctx, f.session, key, assessments.Save{Revision: a.Revision, Answers: answers})
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := f.api.Attempt(f.ctx, f.session, key)
	if err != nil || !reflect.DeepEqual(refreshed.Questions, a.Questions) || !reflect.DeepEqual(refreshed.Answers, answers) {
		t.Fatal("refresh lost snapshot", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.api.Submit(f.ctx, f.session, key, assessments.Submit{Revision: a.Revision})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal("concurrent completion", err)
		}
	}
	a, err = f.api.Attempt(f.ctx, f.session, key)
	if err != nil || a.Result == nil || *a.Result != (assessments.Result{Score: 8, Total: 15, Passed: true}) {
		t.Fatal("selected-only score", a.Result, err)
	}
	c, err := f.api.Issue(f.ctx, f.session, in.OfferID, uuid.NewString())
	if err != nil || c.Title != f.offers[0].Quiz.CertificateTitle || c.AssessmentTitle != f.offers[0].Title || c.CertificateNumber != "TEST-"+c.ID || c.Result == nil || *c.Result != *a.Result {
		t.Fatal("quiz certificate", err)
	}
	public, err := f.api.PublicCertificate(f.ctx, c.ID)
	if err != nil || public.Name != "" || public.Result != nil || public.CertificateNumber != c.CertificateNumber {
		t.Fatal("public certificate privacy", err)
	}
	if err = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: in.OfferID, Published: false, ApprovalRef: "fixture withdrawal"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.api.Offer(f.ctx, in.OfferID); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("withdrawn offer public", err)
	}
	if _, err = f.api.Attempt(f.ctx, f.session, key); err != nil {
		t.Fatal("withdrawal stranded attempt", err)
	}
	if err = provider.setState(order.ID, "refund"); err != nil {
		t.Fatal(err)
	}
	if _, err = service.ReconcileAccount(f.ctx, f.session, order.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.api.Attempt(f.ctx, f.session, key); !errors.Is(err, assessments.ErrAccess) {
		t.Fatal("refund retained access", err)
	}
	c, err = f.api.Certificate(f.ctx, f.session, c.ID)
	if err != nil || c.Status != "revoked" {
		t.Fatal("refund certificate", err)
	}
}

func TestQuizPendingReviewAndMigrationHold(t *testing.T) {
	f := newAssessmentFixture(t)
	b, o, c := quizDraftFixture("student", "", "Pending")
	storeQuizDraft(t, f, b, o, c, false)
	if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "must-not-override-pending"}); !errors.Is(err, assessments.ErrValidation) {
		t.Fatal("pending bank publication", err)
	}
	if _, err := f.api.Offer(f.ctx, o.ID); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("pending draft public", err)
	}
	if _, err := f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: c.ID, AcceptTerms: true}); err == nil {
		t.Fatal("pending draft checkout")
	}
	down, err := os.ReadFile("migrations/000055_assessment_selection.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(down)); err == nil {
		t.Fatal("topic drafts allowed unsupported downgrade")
	}
	var status string
	if err := f.owner.QueryRow(f.ctx, "SELECT body->'questions'->0->>'review_status' FROM app.assessment_banks WHERE id=$1", b.ID).Scan(&status); err != nil || status != "Pending" {
		t.Fatal("review status changed", err)
	}
}

func TestQuizNeedsChangePublicationGate(t *testing.T) {
	f := newAssessmentFixture(t)
	b, o, c := quizDraftFixture("student", "", "Approved")
	b.Questions[0].ReviewStatus = "Needs change"
	storeQuizDraft(t, f, b, o, c, false)
	if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "must-not-override-needs-change"}); !errors.Is(err, assessments.ErrValidation) {
		t.Fatal("review correction allowed publication", err)
	}
	var status string
	if err := f.owner.QueryRow(f.ctx, "SELECT body->'questions'->0->>'review_status' FROM app.assessment_banks WHERE id=$1", b.ID).Scan(&status); err != nil || status != "Needs change" {
		t.Fatal("review correction not preserved", err)
	}
	if _, err := f.api.Offer(f.ctx, o.ID); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("review correction offer became public", err)
	}
}

func TestQuizExpiryAndRetakeAllowance(t *testing.T) {
	f, _, p, service := newQuizFixture(t)
	payQuiz(t, f, p, service)
	aborted, in := abortedAssessmentStart(t, f)
	if _, err := f.api.Start(f.ctx, f.session, aborted, in); !errors.Is(err, assessments.ErrStartAborted) {
		t.Fatal("quiz abort recovery", err)
	}
	var abortedRows int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.assessment_attempts WHERE id=$1", aborted).Scan(&abortedRows); err != nil || abortedRows != 0 {
		t.Fatal("aborted quiz persisted selection", err)
	}
	key, err := db.SeedExpiredQuizForTest(f.ctx, f.api, f.session, f.offers[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.api.Attempt(f.ctx, f.session, key)
	if err != nil || a.Status != "timed_out" || a.Result == nil || a.Result.Total != 15 || a.Result.Score != 8 || !a.Result.Passed || len(a.Questions) != 15 {
		t.Fatal("expired selected snapshot", err)
	}
	seeds := map[string]bool{}
	checkSeed := func(id string) {
		t.Helper()
		var seed string
		if err := f.owner.QueryRow(f.ctx, "SELECT selection->>'seed' FROM app.assessment_attempts WHERE id=$1", id).Scan(&seed); err != nil || len(seed) != 64 || seeds[seed] {
			t.Fatal("retake did not receive an independent seed", err)
		}
		seeds[seed] = true
	}
	checkSeed(key)
	for i := 1; i < 3; i++ {
		next, err := f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: f.offers[0].ID, Name: "Retake fixture"})
		if err != nil {
			t.Fatal(err)
		}
		checkSeed(next.ID)
		if _, err = f.api.Submit(f.ctx, f.session, next.ID, assessments.Submit{Revision: next.Revision}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: f.offers[0].ID, Name: "Retake fixture"}); !errors.Is(err, assessments.ErrLimit) {
		t.Fatal("fourth attempt", err)
	}
	if _, err = f.api.Save(f.ctx, f.session, key, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: a.Questions[0].ID, OptionID: "circle"}}}); !errors.Is(err, assessments.ErrConflict) {
		t.Fatal("late answer", err)
	}
	raw, _ := json.Marshal(a)
	if strings.Contains(string(raw), "seed") || strings.Contains(string(raw), "correct_option_id") {
		t.Fatal("private selection leak")
	}
}

func TestQuizMigrationPreservesLegacyHistory(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	a := f.pass(t, f.offers[0].ID)
	var before []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE id=$1", a.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(before), "Selection") {
		t.Fatal("legacy start receipt gained selection field")
	}
	for _, name := range []string{"000055_assessment_selection.down.sql", "000055_assessment_selection.up.sql"} {
		sql, err := os.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.owner.Exec(f.ctx, string(sql)); err != nil {
			t.Fatal("legacy migration roundtrip", err)
		}
	}
	var after []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE id=$1", a.ID).Scan(&after); err != nil || string(before) != string(after) {
		t.Fatal("old receipt rewritten", err)
	}
	if _, err := f.api.Attempt(f.ctx, f.session, a.ID); err != nil {
		t.Fatal("old attempt lost", err)
	}
	if _, err := f.api.Issue(f.ctx, f.session, f.offers[0].ID, uuid.NewString()); err != nil {
		t.Fatal("old certificate lost", err)
	}
}
