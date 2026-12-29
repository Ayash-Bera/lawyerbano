package db_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
)

func TestAssessmentCompletionAbortRecovery(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	other := f.actor(t, "student")
	a := savedAssessmentCompletion(t, f)
	aborted := interruptAssessmentCompletion(t, f, a)
	reconcileAssessmentAbort(t, f, aborted)
	if _, err := f.api.Submit(f.ctx, other, a.ID, assessments.Submit{Revision: a.Revision}); !errors.Is(err, assessments.ErrNotFound) {
		t.Fatal("foreign abort recovery", err)
	}
	f.api = db.NewAssessmentStore(f.store, false)
	got, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision})
	assertRecoveredAssessment(t, a, got, "submitted", err)
	if replay, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision}); err != nil || replay.Revision != got.Revision || *replay.Result != *got.Result {
		t.Fatal("completion replay", replay, err)
	}
	assertAssessmentCompletionHistory(t, f, a.ID, 1)
	if c, err := f.api.Issue(f.ctx, f.session, a.OfferID, uuid.NewString()); err != nil || c.Status != "valid" {
		t.Fatal("recovered pass cannot issue", c, err)
	}
	for i := 1; i < f.offers[0].MaxAttempts; i++ {
		next, session := f.start(t, a.OfferID)
		if _, err := f.api.Submit(f.ctx, session, next.ID, assessments.Submit{Revision: next.Revision}); err != nil {
			t.Fatal("recovery consumed another allowance", err)
		}
	}
	if _, err := f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: a.OfferID, Name: "Exhausted learner"}); !errors.Is(err, assessments.ErrLimit) {
		t.Fatal("recovery reset allowance", err)
	}
}

func TestAssessmentCompletionAbortConcurrentRetry(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	a := savedAssessmentCompletion(t, f)
	for i := 0; i < 2; i++ {
		reconcileAssessmentAbort(t, f, interruptAssessmentCompletion(t, f, a))
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan struct {
		attempt assessments.Attempt
		err     error
	}, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision})
			results <- struct {
				attempt assessments.Attempt
				err     error
			}{got, err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	for result := range results {
		assertRecoveredAssessment(t, a, result.attempt, "submitted", result.err)
	}
	assertAssessmentCompletionHistory(t, f, a.ID, 2)
}

func TestAssessmentCompletionAbortTimeoutRead(t *testing.T) {
	f := newAssessmentDurationFixture(t, 30)
	f.paid(t)
	a := savedAssessmentCompletion(t, f)
	reconcileAssessmentAbort(t, f, interruptAssessmentCompletion(t, f, a))
	remaining, err := f.api.Attempt(f.ctx, f.session, a.ID)
	if err != nil || remaining.Status != "in_progress" || remaining.Revision != a.Revision || !remaining.DeadlineAt.Equal(a.DeadlineAt) {
		t.Fatal("abort changed active attempt", remaining, err)
	}
	time.Sleep(time.Until(a.DeadlineAt.Add(25 * time.Millisecond)))
	got, err := f.api.Attempt(f.ctx, f.session, a.ID)
	assertRecoveredAssessment(t, a, got, "timed_out", err)
	if replay, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision}); err != nil || replay.Revision != got.Revision || *replay.Result != *got.Result {
		t.Fatal("timeout submit replay", replay, err)
	}
	if _, err := f.api.Save(f.ctx, f.session, a.ID, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{}}); !errors.Is(err, assessments.ErrConflict) {
		t.Fatal("timeout replaced saved answers", err)
	}
	assertAssessmentCompletionHistory(t, f, a.ID, 1)
}

func TestAssessmentCompletionSuccessorPendingRead(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	a := savedAssessmentCompletion(t, f)
	reconcileAssessmentAbort(t, f, interruptAssessmentCompletion(t, f, a))
	f.journal.mu.Lock()
	f.journal.failStage = "applied"
	f.journal.mu.Unlock()
	if _, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision}); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("successor receipt interruption", err)
	}
	if got, err := f.api.Attempt(f.ctx, f.session, a.ID); !errors.Is(err, checkout.ErrPending) || got.Result != nil {
		t.Fatal("unconfirmed successor exposed result", got, err)
	}
	f.journal.mu.Lock()
	f.journal.failStage = ""
	f.journal.mu.Unlock()
	got, err := f.api.Attempt(f.ctx, f.session, a.ID)
	assertRecoveredAssessment(t, a, got, "submitted", err)
	assertAssessmentCompletionHistory(t, f, a.ID, 1)
}

func TestAssessmentCompletionAbortRequiresReceipt(t *testing.T) {
	for _, failure := range []string{"missing", "changed"} {
		t.Run(failure, func(t *testing.T) {
			f := newAssessmentFixture(t)
			f.paid(t)
			a := savedAssessmentCompletion(t, f)
			aborted := interruptAssessmentCompletion(t, f, a)
			reconcileAssessmentAbort(t, f, aborted)
			f.journal.mu.Lock()
			receipt := f.journal.records[aborted+"applied"]
			if failure == "missing" {
				delete(f.journal.records, aborted+"applied")
			} else {
				f.journal.records[aborted+"applied"] = "nonproduction altered abort receipt"
			}
			f.journal.mu.Unlock()
			if receipt == "" {
				t.Fatal("abort fixture missing receipt")
			}
			if got, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision}); !errors.Is(err, checkout.ErrRecovery) || got.Result != nil {
				t.Fatal("unverified abort completed", got, err)
			}
			if got, err := f.api.Attempt(f.ctx, f.session, a.ID); !errors.Is(err, checkout.ErrRecovery) || got.Result != nil {
				t.Fatal("unverified abort read", got, err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE kind='assessment_bind'").Scan(&count); err != nil || count != 1 {
				t.Fatal("unverified abort reserved successor", count, err)
			}
			f.journal.mu.Lock()
			f.journal.records[aborted+"applied"] = receipt
			f.journal.mu.Unlock()
			got, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision})
			assertRecoveredAssessment(t, a, got, "submitted", err)
			assertAssessmentCompletionHistory(t, f, a.ID, 1)
		})
	}
}

func savedAssessmentCompletion(t *testing.T, f assessmentFixture) assessments.Attempt {
	t.Helper()
	a, session := f.start(t, f.offers[0].ID)
	a, err := f.api.Save(f.ctx, session, a.ID, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: "q1", OptionID: "a"}, {QuestionID: "q2", OptionID: "a"}, {QuestionID: "q3", OptionID: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func interruptAssessmentCompletion(t *testing.T, f assessmentFixture, a assessments.Attempt) string {
	t.Helper()
	f.journal.mu.Lock()
	f.journal.failStage = "intent"
	f.journal.mu.Unlock()
	if _, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision}); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("interrupted submission", err)
	}
	var aborted string
	if err := f.owner.QueryRow(f.ctx, "SELECT id::text FROM app.financial_operations WHERE kind='assessment_bind' AND state='prepared'").Scan(&aborted); err != nil {
		t.Fatal(err)
	}
	return aborted
}

func reconcileAssessmentAbort(t *testing.T, f assessmentFixture, aborted string) {
	t.Helper()
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", aborted); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	f.journal.failStage = ""
	f.journal.mu.Unlock()
	if err := f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	var result []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT state,result_body FROM app.financial_operations WHERE id=$1", aborted).Scan(&state, &result); err != nil || state != "confirmed" || string(result) != `{"error":"operation_aborted"}` {
		t.Fatal("unconfirmed abort", state, string(result), err)
	}

}

func assertRecoveredAssessment(t *testing.T, before, got assessments.Attempt, status string, err error) {
	t.Helper()
	if err != nil || got.ID != before.ID || got.Status != status || got.Result == nil || !got.Result.Passed || got.Result.Score != 3 || got.Revision != before.Revision+1 || !got.DeadlineAt.Equal(before.DeadlineAt) || !got.StartedAt.Equal(before.StartedAt) {
		t.Fatal("confirmed abort stranded attempt", got, err)
	}
}

func assertAssessmentCompletionHistory(t *testing.T, f assessmentFixture, attempt string, aborts int) {
	t.Helper()
	var total, rejected, completed int
	query := `SELECT count(*),count(*) FILTER (WHERE state='confirmed' AND convert_from(result_body,'UTF8')::jsonb->>'error'='operation_aborted'),count(*) FILTER (WHERE state='confirmed' AND convert_from(result_body,'UTF8')::jsonb ? 'data') FROM app.financial_operations WHERE kind='assessment_bind' AND convert_from(intent_body,'UTF8')::jsonb#>>'{request,ID}'=$1`
	if err := f.owner.QueryRow(f.ctx, query, attempt).Scan(&total, &rejected, &completed); err != nil || total != aborts+1 || rejected != aborts || completed != 1 {
		t.Fatal("completion did not preserve one scored result", total, rejected, completed, err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("completion history invalid", err)
	}
}
