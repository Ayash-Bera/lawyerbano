package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
)

func TestAssessmentLegacyFundingIsolation(t *testing.T) {
	for _, mismatch := range []string{"account", "item", "version"} {
		t.Run(mismatch, func(t *testing.T) {
			f := newAssessmentFixture(t)
			target := f.offers[0]
			for i := 0; i < 2; i++ {
				if _, e := db.SeedLegacyBoundAssessmentForTest(f.ctx, f.api, f.session, target.ID); e != nil {
					t.Fatal(e)
				}
			}
			funding := f
			fundedOffer := target
			remaining := target.MaxAttempts
			switch mismatch {
			case "account":
				funding.session = f.actor(t, "student")
			case "item":
				fundedOffer = f.offers[1]
			case "version":
				fundedOffer = legacyFundingVersion(t, f, target)
				remaining-- // The funded newer-version attempt consumes this subject's allowance.
			}
			fundedChoice := legacyFundingChoice(t, f, fundedOffer)
			_, order, e := db.SeedLegacyAssessmentForTest(f.ctx, f.api, funding.session, fundedOffer.ID, fundedChoice.ID)
			if e != nil {
				t.Fatal(e)
			}
			funding.capture(t, order)
			if a, e := f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: target.ID, Name: "Unfunded legacy learner"}); !errors.Is(e, assessments.ErrAccess) || len(a.Questions) != 0 {
				t.Fatal("unrelated funding granted questions", a, e)
			}
			choice := legacyFundingChoice(t, f, target)
			order, e = f.api.Prepare(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true})
			if e != nil {
				t.Fatal("unrelated funding consumed legacy allowance", e)
			}
			f.capture(t, order)
			assertLegacyFundingAllowance(t, f, target, remaining)
		})
	}
}

func TestAssessmentLegacyFundingCountsAttemptOnce(t *testing.T) {
	f := newAssessmentFixture(t)
	id, first, e := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID)
	if e != nil {
		t.Fatal(e)
	}
	f.capture(t, first)
	_, second, e := db.SeedLegacyAssessmentOrderForTest(f.ctx, f.api, f.session, id, f.choice.ID)
	if e != nil {
		t.Fatal(e)
	}
	_, observation := f.capture(t, second)
	for i := 0; i < 2; i++ {
		if e := f.api.Observe(f.ctx, second.ID, observation); e != nil {
			t.Fatal("duplicate paid observation", e)
		}
	}
	assertLegacyFundingAllowance(t, f, f.offers[0], f.offers[0].MaxAttempts-1)
}

func TestAssessmentLegacyFundingRequiresHistoricalReceipts(t *testing.T) {
	for _, failure := range []string{"missing", "changed"} {
		t.Run(failure, func(t *testing.T) {
			f := newAssessmentFixture(t)
			_, order, e := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID)
			if e != nil {
				t.Fatal(e)
			}
			f.capture(t, order)
			for i := 1; i < f.offers[0].MaxAttempts; i++ {
				if _, e := db.SeedLegacyBoundAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID); e != nil {
					t.Fatal(e)
				}
			}
			if e := f.api.Revoke(f.ctx, f.staff, order.ID, uuid.NewString(), assessments.Revocation{Reason: "Nonproduction historical funding proof"}); e != nil {
				t.Fatal(e)
			}
			choice := legacyFundingChoice(t, f, legacyFundingVersion(t, f, f.offers[0]))
			var operation string
			if e := f.owner.QueryRow(f.ctx, "SELECT id::text FROM app.financial_operations WHERE order_id=$1 AND kind='assessment_observe'", order.ID).Scan(&operation); e != nil {
				t.Fatal(e)
			}
			f.journal.mu.Lock()
			receipt := f.journal.records[operation+"applied"]
			if failure == "missing" {
				delete(f.journal.records, operation+"applied")
			} else {
				f.journal.records[operation+"applied"] = "nonproduction altered historical receipt"
			}
			f.journal.mu.Unlock()
			if receipt == "" {
				t.Fatal("paid observation fixture missing receipt")
			}
			provider := &assessmentProvider{}
			service := assessments.NewService(f.api, provider)
			in := assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true}
			if _, e := service.Create(f.ctx, f.session, uuid.NewString(), in); !errors.Is(e, checkout.ErrRecovery) || provider.calls != 0 {
				t.Fatal("unverified history granted fresh allowance", e, provider.calls)
			}
			var count int
			if e := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.assessment_orders WHERE account_id=$1", f.session.Account.ID).Scan(&count); e != nil || count != 1 {
				t.Fatal("unverified history created order", count, e)
			}
			f.journal.mu.Lock()
			f.journal.records[operation+"applied"] = receipt
			f.journal.mu.Unlock()
			if _, e := service.Create(f.ctx, f.session, uuid.NewString(), in); !errors.Is(e, assessments.ErrLimit) || provider.calls != 0 {
				t.Fatal("restored history lost consumed allowance", e, provider.calls)
			}
		})
	}
}

func legacyFundingVersion(t *testing.T, f assessmentFixture, offer assessments.Offer) assessments.Offer {
	t.Helper()
	offer.ID, offer.Version = uuid.NewString(), offer.Version+1
	if e := f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Offer: &offer}); e != nil {
		t.Fatal(e)
	}
	if e := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: offer.ID, Published: true, ApprovalRef: "nonproduction funding boundary"}); e != nil {
		t.Fatal(e)
	}
	return offer
}

func legacyFundingChoice(t *testing.T, f assessmentFixture, offer assessments.Offer) assessments.Choice {
	t.Helper()
	choice := assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION funding boundary", Kind: "single", Currency: "INR", TotalPaise: 300, Items: []assessments.Item{{OfferID: offer.ID, Title: offer.Title, AmountPaise: 300}}, Terms: "Disposable fixture", Nonproduction: true}
	if e := f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &choice}); e != nil {
		t.Fatal(e)
	}
	if e := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: choice.ID, Published: true, ApprovalRef: "nonproduction funding boundary"}); e != nil {
		t.Fatal(e)
	}
	return choice
}

func assertLegacyFundingAllowance(t *testing.T, f assessmentFixture, offer assessments.Offer, remaining int) {
	t.Helper()
	for i := 0; i < remaining; i++ {
		key := uuid.NewString()
		in := assessments.Start{OfferID: offer.ID, Name: "Funded allowance learner"}
		a, e := f.api.Start(f.ctx, f.session, key, in)
		if e != nil {
			t.Fatal("remaining funded attempt denied", i, e)
		}
		if replay, e := f.api.Start(f.ctx, f.session, key, in); e != nil || replay.ID != a.ID {
			t.Fatal("start replay consumed another attempt", replay, e)
		}
		if _, e := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: offer.ID, Name: "Beyond funded allowance"}); !errors.Is(e, assessments.ErrLimit) {
		t.Fatal("funded allowance not enforced", e)
	}
}
