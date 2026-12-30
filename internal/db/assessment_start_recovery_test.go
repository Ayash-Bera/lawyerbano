package db_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/google/uuid"
)

func TestAssessmentStartAbortRecovery(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	key := uuid.NewString()
	in := assessments.Start{OfferID: f.offers[0].ID, Name: "Recovery learner"}
	f.journal.mu.Lock()
	f.journal.failStage = "intent"
	f.journal.mu.Unlock()
	if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("start interruption", err)
	}
	reconcileAssessmentAbort(t, f, key)
	if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, assessments.ErrStartAborted) {
		t.Fatal("confirmed abort lacks explicit safe retry outcome", err)
	}
	for i := 0; i < f.offers[0].MaxAttempts; i++ {
		a, err := f.api.Start(f.ctx, f.session, uuid.NewString(), in)
		if err != nil {
			t.Fatal("abort consumed paid allowance", err)
		}
		if _, err = f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.api.Start(f.ctx, f.session, uuid.NewString(), in); !errors.Is(err, assessments.ErrLimit) {
		t.Fatal("allowance reset", err)
	}
	if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, assessments.ErrStartAborted) {
		t.Fatal("original abort evidence lost", err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func abortedAssessmentStart(t *testing.T, f assessmentFixture) (string, assessments.Start) {
	t.Helper()
	key := uuid.NewString()
	in := assessments.Start{OfferID: f.offers[0].ID, Name: "Recovery learner", Profile: "Original profile"}
	f.journal.mu.Lock()
	f.journal.failStage = "intent"
	f.journal.mu.Unlock()
	if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	reconcileAssessmentAbort(t, f, key)
	return key, in
}

func TestAssessmentStartAbortDenials(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	other := f.actor(t, "student")
	key, in := abortedAssessmentStart(t, f)
	for _, field := range []string{"account", "offer", "name", "profile"} {
		body, session := in, f.session
		switch field {
		case "account":
			session = other
		case "offer":
			body.OfferID = f.offers[1].ID
		case "name":
			body.Name = "Changed name"
		case "profile":
			body.Profile = "Changed profile"
		}
		if _, err := f.api.Start(f.ctx, session, key, body); err == nil || errors.Is(err, assessments.ErrStartAborted) {
			t.Fatal("mismatched start declared aborted", field, err)
		}
	}
	for _, stage := range []string{"intent", "applied"} {
		for _, corruption := range []string{"missing", "changed"} {
			f.journal.mu.Lock()
			receipt := f.journal.records[key+stage]
			if corruption == "missing" {
				delete(f.journal.records, key+stage)
			} else {
				f.journal.records[key+stage] = "altered original start receipt"
			}
			f.journal.mu.Unlock()
			if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, checkout.ErrRecovery) || errors.Is(err, assessments.ErrStartAborted) {
				t.Fatal("unverified abort", stage, corruption, err)
			}
			f.journal.mu.Lock()
			f.journal.records[key+stage] = receipt
			f.journal.mu.Unlock()
		}
	}
	if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, assessments.ErrStartAborted) {
		t.Fatal(err)
	}
}

func TestAssessmentStartAbortConcurrentRecovery(t *testing.T) {
	f := newAssessmentFixture(t)
	f.paid(t)
	key, in := abortedAssessmentStart(t, f)
	var wg sync.WaitGroup
	errorsCh := make(chan error, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := f.api.Start(f.ctx, f.session, key, in); errorsCh <- err }()
	}
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		if !errors.Is(err, assessments.ErrStartAborted) {
			t.Fatal("concurrent abort classification", err)
		}
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.assessment_attempts").Scan(&count); err != nil || count != 0 {
		t.Fatal("abort created attempt", count, err)
	}
	newKey := uuid.NewString()
	a, err := f.api.Start(f.ctx, f.session, newKey, in)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := f.api.Start(f.ctx, f.session, newKey, in)
	if err != nil || replay.ID != a.ID || !replay.DeadlineAt.Equal(a.DeadlineAt) {
		t.Fatal("replacement replay", err)
	}
}

func TestAssessmentStartUncertainAndCompletedRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newAssessmentFixture(t)
			f.paid(t)
			key := uuid.NewString()
			in := assessments.Start{OfferID: f.offers[0].ID, Name: "Pending learner"}
			f.journal.mu.Lock()
			f.journal.failStage = stage
			f.journal.mu.Unlock()
			for n := 0; n < 2; n++ {
				if _, err := f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, checkout.ErrPending) || errors.Is(err, assessments.ErrStartAborted) {
					t.Fatal("uncertain declared aborted", err)
				}
			}
			f.journal.mu.Lock()
			f.journal.failStage = ""
			f.journal.mu.Unlock()
			a, err := f.api.Start(f.ctx, f.session, key, in)
			if err != nil || a.ID != key {
				t.Fatal("same key recovery", err)
			}
			replay, err := f.api.Start(f.ctx, f.session, key, in)
			if err != nil || replay.ID != a.ID || !replay.DeadlineAt.Equal(a.DeadlineAt) {
				t.Fatal("completed response loss", err)
			}
			if _, err := f.api.Start(f.ctx, f.session, uuid.NewString(), in); !errors.Is(err, assessments.ErrLimit) || errors.Is(err, assessments.ErrStartAborted) {
				t.Fatal("active attempt mislabeled", err)
			}
		})
	}
}

func TestAssessmentStartAbortRejectsUnexpectedAttempt(t *testing.T) {
	for _, match := range []string{"id", "operation"} {
		t.Run(match, func(t *testing.T) {
			f := newAssessmentFixture(t)
			order, _ := f.paid(t)
			key, in := abortedAssessmentStart(t, f)
			id := key
			if match == "operation" {
				id = uuid.NewString()
			}
			_, err := f.owner.Exec(f.ctx, `INSERT INTO app.assessment_attempts(id,offer_id,request_hash,name,profile,started_at,deadline_at,account_id,access_order_id,access_operation_id) VALUES($1,$2,$3,$4,$5,clock_timestamp(),clock_timestamp()+interval '120 seconds',$6,$7,$8)`, id, in.OfferID, make([]byte, 32), in.Name, in.Profile, f.session.Account.ID, order.ID, key)
			if err != nil {
				t.Fatal("inconsistent projection fixture", err)
			}
			if _, err = f.api.Start(f.ctx, f.session, key, in); !errors.Is(err, checkout.ErrRecovery) || errors.Is(err, assessments.ErrStartAborted) {
				t.Fatal("existing attempt declared safely aborted", err)
			}
		})
	}
}
