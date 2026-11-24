package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) quoteSnapshot(ctx context.Context, tx pgx.Tx, session identity.Session, id string, in checkout.QuoteRequest) (checkout.QuoteSnapshot, error) {
	snap := checkout.QuoteSnapshot{MerchantContext: s.options.MerchantContext}
	q := &snap.Quote
	q.ID = id
	q.StudentID = session.Account.ID
	q.BatchID = in.BatchID
	var open time.Time
	var published, coursePublished, held bool
	var courseOp, batchOp *string
	err := tx.QueryRow(ctx, `SELECT c.id,c.title,c.revision,c.published,c.change_operation_id,b.title,b.revision,b.starts_at,b.sales_open_at,b.sales_close_at,b.published,b.has_held_classes,b.change_operation_id,b.ends_at FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE b.id=$1 FOR SHARE OF c,b`, in.BatchID).Scan(&q.CourseID, &q.CourseTitle, &q.CourseRevision, &coursePublished, &courseOp, &q.BatchTitle, &q.BatchRevision, &q.FirstClassAt, &open, &q.SalesCloseAt, &published, &held, &batchOp, &snap.LastClassAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, checkout.ErrNotFound
	}
	if err != nil {
		return snap, err
	}
	if err := s.student(ctx, tx, session, true); err != nil {
		return snap, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !published || !coursePublished || held || now.Before(open) || !now.Before(q.SalesCloseAt) || !now.Before(q.FirstClassAt) {
		return snap, checkout.ErrOfferChanged
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.public_batches WHERE id=$1)", in.BatchID).Scan(&exists); err != nil {
		return snap, err
	}
	if !exists {
		return snap, checkout.ErrOfferChanged
	}
	err = tx.QueryRow(ctx, `SELECT p.price_version_id,p.policy_version_id,p.price_paise,p.currency,p.tax_inclusive,p.refund_terms,p.schedule_disclosure FROM app.public_batches p WHERE p.id=$1`, in.BatchID).Scan(&q.PriceVersionID, &q.PolicyVersionID, &q.TotalPaise, &q.Currency, &q.TaxInclusive, &q.RefundTerms, &q.ScheduleDisclosure)
	if err != nil {
		return snap, checkout.ErrOfferChanged
	}
	if q.PriceVersionID != in.PriceVersionID || q.PolicyVersionID != in.PolicyVersionID {
		return snap, checkout.ErrOfferChanged
	}
	if q.TotalPaise < 100 || q.TotalPaise > s.options.MaximumPaise {
		return snap, checkout.ErrUnavailable
	}
	var total int64
	var components []byte
	err = tx.QueryRow(ctx, `SELECT id,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components FROM app.tax_profile_versions WHERE price_version_id=$1`, q.PriceVersionID).Scan(&q.TaxProfileVersionID, &snap.TaxApprovalRef, &snap.TaxApplicabilityRef, &total, &q.TaxBreakdown.BasePaise, &q.TaxBreakdown.TotalTaxPaise, &components)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, checkout.ErrUnavailable
	}
	if err != nil {
		return snap, err
	}
	if json.Unmarshal(components, &q.TaxBreakdown.Components) != nil || total != q.TotalPaise || !validTax(q.TaxBreakdown, total) {
		return snap, checkout.ErrUnavailable
	}
	q.IssuedAt = now
	q.ExpiresAt = now.Add(15 * time.Minute)
	if q.SalesCloseAt.Before(q.ExpiresAt) {
		q.ExpiresAt = q.SalesCloseAt
	}
	if q.FirstClassAt.Before(q.ExpiresAt) {
		q.ExpiresAt = q.FirstClassAt
	}
	q.Timezone = "Asia/Kolkata"
	q.AccessYears = catalog.CourseAccessYears
	q.ClassAttendancePercent = catalog.ClassAttendancePercent
	q.CertificateClassesPercent = catalog.CertificateClassesPercent
	return snap, nil
}
func validTax(t checkout.TaxBreakdown, total int64) bool {
	if total < 100 || total > 9000000000000000 || t.BasePaise < 0 || t.TotalTaxPaise < 0 || t.BasePaise > total || t.TotalTaxPaise != total-t.BasePaise || len(t.Components) > 10 || t.Components == nil {
		return false
	}
	var sum int64
	for _, c := range t.Components {
		if strings.TrimSpace(c.Label) == "" || utf8.RuneCountInString(c.Label) > 80 || strings.ContainsRune(c.Label, 0) || c.AmountPaise < 0 || c.AmountPaise > total-sum {
			return false
		}
		sum += c.AmountPaise
	}
	return sum == t.TotalTaxPaise
}
func (s *PaymentStore) CreateQuote(ctx context.Context, session identity.Session, id string, in checkout.QuoteRequest) (checkout.Quote, error) {
	return s.createQuote(ctx, session, id, in, nil)
}

func (s *PaymentStore) createQuote(ctx context.Context, session identity.Session, id string, in checkout.QuoteRequest, prepare func(context.Context, checkout.QuoteSnapshot) (*defaultQuoteOffer, error)) (checkout.Quote, error) {
	if !canonicalID(id) || !canonicalID(in.BatchID) || !canonicalID(in.PriceVersionID) || !canonicalID(in.PolicyVersionID) {
		return checkout.Quote{}, checkout.ErrValidation
	}
	if s.options.MerchantContext == "" || s.options.MaximumPaise < 100 {
		return checkout.Quote{}, checkout.ErrUnavailable
	}
	existing, err := s.Quote(ctx, session, id)
	if err == nil {
		if existing.BatchID != in.BatchID || existing.PriceVersionID != in.PriceVersionID || existing.PolicyVersionID != in.PolicyVersionID {
			return checkout.Quote{}, checkout.ErrConflict
		}
		return existing, nil
	}
	if !errors.Is(err, checkout.ErrNotFound) {
		return checkout.Quote{}, err
	}
	if prepare == nil {
		return checkout.Quote{}, checkout.ErrUnavailable
	}
	if err := s.CheckHistory(ctx); err != nil {
		return checkout.Quote{}, err
	}
	original, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.QuoteSnapshot, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return checkout.QuoteSnapshot{}, err
		}
		return s.quoteSnapshot(ctx, tx, session, id, in)
	})
	if err != nil {
		return checkout.Quote{}, err
	}
	offer, err := prepare(ctx, original)
	if err != nil || offer == nil || offer.payments != s {
		return checkout.Quote{}, errors.Join(checkout.ErrUnavailable, err)
	}
	ctx = offer.context(ctx)
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := offer.current(ctx, tx); err != nil {
			return err
		}
		current, err := s.quoteSnapshot(ctx, tx, session, id, in)
		if err != nil {
			return err
		}
		_, err = offer.use(ctx, tx, current, func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error { return nil })
		return err
	}
	data, err := s.critical(ctx, id, "quote", session.Account.ID, "", in, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := offer.current(ctx, tx); err != nil {
			return nil, err
		}
		snap, err := s.quoteSnapshot(ctx, tx, session, id, in)
		if err != nil {
			return nil, err
		}
		return offer.use(ctx, tx, snap, func(ctx context.Context, tx pgx.Tx, snap checkout.QuoteSnapshot) error {
			body, err := json.Marshal(snap)
			if err != nil {
				return err
			}
			hash := sha256.Sum256(body)
			request, _ := json.Marshal(in)
			requestHash := sha256.Sum256(request)
			_, err = tx.Exec(ctx, `INSERT INTO app.payment_quotes(id,student_id,course_id,batch_id,price_version_id,policy_version_id,tax_profile_version_id,merchant_context,snapshot,snapshot_hash,request_hash,issued_at,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, id, session.Account.ID, snap.Quote.CourseID, in.BatchID, in.PriceVersionID, in.PolicyVersionID, snap.Quote.TaxProfileVersionID, snap.MerchantContext, body, hash[:], requestHash[:], snap.Quote.IssuedAt, snap.Quote.ExpiresAt)
			return err
		})
	})
	if err != nil {
		return checkout.Quote{}, err
	}
	var snap checkout.QuoteSnapshot
	if json.Unmarshal(data, &snap) != nil {
		return checkout.Quote{}, checkout.ErrRecovery
	}
	snap.Quote.ServerNow = time.Now().UTC()
	return snap.Quote, nil
}
func loadQuote(ctx context.Context, tx pgx.Tx, id string) (checkout.QuoteSnapshot, []byte, error) {
	var body, hash []byte
	var snap checkout.QuoteSnapshot
	var state string
	err := tx.QueryRow(ctx, "SELECT q.snapshot,q.snapshot_hash,o.state FROM app.payment_quotes q JOIN app.financial_operations o ON o.id=q.id WHERE q.id=$1", id).Scan(&body, &hash, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, nil, checkout.ErrNotFound
	}
	if err != nil {
		return snap, nil, err
	}
	if state != "confirmed" {
		return snap, nil, checkout.ErrPending
	}
	sum := sha256.Sum256(body)
	if !equalDigest(hash, sum[:]) || json.Unmarshal(body, &snap) != nil {
		return snap, nil, checkout.ErrRecovery
	}
	return snap, hash, nil
}
func equalDigest(a, b []byte) bool { return string(a) == string(b) }
func (s *PaymentStore) Quote(ctx context.Context, session identity.Session, id string) (checkout.Quote, error) {
	if !canonicalID(id) {
		return checkout.Quote{}, checkout.ErrValidation
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.Quote, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return checkout.Quote{}, err
		}
		if err := s.student(ctx, tx, session, false); err != nil {
			return checkout.Quote{}, err
		}
		snap, _, err := loadQuote(ctx, tx, id)
		if err != nil {
			return checkout.Quote{}, err
		}
		if snap.Quote.StudentID != session.Account.ID {
			return checkout.Quote{}, checkout.ErrNotFound
		}
		snap.Quote.ServerNow = time.Now().UTC()
		return snap.Quote, nil
	})
}
