package checkout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/offers"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type lateFixture struct {
	facts         LateQuoteFacts
	offer         offers.Snapshot
	request       LateQuoteRequest
	session       identity.Session
	now           time.Time
	checks, reads int
	onRead        func()
	onCheck       func(int) error
	afterGuard    func()
}

func lateFixtureID(n int) string { return fmt.Sprintf("10000000-0000-4000-8000-%012d", n) }

func newLateFixture(t *testing.T) *lateFixture {
	t.Helper()
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	binding := offers.Binding{CourseID: lateFixtureID(1), BatchID: lateFixtureID(2), PriceVersionID: lateFixtureID(3), PolicyVersionID: lateFixtureID(4), CourseRevision: 2, BatchRevision: 5}
	f := &lateFixture{now: now, session: identity.Session{ID: lateFixtureID(10), Account: identity.Account{ID: lateFixtureID(11)}}}
	f.offer = offers.Snapshot{Binding: binding, CoursePublished: true, BatchPublished: true, HasHeldClasses: true,
		ObservedAt: now.Add(-time.Minute), ValidUntil: now.Add(time.Hour), SalesOpenAt: now.Add(-72 * time.Hour), SalesCloseAt: now.Add(-48 * time.Hour), FirstClassAt: now.Add(-24 * time.Hour)}
	f.facts.Batch = LateQuoteBatch{Binding: binding, SnapshotID: lateFixtureID(20), TotalClasses: 3, ObservedAt: f.offer.ObservedAt, ValidUntil: f.offer.ValidUntil,
		Classes: []LateQuoteClass{
			{ID: lateFixtureID(21), Revision: 2, State: "held", StartsAt: f.offer.FirstClassAt, EndsAt: now.Add(-23 * time.Hour), ActualStartedAt: now.Add(-24 * time.Hour)},
			{ID: lateFixtureID(22), Revision: 1, State: "scheduled", StartsAt: now.Add(2 * time.Hour), EndsAt: now.Add(3 * time.Hour)},
			{ID: lateFixtureID(23), Revision: 1, State: "scheduled", StartsAt: now.Add(26 * time.Hour), EndsAt: now.Add(27 * time.Hour)},
		}}
	f.facts.Quote = QuoteSnapshot{MerchantContext: "acc_fixture:test", TaxApprovalRef: "retained-tax-approval", TaxApplicabilityRef: "retained-tax-applicability",
		Quote: Quote{ID: lateFixtureID(30), StudentID: f.session.Account.ID, CourseID: binding.CourseID, BatchID: binding.BatchID,
			CourseTitle: "Fixture course", BatchTitle: "Fixture batch", PriceVersionID: binding.PriceVersionID, PolicyVersionID: binding.PolicyVersionID, TaxProfileVersionID: lateFixtureID(31),
			CourseRevision: binding.CourseRevision, BatchRevision: binding.BatchRevision, TotalPaise: 12000, Currency: "INR", TaxInclusive: true,
			TaxBreakdown: TaxBreakdown{BasePaise: 12000, Components: []TaxComponent{}}, RefundTerms: "Retained fixture policy", ScheduleDisclosure: "Retained future coverage disclosure",
			Timezone: "Asia/Kolkata", FirstClassAt: f.facts.Batch.Classes[1].StartsAt, SalesCloseAt: now.Add(time.Hour), IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(14 * time.Minute),
			AccessYears: 5, ClassAttendancePercent: 45, CertificateClassesPercent: 45}}
	f.facts.Approval = LateQuoteApproval{ID: lateFixtureID(40), OfferID: lateFixtureID(41), DisclosureID: lateFixtureID(42), Binding: binding,
		DisclosureSHA256: strings.Repeat("a", 64), CoveredClassIDs: []string{lateFixtureID(22), lateFixtureID(23)}, ApprovedAt: now.Add(-time.Hour),
		ValidUntil: now.Add(2 * time.Hour), SalesOpenAt: now.Add(-30 * time.Minute), SalesCloseAt: f.facts.Quote.Quote.SalesCloseAt}
	f.request = LateQuoteRequest{QuoteID: f.facts.Quote.Quote.ID, OfferID: f.facts.Approval.OfferID, ApprovalID: f.facts.Approval.ID, DisclosureID: f.facts.Approval.DisclosureID,
		Binding: binding, DisclosureSHA256: f.facts.Approval.DisclosureSHA256}
	f.rebind(t)
	return f
}

func (f *lateFixture) rebind(t *testing.T) {
	t.Helper()
	var err error
	f.facts.Approval.BatchSHA256, err = LateQuoteBatchSHA256(f.facts.Batch)
	if err != nil {
		t.Fatal(err)
	}
	f.facts.Approval.TermsSHA256, err = LateQuoteTermsSHA256(f.facts.Quote)
	if err != nil {
		t.Fatal(err)
	}
	f.request.ApprovalSHA256, err = LateQuoteApprovalSHA256(f.facts.Approval)
	if err != nil {
		t.Fatal(err)
	}
	f.request.QuoteSHA256, err = LateQuoteSnapshotSHA256(f.facts.Quote)
	if err != nil {
		t.Fatal(err)
	}
}

func (f *lateFixture) service() LateQuoteService {
	return LateQuoteService{Now: func() time.Time { return f.now }, Guard: func(ctx context.Context, session identity.Session, request LateQuoteRequest,
		use func(LateQuoteFacts, offers.Reader, func(context.Context) error) error) error {
		if session.ID != f.session.ID || request != f.request {
			return ErrConflict
		}
		err := use(f.facts, func(_ context.Context, binding offers.Binding) (offers.Snapshot, error) {
			f.reads++
			if binding != f.offer.Binding {
				return offers.Snapshot{}, ErrOfferChanged
			}
			if f.onRead != nil {
				f.onRead()
			}
			return f.offer, nil
		}, func(context.Context) error {
			f.checks++
			if f.onCheck != nil {
				return f.onCheck(f.checks)
			}
			return nil
		})
		if f.afterGuard != nil {
			f.afterGuard()
		}
		return err
	}}
}

func (f *lateFixture) positive(t *testing.T) LateQuoteBinding {
	t.Helper()
	before, _ := json.Marshal(f.facts)
	got, err := f.service().Bind(context.Background(), f.session, f.request)
	if err != nil || got.Version != 1 || got.QuoteSHA256 != f.request.QuoteSHA256 || got.FirstHeldClassID != lateFixtureID(21) ||
		!got.BatchFirstClassAt.Equal(f.offer.FirstClassAt) || !got.BatchSalesCloseAt.Equal(f.offer.SalesCloseAt) || got.FirstCoveredClassID != lateFixtureID(22) ||
		!got.FirstCoveredClassAt.Equal(f.facts.Quote.Quote.FirstClassAt) || !got.ExpiresAt.Equal(f.facts.Quote.Quote.ExpiresAt) {
		t.Fatalf("late binding: %+v, %v", got, err)
	}
	after, _ := json.Marshal(f.facts)
	if string(before) != string(after) {
		t.Fatal("source facts changed")
	}
	return got
}

func TestLateQuoteFrozenBindingReplayAndOrdinaryRefusal(t *testing.T) {
	f := newLateFixture(t)
	one, two := f.positive(t), f.positive(t)
	if one != two || f.checks != 4 || f.reads != 2 {
		t.Fatal("original replay or protected reads changed", f.checks, f.reads)
	}
	q := f.facts.Quote.Quote
	ordinary := payments.Quote{LocalOrderID: lateFixtureID(50), QuoteID: q.ID, StudentID: q.StudentID, CourseID: q.CourseID, BatchID: q.BatchID,
		PriceVersionID: q.PriceVersionID, PolicyVersionID: q.PolicyVersionID, TaxProfileVersionID: q.TaxProfileVersionID, SnapshotHash: one.QuoteSHA256,
		MerchantContext: f.facts.Quote.MerchantContext, Total: payments.Money{AmountPaise: q.TotalPaise, Currency: q.Currency}, CourseRevision: q.CourseRevision, BatchRevision: q.BatchRevision,
		IssuedAt: q.IssuedAt, ExpiresAt: q.ExpiresAt, SalesCloseAt: q.SalesCloseAt, FirstClassAt: q.FirstClassAt}
	o := payments.OfferState{CourseID: q.CourseID, BatchID: q.BatchID, MerchantContext: ordinary.MerchantContext, CoursePublished: true, BatchPublished: true,
		HasHeldClasses: true, SalesOpenAt: f.facts.Approval.SalesOpenAt, SalesCloseAt: q.SalesCloseAt, StartsAt: q.FirstClassAt, QuotedVersionsValid: true,
		PriceVersionID: q.PriceVersionID, PolicyVersionID: q.PolicyVersionID, TaxProfileVersionID: q.TaxProfileVersionID, CourseRevision: q.CourseRevision, BatchRevision: q.BatchRevision, Total: ordinary.Total}
	if d := payments.EvaluateQuote(ordinary, o, f.now); d.Eligible || !reflect.DeepEqual(d.Reasons, []payments.ReviewReason{payments.OfferUnavailable}) {
		t.Fatal(d)
	}
	if d := offers.Evaluate(f.offer, f.request.Binding, f.now); d.CanRequestQuote || d.State != offers.Closed {
		t.Fatal(d)
	}
	f.positive(t)
}

func TestLateQuoteRejectsChangedFrozenTermsAndIdentity(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*lateFixture)
	}{
		{"price", func(f *lateFixture) { f.facts.Quote.Quote.TotalPaise++ }},
		{"policy terms", func(f *lateFixture) { f.facts.Quote.Quote.RefundTerms += " changed" }},
		{"policy ID", func(f *lateFixture) { f.facts.Quote.Quote.PolicyVersionID = lateFixtureID(90) }},
		{"tax profile", func(f *lateFixture) { f.facts.Quote.Quote.TaxProfileVersionID = lateFixtureID(90) }},
		{"tax breakdown", func(f *lateFixture) { f.facts.Quote.Quote.TaxBreakdown.BasePaise-- }},
		{"tax evidence", func(f *lateFixture) { f.facts.Quote.TaxApprovalRef += " changed" }},
		{"merchant", func(f *lateFixture) { f.facts.Quote.MerchantContext += " changed" }},
		{"schedule terms", func(f *lateFixture) { f.facts.Quote.Quote.ScheduleDisclosure += " changed" }},
		{"student", func(f *lateFixture) { f.facts.Quote.Quote.StudentID = lateFixtureID(90) }},
		{"renewed clock", func(f *lateFixture) { f.facts.Quote.Quote.IssuedAt = f.now }},
		{"server display clock", func(f *lateFixture) { f.facts.Quote.Quote.ServerNow = f.now }},
		{"approval", func(f *lateFixture) { f.facts.Approval.ID = lateFixtureID(90) }},
		{"disclosure", func(f *lateFixture) { f.facts.Approval.DisclosureSHA256 = strings.Repeat("b", 64) }},
		{"offer revision", func(f *lateFixture) { f.offer.BatchRevision++ }},
		{"future coverage", func(f *lateFixture) { f.facts.Approval.CoveredClassIDs = []string{lateFixtureID(23)} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLateFixture(t)
			original := f.positive(t)
			tc.change(f)
			got, err := f.service().Bind(context.Background(), f.session, f.request)
			if err == nil || got != (LateQuoteBinding{}) {
				t.Fatal("changed original accepted", got, err)
			}
			if restored := newLateFixture(t).positive(t); restored != original {
				t.Fatal("restoration changed original")
			}
		})
	}
}

func TestLateQuoteRequiresCompleteCurrentBatchAndApprovedCoverage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*lateFixture)
		rebind bool
	}{
		{"missing inventory", func(f *lateFixture) { f.facts.Batch.Classes = nil }, false},
		{"filtered inventory", func(f *lateFixture) { f.facts.Batch.Classes = f.facts.Batch.Classes[1:] }, false},
		{"count mismatch", func(f *lateFixture) { f.facts.Batch.TotalClasses++ }, false},
		{"duplicate class", func(f *lateFixture) { f.facts.Batch.Classes[1] = f.facts.Batch.Classes[0] }, false},
		{"unknown lifecycle", func(f *lateFixture) { f.facts.Batch.Classes[1].State = "reconciliation_pending" }, false},
		{"unproved held flag", func(f *lateFixture) { f.offer.HasHeldClasses = false }, false},
		{"held without clock", func(f *lateFixture) { f.facts.Batch.Classes[0].ActualStartedAt = time.Time{} }, false},
		{"class revision", func(f *lateFixture) { f.facts.Batch.Classes[1].Revision++ }, false},
		{"first batch class", func(f *lateFixture) { f.offer.FirstClassAt = f.now }, false},
		{"new held after approval", func(f *lateFixture) {
			f.facts.Batch.Classes[1].State = "held"
			f.facts.Batch.Classes[1].ActualStartedAt = f.now.Add(-time.Second)
		}, true},
		{"covered canceled", func(f *lateFixture) { f.facts.Batch.Classes[1].State = "canceled" }, true},
		{"missing covered class", func(f *lateFixture) { f.facts.Approval.CoveredClassIDs = []string{lateFixtureID(90)} }, true},
		{"duplicate coverage", func(f *lateFixture) {
			f.facts.Approval.CoveredClassIDs = []string{lateFixtureID(22), lateFixtureID(22)}
		}, true},
		{"uncovered unknown elapsed class", func(f *lateFixture) { f.facts.Batch.Classes[2].StartsAt = f.now.Add(-time.Second) }, true},
		{"wrong first covered class", func(f *lateFixture) { f.facts.Approval.CoveredClassIDs = []string{lateFixtureID(23)} }, true},
		{"cut differs", func(f *lateFixture) { f.facts.Batch.ObservedAt = f.now }, true},
		{"course unpublished", func(f *lateFixture) { f.offer.CoursePublished = false }, false},
		{"batch canceled", func(f *lateFixture) { f.offer.Canceled = true }, false},
		{"absent tax evidence", func(f *lateFixture) { f.facts.Quote.TaxApplicabilityRef = "" }, true},
		{"wrong term years", func(f *lateFixture) { f.facts.Quote.Quote.AccessYears = 6 }, true},
		{"invalid tax sum", func(f *lateFixture) { f.facts.Quote.Quote.TaxBreakdown.TotalTaxPaise = 1 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLateFixture(t)
			f.positive(t)
			tc.change(f)
			if tc.rebind {
				f.rebind(t)
			}
			got, err := f.service().Bind(context.Background(), f.session, f.request)
			if err == nil || got != (LateQuoteBinding{}) {
				t.Fatal("invalid current facts accepted", got, err)
			}
			newLateFixture(t).positive(t)
		})
	}
}

func TestLateQuoteRechecksClockAndAuthorityAfterWaits(t *testing.T) {
	for _, where := range []string{"reader", "authority", "guard return"} {
		for _, end := range []string{"quote", "snapshot"} {
			t.Run(where+" "+end, func(t *testing.T) {
				f := newLateFixture(t)
				f.positive(t)
				cut := f.facts.Quote.Quote.ExpiresAt
				if end == "snapshot" {
					cut = f.now.Add(time.Minute)
					f.facts.Batch.ValidUntil = cut
					f.offer.ValidUntil = cut
				}
				advance := func() { f.now = cut }
				switch where {
				case "reader":
					f.onRead = advance
				case "authority":
					f.onCheck = func(n int) error {
						if n == 4 {
							advance()
						}
						return nil
					}
				case "guard return":
					f.afterGuard = advance
				}
				got, err := f.service().Bind(context.Background(), f.session, f.request)
				if err == nil || got != (LateQuoteBinding{}) {
					t.Fatal("expired after wait", got, err)
				}
				newLateFixture(t).positive(t)
			})
		}
	}
	for _, at := range []int{1, 2} {
		f := newLateFixture(t)
		f.onCheck = func(n int) error {
			if n == at {
				return identity.ErrForbidden
			}
			return nil
		}
		got, err := f.service().Bind(context.Background(), f.session, f.request)
		if !errors.Is(err, identity.ErrForbidden) || got != (LateQuoteBinding{}) {
			t.Fatal("authority loss", got, err)
		}
		newLateFixture(t).positive(t)
	}
	f := newLateFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onRead = cancel
	if got, err := f.service().Bind(ctx, f.session, f.request); !errors.Is(err, context.Canceled) || got != (LateQuoteBinding{}) {
		t.Fatal("cancellation", got, err)
	}
	newLateFixture(t).positive(t)
}

func TestLateQuoteMissingAdaptersAndExactCutoff(t *testing.T) {
	f := newLateFixture(t)
	if got, err := (LateQuoteService{}).Bind(context.Background(), f.session, f.request); !errors.Is(err, ErrUnavailable) || got != (LateQuoteBinding{}) {
		t.Fatal(got, err)
	}
	s := f.service()
	s.Guard = func(context.Context, identity.Session, LateQuoteRequest, func(LateQuoteFacts, offers.Reader, func(context.Context) error) error) error {
		return nil
	}
	if got, err := s.Bind(context.Background(), f.session, f.request); !errors.Is(err, ErrUnavailable) || got != (LateQuoteBinding{}) {
		t.Fatal(got, err)
	}
	s.Guard = func(ctx context.Context, _ identity.Session, _ LateQuoteRequest, use func(LateQuoteFacts, offers.Reader, func(context.Context) error) error) error {
		return use(f.facts, func(context.Context, offers.Binding) (offers.Snapshot, error) {
			return offers.Snapshot{}, offers.ErrUnavailable
		}, func(context.Context) error { return nil })
	}
	if got, err := s.Bind(context.Background(), f.session, f.request); !errors.Is(err, offers.ErrUnavailable) || got != (LateQuoteBinding{}) {
		t.Fatal(got, err)
	}
	for _, delta := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
		f := newLateFixture(t)
		f.now = f.facts.Quote.Quote.ExpiresAt.Add(delta)
		got, err := f.service().Bind(context.Background(), f.session, f.request)
		if delta < 0 {
			if err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, ErrQuoteExpired) || got != (LateQuoteBinding{}) {
			t.Fatal(got, err)
		}
	}
	newLateFixture(t).positive(t)
}
