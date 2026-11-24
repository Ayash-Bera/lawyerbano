package checkout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/offers"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

const MaxLateQuoteClasses = 100

var lateQuoteID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type LateQuoteClass struct {
	ID, State        string
	Revision         uint64
	StartsAt, EndsAt time.Time
	ActualStartedAt  time.Time
}

// Classes contains the complete batch inventory, including canceled and replaced rows.
type LateQuoteBatch struct {
	Binding                offers.Binding
	SnapshotID             string
	TotalClasses           int
	Classes                []LateQuoteClass
	ObservedAt, ValidUntil time.Time
}

type LateQuoteApproval struct {
	ID, OfferID, DisclosureID                         string
	Binding                                           offers.Binding
	TermsSHA256, DisclosureSHA256, BatchSHA256        string
	CoveredClassIDs                                   []string
	ApprovedAt, ValidUntil, SalesOpenAt, SalesCloseAt time.Time
}

type LateQuoteRequest struct {
	QuoteID, OfferID, ApprovalID, DisclosureID    string
	Binding                                       offers.Binding
	QuoteSHA256, ApprovalSHA256, DisclosureSHA256 string
}

type LateQuoteFacts struct {
	Quote    QuoteSnapshot
	Approval LateQuoteApproval
	Batch    LateQuoteBatch
}

// Guard must authenticate the original quote and superadmin approval, acquire the
// account/publication/schedule guards, and keep them through the callback. Recheck
// reloads current session, eligibility and all original resource heads after waits.
// Reader must use those same guards and the complete batch inventory, without I/O
// to a provider. A public offer projection alone cannot implement this contract.
type LateQuoteGuard func(context.Context, identity.Session, LateQuoteRequest,
	func(LateQuoteFacts, offers.Reader, func(context.Context) error) error) error

// This is a retained association, not dispatch, purchase or admission authority.
type LateQuoteBinding struct {
	Version                                                                 int
	QuoteID, StudentID, OfferID, ApprovalID, DisclosureID                   string
	Binding                                                                 offers.Binding
	QuoteSHA256, TermsSHA256, ApprovalSHA256, DisclosureSHA256, BatchSHA256 string
	BatchFirstClassAt, BatchSalesCloseAt                                    time.Time
	FirstHeldClassID                                                        string
	FirstHeldAt                                                             time.Time
	FirstCoveredClassID                                                     string
	FirstCoveredClassAt, ExpiresAt                                          time.Time
}

type LateQuoteService struct {
	Guard LateQuoteGuard
	Now   func() time.Time
}

func (s LateQuoteService) Bind(ctx context.Context, session identity.Session, request LateQuoteRequest) (LateQuoteBinding, error) {
	if err := ctx.Err(); err != nil {
		return LateQuoteBinding{}, err
	}
	if s.Guard == nil {
		return LateQuoteBinding{}, ErrUnavailable
	}
	if !request.valid() || !lateID(session.Account.ID) {
		return LateQuoteBinding{}, ErrValidation
	}
	clock := s.Now
	if clock == nil {
		clock = time.Now
	}
	var result LateQuoteBinding
	called := 0
	var validUntil time.Time
	err := s.Guard(ctx, session, request, func(f LateQuoteFacts, read offers.Reader, recheck func(context.Context) error) error {
		called++
		if called != 1 || read == nil || recheck == nil {
			return ErrUnavailable
		}
		if err := recheck(ctx); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		offer, err := read(ctx, request.Binding)
		if err != nil {
			return fmt.Errorf("read late quote offer: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := recheck(ctx); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		result, err = bindLateQuote(f, offer, request, session.Account.ID, clock())
		validUntil = f.Batch.ValidUntil
		for _, end := range []time.Time{offer.ValidUntil, f.Approval.ValidUntil, f.Quote.Quote.ExpiresAt} {
			if end.Before(validUntil) {
				validUntil = end
			}
		}
		return err
	})
	if err != nil {
		return LateQuoteBinding{}, err
	}
	if err := ctx.Err(); err != nil {
		return LateQuoteBinding{}, err
	}
	if called != 1 || result.Version != 1 {
		return LateQuoteBinding{}, ErrUnavailable
	}
	if !clock().Before(result.ExpiresAt) {
		return LateQuoteBinding{}, ErrQuoteExpired
	}
	if !clock().Before(validUntil) {
		return LateQuoteBinding{}, ErrOfferChanged
	}
	return result, nil
}

func (r LateQuoteRequest) valid() bool {
	for _, id := range []string{r.QuoteID, r.OfferID, r.ApprovalID, r.DisclosureID} {
		if !lateID(id) {
			return false
		}
	}
	return lateBinding(r.Binding) && lateHash(r.QuoteSHA256) && lateHash(r.ApprovalSHA256) && lateHash(r.DisclosureSHA256)
}

func LateQuoteSnapshotSHA256(q QuoteSnapshot) (string, error) { return lateDigest(q) }

// Only per-quote identity and issuance fields are omitted from reusable offer terms.
func LateQuoteTermsSHA256(q QuoteSnapshot) (string, error) {
	q.Quote.ID, q.Quote.StudentID = "", ""
	q.Quote.IssuedAt, q.Quote.ExpiresAt, q.Quote.ServerNow = time.Time{}, time.Time{}, time.Time{}
	return lateDigest(q)
}

func LateQuoteApprovalSHA256(a LateQuoteApproval) (string, error) { return lateDigest(a) }

func LateQuoteBatchSHA256(b LateQuoteBatch) (string, error) {
	if !lateBinding(b.Binding) || !lateID(b.SnapshotID) || len(b.Classes) == 0 || len(b.Classes) > MaxLateQuoteClasses || b.TotalClasses != len(b.Classes) {
		return "", ErrUnavailable
	}
	for i, c := range b.Classes {
		if !lateID(c.ID) || c.Revision == 0 || c.Revision > 1<<53-1 || (i > 0 && b.Classes[i-1].ID >= c.ID) ||
			c.StartsAt.IsZero() || !c.StartsAt.Before(c.EndsAt) {
			return "", ErrUnavailable
		}
		switch c.State {
		case "held":
			if c.ActualStartedAt.IsZero() {
				return "", ErrUnavailable
			}
		case "scheduled", "canceled", "replaced":
			if !c.ActualStartedAt.IsZero() {
				return "", ErrUnavailable
			}
		default:
			return "", ErrUnavailable
		}
	}
	b.ObservedAt, b.ValidUntil = time.Time{}, time.Time{}
	return lateDigest(b)
}

func bindLateQuote(f LateQuoteFacts, o offers.Snapshot, r LateQuoteRequest, student string, now time.Time) (LateQuoteBinding, error) {
	deny := func() (LateQuoteBinding, error) { return LateQuoteBinding{}, ErrOfferChanged }
	q, a, b := f.Quote.Quote, f.Approval, f.Batch
	if now.IsZero() || q.ID != r.QuoteID || q.StudentID != student || a.ID != r.ApprovalID || a.OfferID != r.OfferID || a.DisclosureID != r.DisclosureID ||
		a.DisclosureSHA256 != r.DisclosureSHA256 || a.Binding != r.Binding || b.Binding != r.Binding || o.Binding != r.Binding ||
		q.CourseID != r.Binding.CourseID || q.BatchID != r.Binding.BatchID || q.PriceVersionID != r.Binding.PriceVersionID || q.PolicyVersionID != r.Binding.PolicyVersionID ||
		q.CourseRevision != r.Binding.CourseRevision || q.BatchRevision != r.Binding.BatchRevision {
		return deny()
	}
	if !o.CoursePublished || !o.BatchPublished || o.Canceled || !o.HasHeldClasses || !lateCurrent(o.ObservedAt, o.ValidUntil, now) ||
		!lateCurrent(b.ObservedAt, b.ValidUntil, now) || !o.ObservedAt.Equal(b.ObservedAt) || !o.ValidUntil.Equal(b.ValidUntil) ||
		o.FirstClassAt.IsZero() || o.SalesOpenAt.IsZero() || !o.SalesOpenAt.Before(o.SalesCloseAt) || o.SalesCloseAt.After(o.FirstClassAt) {
		return deny()
	}
	batchHash, err := LateQuoteBatchSHA256(b)
	if err != nil || batchHash != a.BatchSHA256 {
		return deny()
	}
	quoteHash, err := LateQuoteSnapshotSHA256(f.Quote)
	if err != nil || quoteHash != r.QuoteSHA256 {
		return deny()
	}
	termsHash, err := LateQuoteTermsSHA256(f.Quote)
	if err != nil || termsHash != a.TermsSHA256 {
		return deny()
	}
	approvalHash, err := LateQuoteApprovalSHA256(a)
	if err != nil || approvalHash != r.ApprovalSHA256 {
		return deny()
	}
	if !validLateTerms(f.Quote) || !q.ServerNow.IsZero() || a.ApprovedAt.IsZero() || q.IssuedAt.Before(a.ApprovedAt) ||
		a.ApprovedAt.After(now) || !now.Before(a.ValidUntil) || a.SalesOpenAt.IsZero() || a.SalesOpenAt.Before(a.ApprovedAt) ||
		q.IssuedAt.Before(a.SalesOpenAt) || !a.SalesOpenAt.Before(a.SalesCloseAt) || !q.SalesCloseAt.Equal(a.SalesCloseAt) {
		return deny()
	}
	expires, err := payments.QuoteExpiry(q.IssuedAt, q.SalesCloseAt, q.FirstClassAt)
	if err != nil || !expires.Equal(q.ExpiresAt) {
		return deny()
	}
	if now.Before(q.IssuedAt) || !now.Before(q.ExpiresAt) {
		return LateQuoteBinding{}, ErrQuoteExpired
	}
	if q.ExpiresAt.After(a.ValidUntil) {
		return deny()
	}
	classes := make(map[string]LateQuoteClass, len(b.Classes))
	var first, firstHeld LateQuoteClass
	for _, c := range b.Classes {
		classes[c.ID] = c
		if c.State == "scheduled" && !now.Before(c.StartsAt) {
			return deny()
		}
		if first.ID == "" || c.StartsAt.Before(first.StartsAt) {
			first = c
		}
		if c.State == "held" {
			if c.ActualStartedAt.After(a.ApprovedAt) || c.ActualStartedAt.After(b.ObservedAt) {
				return deny()
			}
			if firstHeld.ID == "" || c.ActualStartedAt.Before(firstHeld.ActualStartedAt) {
				firstHeld = c
			}
		}
	}
	if !first.StartsAt.Equal(o.FirstClassAt) || firstHeld.ID == "" || len(a.CoveredClassIDs) == 0 || len(a.CoveredClassIDs) > MaxLateQuoteClasses {
		return deny()
	}
	var covered LateQuoteClass
	for i, id := range a.CoveredClassIDs {
		c, ok := classes[id]
		if !ok || c.State != "scheduled" || !now.Before(c.StartsAt) || (i > 0 && a.CoveredClassIDs[i-1] >= id) {
			return deny()
		}
		if covered.ID == "" || c.StartsAt.Before(covered.StartsAt) {
			covered = c
		}
	}
	if !q.FirstClassAt.Equal(covered.StartsAt) || a.SalesCloseAt.After(covered.StartsAt) {
		return deny()
	}
	return LateQuoteBinding{Version: 1, QuoteID: q.ID, StudentID: q.StudentID, OfferID: a.OfferID, ApprovalID: a.ID, DisclosureID: a.DisclosureID,
		Binding: r.Binding, QuoteSHA256: quoteHash, TermsSHA256: termsHash, ApprovalSHA256: approvalHash, DisclosureSHA256: a.DisclosureSHA256,
		BatchSHA256: batchHash, BatchFirstClassAt: o.FirstClassAt, BatchSalesCloseAt: o.SalesCloseAt, FirstHeldClassID: firstHeld.ID, FirstHeldAt: firstHeld.ActualStartedAt,
		FirstCoveredClassID: covered.ID, FirstCoveredClassAt: covered.StartsAt, ExpiresAt: q.ExpiresAt}, nil
}

func lateID(id string) bool {
	return lateQuoteID.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}
func lateHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == s
}
func lateBinding(b offers.Binding) bool {
	return lateID(b.CourseID) && lateID(b.BatchID) && lateID(b.PriceVersionID) && lateID(b.PolicyVersionID) && b.CourseRevision > 0 && b.CourseRevision <= 1<<53-1 && b.BatchRevision > 0 && b.BatchRevision <= 1<<53-1
}
func lateCurrent(observed, until, now time.Time) bool {
	return !observed.IsZero() && !now.Before(observed) && now.Before(until)
}
func lateDigest(v any) (string, error) {
	body, err := json.Marshal(v)
	if err != nil || len(body) > 32<<10 {
		return "", ErrValidation
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
func validLateTerms(s QuoteSnapshot) bool {
	q, tax := s.Quote, s.Quote.TaxBreakdown
	if !lateID(q.TaxProfileVersionID) || q.Currency != "INR" || q.TotalPaise < 100 || q.TotalPaise > 9000000000000000 ||
		q.AccessYears != catalog.CourseAccessYears || q.ClassAttendancePercent != catalog.ClassAttendancePercent || q.CertificateClassesPercent != catalog.CertificateClassesPercent ||
		q.Timezone != "Asia/Kolkata" || strings.TrimSpace(q.RefundTerms) == "" || strings.TrimSpace(q.ScheduleDisclosure) == "" ||
		strings.TrimSpace(s.MerchantContext) == "" || strings.TrimSpace(s.TaxApprovalRef) == "" || strings.TrimSpace(s.TaxApplicabilityRef) == "" ||
		tax.BasePaise < 0 || tax.BasePaise > q.TotalPaise || tax.TotalTaxPaise != q.TotalPaise-tax.BasePaise || tax.Components == nil || len(tax.Components) > 10 {
		return false
	}
	var sum int64
	for _, c := range tax.Components {
		if strings.TrimSpace(c.Label) == "" || c.AmountPaise < 0 || c.AmountPaise > q.TotalPaise-sum {
			return false
		}
		sum += c.AmountPaise
	}
	return sum == tax.TotalTaxPaise
}
