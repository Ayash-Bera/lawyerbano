package db

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/offers"
	"github.com/jackc/pgx/v5"
)

func quoteOfferFixture(t *testing.T) (*defaultQuoteOffer, context.Context, *quoteFixtureTx, *offers.Snapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	now := time.Now().UTC().Truncate(time.Microsecond)
	g := &defaultQuoteOffer{payments: &PaymentStore{accounts: &IdentityStore{}}, callers: []string{quoteFixtureID(9)}}
	g.deadline, _ = ctx.Deadline()
	g.original = checkout.QuoteSnapshot{MerchantContext: "fixture-merchant", Quote: checkout.Quote{
		ID: quoteFixtureID(10), StudentID: quoteFixtureID(9), CourseID: offerCourse, BatchID: offerBatch,
		PriceVersionID: quoteFixtureID(11), PolicyVersionID: quoteFixtureID(12), CourseRevision: 1, BatchRevision: 2,
		IssuedAt: now, ExpiresAt: now.Add(15 * time.Minute), FirstClassAt: now.Add(time.Hour), SalesCloseAt: now.Add(30 * time.Minute),
		RefundTerms: "Original terms", TotalPaise: 100, TaxBreakdown: checkout.TaxBreakdown{Components: []checkout.TaxComponent{{Label: "fixture", AmountPaise: 10}}}}}
	snapshot := &offers.Snapshot{Binding: quoteOfferBinding(g.original), CoursePublished: true, BatchPublished: true,
		ObservedAt: now, ValidUntil: g.deadline, SalesOpenAt: now.Add(-time.Hour), SalesCloseAt: g.original.Quote.SalesCloseAt, FirstClassAt: g.original.Quote.FirstClassAt}
	_, _, m := publicOfferHistoryFixture()
	m.Owner.AccountID = quoteFixtureID(2)
	originals := publicOfferOriginals{changes: map[string]scheduleMutation{m.Work.OperationID: m}}
	tx := &quoteFixtureTx{t: t, grantors: []string{quoteFixtureID(1)}}
	g.planAt = func(ctx context.Context, tx pgx.Tx) (quoteOfferLockPlan, error) {
		return quoteOfferPlanAt(ctx, tx, originals, g.callers)
	}
	g.snapshotAt = func(ctx context.Context, got pgx.Tx) (offers.Snapshot, error) {
		if got != tx {
			t.Fatal("reader escaped original transaction")
		}
		return *snapshot, ctx.Err()
	}
	var err error
	g.plan, err = g.planAt(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	tx.events = nil
	return g, g.context(ctx), tx, snapshot
}

func TestDefaultQuoteRetainsOriginalTermsExpiryAndTransaction(t *testing.T) {
	g, ctx, tx, _ := quoteOfferFixture(t)
	candidate := g.original
	candidate.Quote.IssuedAt = candidate.Quote.IssuedAt.Add(time.Second)
	candidate.Quote.ExpiresAt = candidate.Quote.ExpiresAt.Add(time.Second)
	called := 0
	got, err := g.use(ctx, tx, candidate, func(gotCtx context.Context, gotTx pgx.Tx, snap checkout.QuoteSnapshot) error {
		called++
		if gotCtx != ctx || gotTx != tx || !sameRecoveryHistory(snap, g.original) {
			t.Fatal("original transaction or frozen contract replaced")
		}
		snap.Quote.TaxBreakdown.Components[0].Label = "callback mutation"
		return nil
	})
	if err != nil || called != 1 || !sameRecoveryHistory(got, g.original) || g.original.Quote.TaxBreakdown.Components[0].Label != "fixture" {
		t.Fatalf("frozen quote changed: %+v %v", got, err)
	}
}

func TestDefaultQuoteCurrentnessBeforeAndAfterCallback(t *testing.T) {
	for _, after := range []bool{false, true} {
		for _, change := range []string{"held", "unpublished", "binding", "expired", "cutoff", "plan", "proof refusal", "canceled context"} {
			t.Run(change+map[bool]string{false: "/before", true: "/after"}[after], func(t *testing.T) {
				g, parent, tx, snapshot := quoteOfferFixture(t)
				ctx, cancel := context.WithCancel(parent)
				defer cancel()
				alter := func() {
					switch change {
					case "held":
						snapshot.HasHeldClasses = true
					case "unpublished":
						snapshot.CoursePublished = false
					case "binding":
						snapshot.BatchRevision++
					case "expired":
						g.original.Quote.ExpiresAt = time.Now().Add(-time.Second)
					case "cutoff":
						snapshot.FirstClassAt = time.Now().Add(-time.Second)
					case "plan":
						tx.grantors = []string{quoteFixtureID(5)}
					case "proof refusal":
						g.snapshotAt = func(context.Context, pgx.Tx) (offers.Snapshot, error) {
							return offers.Snapshot{}, offers.ErrUnavailable
						}
					case "canceled context":
						cancel()
					}
				}
				if !after {
					alter()
				}
				called := 0
				_, err := g.use(ctx, tx, g.original, func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error {
					called++
					alter()
					return nil
				})
				wantCalls := 0
				if after {
					wantCalls = 1
				}
				if err == nil || called != wantCalls {
					t.Fatalf("refusal lost: calls=%d err=%v", called, err)
				}
			})
		}
	}
}

func TestDefaultQuoteNoOpOrdinaryContextAndSealedRefusal(t *testing.T) {
	g, ctx, tx, _ := quoteOfferFixture(t)
	if _, _, err := g.payments.lock(context.Background(), tx); err != nil ||
		!slices.Equal(tx.events, []string{"security", "recovery", "finance"}) {
		t.Fatal("ordinary financial lock path changed", tx.events, err)
	}
	for _, bad := range []context.Context{context.Background(), context.WithValue(ctx, defaultQuoteContextKey{}, struct{}{}), context.WithValue(ctx, defaultQuoteContextKey{}, (*defaultQuoteOffer)(nil))} {
		if _, err := g.use(bad, tx, g.original, func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error { t.Fatal("unsealed callback"); return nil }); !errors.Is(err, checkout.ErrUnavailable) {
			t.Fatal("unsealed use accepted", err)
		}
	}
	if err := lockDefaultQuoteOffer(ctx, tx, &PaymentStore{}); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("cross-store proof accepted", err)
	}
	for _, change := range []func(*checkout.QuoteSnapshot){
		func(s *checkout.QuoteSnapshot) { s.Quote.TotalPaise++ },
		func(s *checkout.QuoteSnapshot) { s.Quote.RefundTerms = "different" },
		func(s *checkout.QuoteSnapshot) { s.TaxApprovalRef = "different" },
		func(s *checkout.QuoteSnapshot) { s.Quote.BatchRevision++ },
	} {
		candidate := g.original
		change(&candidate)
		if _, err := g.use(ctx, tx, candidate, func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error { t.Fatal("changed terms used"); return nil }); !errors.Is(err, checkout.ErrUnavailable) {
			t.Fatal("changed original accepted", err)
		}
	}
	if _, err := NewDefaultQuoteRepository(nil, nil); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("missing graph accepted", err)
	}
}

func TestDefaultQuoteReachedCancellationKeepsOriginalDeadline(t *testing.T) {
	g, parent, tx, _ := quoteOfferFixture(t)
	ctx, cancel := context.WithTimeout(parent, 10*time.Millisecond)
	defer cancel()
	reached := false
	g.snapshotAt = func(ctx context.Context, got pgx.Tx) (offers.Snapshot, error) {
		reached = true
		if got != tx {
			t.Fatal("wrong transaction")
		}
		<-ctx.Done()
		return offers.Snapshot{}, ctx.Err()
	}
	_, err := g.use(ctx, tx, g.original, func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error {
		t.Fatal("issued after deadline")
		return nil
	})
	if !reached || !errors.Is(err, context.DeadlineExceeded) || parent.Err() != nil {
		t.Fatal("child cancellation or parent lifetime changed", reached, err, parent.Err())
	}
}
