package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/offers"
	"github.com/jackc/pgx/v5"
)

type defaultQuoteRepository struct {
	*PaymentStore
	live *LiveStore
}

// Composition remains opt-in; a matching store graph alone is not runtime acceptance.
func NewDefaultQuoteRepository(payments *PaymentStore, live *LiveStore) (checkout.Repository, error) {
	if payments == nil || live == nil || payments.pool == nil || payments.accounts == nil ||
		payments.journal == nil || payments.accounts.journal == nil || live.journal == nil ||
		payments.accounts.pool != payments.pool || live.pool != payments.pool ||
		live.accounts != payments.accounts || live.payments != payments {
		return nil, checkout.ErrUnavailable
	}
	return &defaultQuoteRepository{PaymentStore: payments, live: live}, nil
}

func (s *defaultQuoteRepository) CreateQuote(parent context.Context, session identity.Session, id string, in checkout.QuoteRequest) (checkout.Quote, error) {
	if parent == nil || s == nil || s.PaymentStore == nil || s.live == nil {
		return checkout.Quote{}, checkout.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	return s.PaymentStore.createQuote(ctx, session, id, in, func(ctx context.Context, snap checkout.QuoteSnapshot) (*defaultQuoteOffer, error) {
		return s.prepareOffer(ctx, session, snap)
	})
}

type defaultQuoteContextKey struct{}
type defaultQuoteOffer struct {
	payments   *PaymentStore
	deadline   time.Time
	original   checkout.QuoteSnapshot
	callers    []string
	plan       quoteOfferLockPlan
	planAt     func(context.Context, pgx.Tx) (quoteOfferLockPlan, error)
	snapshotAt func(context.Context, pgx.Tx) (offers.Snapshot, error)
}

func quoteOfferBinding(s checkout.QuoteSnapshot) offers.Binding {
	q := s.Quote
	return offers.Binding{CourseID: q.CourseID, BatchID: q.BatchID, PriceVersionID: q.PriceVersionID,
		PolicyVersionID: q.PolicyVersionID, CourseRevision: q.CourseRevision, BatchRevision: q.BatchRevision}
}

func (s *defaultQuoteRepository) prepareOffer(ctx context.Context, session identity.Session, snap checkout.QuoteSnapshot) (*defaultQuoteOffer, error) {
	p, err := s.live.proof(ctx, "", "")
	if err != nil {
		return nil, errors.Join(checkout.ErrUnavailable, err)
	}
	binding := quoteOfferBinding(snap)
	originals, err := publicOfferHistory(p.History, binding)
	if err != nil {
		return nil, errors.Join(checkout.ErrUnavailable, err)
	}
	callers := []string{session.Account.ID}
	if inherited, ok := ctx.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan); ok {
		callers = append(callers, inherited.ids...)
	}
	callers, err = quoteOfferIDs(callers)
	if err != nil {
		return nil, err
	}
	g := &defaultQuoteOffer{payments: s.PaymentStore, original: snap, callers: callers}
	g.deadline, _ = ctx.Deadline()
	g.planAt = func(ctx context.Context, tx pgx.Tx) (quoteOfferLockPlan, error) {
		return quoteOfferPlanAt(ctx, tx, originals, callers)
	}
	g.snapshotAt = func(ctx context.Context, tx pgx.Tx) (offers.Snapshot, error) {
		return s.live.publicOfferAt(ctx, tx, p, binding)
	}
	g.plan, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (quoteOfferLockPlan, error) {
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return quoteOfferLockPlan{}, err
		}
		return g.planAt(ctx, tx)
	})
	if err != nil {
		return nil, errors.Join(checkout.ErrUnavailable, err)
	}
	return g, nil
}

func (g *defaultQuoteOffer) context(ctx context.Context) context.Context {
	// Keep the base carrier unexpanded so later readers do not recurse through grantors.
	return context.WithValue(withLiveAuthorityAnchors(ctx, g.callers...), defaultQuoteContextKey{}, g)
}

func (g *defaultQuoteOffer) valid(ctx context.Context, tx pgx.Tx) error {
	if g == nil || tx == nil || g.payments == nil || g.planAt == nil || g.snapshotAt == nil ||
		ctx.Value(defaultQuoteContextKey{}) != g || g.deadline.IsZero() {
		return checkout.ErrUnavailable
	}
	deadline, ok := ctx.Deadline()
	if !ok || deadline.After(g.deadline) || !time.Now().Before(g.deadline) {
		return checkout.ErrUnavailable
	}
	return ctx.Err()
}

func (g *defaultQuoteOffer) checkPlan(ctx context.Context, tx pgx.Tx) error {
	if err := g.valid(ctx, tx); err != nil {
		return err
	}
	current, err := g.planAt(ctx, tx)
	if err != nil || !g.plan.equal(current) {
		return errors.Join(checkout.ErrUnavailable, err)
	}
	return ctx.Err()
}

// PaymentStore.lock has acquired security_guard, but no common or resource lock yet.
func lockDefaultQuoteOffer(ctx context.Context, tx pgx.Tx, payments *PaymentStore) error {
	value := ctx.Value(defaultQuoteContextKey{})
	if value == nil {
		return nil
	}
	g, ok := value.(*defaultQuoteOffer)
	if !ok || g == nil || g.payments != payments {
		return checkout.ErrUnavailable
	}
	if err := g.checkPlan(ctx, tx); err != nil {
		return err
	}
	ids, err := g.plan.anchors()
	if err != nil {
		return err
	}
	if err := lockAnchors(ctx, tx, false, ids...); err != nil {
		return err
	}
	return g.checkPlan(ctx, tx)
}

func sameQuoteOfferTerms(a, b checkout.QuoteSnapshot) bool {
	a.Quote.IssuedAt, a.Quote.ExpiresAt, a.Quote.ServerNow = time.Time{}, time.Time{}, time.Time{}
	b.Quote.IssuedAt, b.Quote.ExpiresAt, b.Quote.ServerNow = time.Time{}, time.Time{}, time.Time{}
	return sameRecoveryHistory(a, b)
}

func (g *defaultQuoteOffer) current(ctx context.Context, tx pgx.Tx) error {
	if err := g.checkPlan(ctx, tx); err != nil {
		return err
	}
	snapshot, err := g.snapshotAt(ctx, tx)
	if err != nil {
		return errors.Join(checkout.ErrUnavailable, err)
	}
	now := time.Now().UTC()
	if ctx.Err() != nil || !now.Before(g.deadline) || !now.Before(g.original.Quote.ExpiresAt) ||
		!snapshot.FirstClassAt.Equal(g.original.Quote.FirstClassAt) ||
		!snapshot.SalesCloseAt.Equal(g.original.Quote.SalesCloseAt) ||
		!offers.Evaluate(snapshot, quoteOfferBinding(g.original), now).CanRequestQuote {
		return errors.Join(checkout.ErrUnavailable, ctx.Err())
	}
	return g.checkPlan(ctx, tx)
}

func (g *defaultQuoteOffer) use(ctx context.Context, tx pgx.Tx, candidate checkout.QuoteSnapshot, fn func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error) (checkout.QuoteSnapshot, error) {
	if err := g.valid(ctx, tx); err != nil {
		return checkout.QuoteSnapshot{}, err
	}
	if fn == nil || !sameQuoteOfferTerms(candidate, g.original) {
		return checkout.QuoteSnapshot{}, checkout.ErrUnavailable
	}
	if err := g.current(ctx, tx); err != nil {
		return checkout.QuoteSnapshot{}, err
	}
	// Detach callback-owned slices from the retained original contract.
	body, err := json.Marshal(g.original)
	if err != nil {
		return checkout.QuoteSnapshot{}, err
	}
	var frozen checkout.QuoteSnapshot
	if err := json.Unmarshal(body, &frozen); err != nil {
		return checkout.QuoteSnapshot{}, err
	}
	if err := fn(ctx, tx, frozen); err != nil {
		return checkout.QuoteSnapshot{}, err
	}
	if err := g.current(ctx, tx); err != nil {
		return checkout.QuoteSnapshot{}, err
	}
	if err := json.Unmarshal(body, &frozen); err != nil {
		return checkout.QuoteSnapshot{}, err
	}
	return frozen, nil
}
