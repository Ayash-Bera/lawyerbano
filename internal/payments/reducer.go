package payments

import (
	"fmt"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
)

func QuoteExpiry(issuedAt, salesCloseAt, firstClassAt time.Time) (time.Time, error) {
	if issuedAt.IsZero() || salesCloseAt.IsZero() || firstClassAt.IsZero() || !issuedAt.Before(salesCloseAt) || !issuedAt.Before(firstClassAt) {
		return time.Time{}, ErrInvalidQuote
	}
	expiry := issuedAt.Add(15 * time.Minute)
	if salesCloseAt.Before(expiry) {
		expiry = salesCloseAt
	}
	if firstClassAt.Before(expiry) {
		expiry = firstClassAt
	}
	return expiry.UTC(), nil
}

func EvaluateQuote(q Quote, offer OfferState, now time.Time) QuoteDecision {
	deny := func(reason ReviewReason) QuoteDecision { return QuoteDecision{Reasons: []ReviewReason{reason}} }
	if !validQuote(q) {
		return deny(InvalidQuote)
	}
	if now.IsZero() || now.Before(q.IssuedAt) || !now.Before(q.ExpiresAt) {
		return deny(QuoteExpired)
	}
	if !sameOffer(q, offer) {
		return deny(IdentityMismatch)
	}
	if !offer.CoursePublished || !offer.BatchPublished || offer.Canceled || offer.HasHeldClasses || offer.SalesOpenAt.IsZero() || now.Before(offer.SalesOpenAt) || !now.Before(offer.SalesCloseAt) || !now.Before(offer.StartsAt) || !offer.SalesOpenAt.Before(offer.SalesCloseAt) || offer.SalesCloseAt.After(offer.StartsAt) {
		return deny(OfferUnavailable)
	}
	if !offer.QuotedVersionsValid || offer.MateriallyChanged || offer.PriceVersionID != q.PriceVersionID || offer.PolicyVersionID != q.PolicyVersionID || offer.TaxProfileVersionID != q.TaxProfileVersionID || offer.CourseRevision != q.CourseRevision || offer.BatchRevision != q.BatchRevision || offer.Total != q.Total || !offer.SalesCloseAt.Equal(q.SalesCloseAt) || !offer.StartsAt.Equal(q.FirstClassAt) {
		return deny(OfferChanged)
	}
	return QuoteDecision{Eligible: true}
}

func validQuote(q Quote) bool {
	for _, id := range []string{q.LocalOrderID, q.QuoteID, q.StudentID, q.CourseID, q.BatchID, q.PriceVersionID, q.PolicyVersionID, q.TaxProfileVersionID, q.SnapshotHash, q.MerchantContext} {
		if strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
			return false
		}
	}
	expiry, err := QuoteExpiry(q.IssuedAt, q.SalesCloseAt, q.FirstClassAt)
	return err == nil && expiry.Equal(q.ExpiresAt) && q.CourseRevision > 0 && q.BatchRevision > 0 && validMoney(q.Total)
}

func validMoney(m Money) bool {
	return m.Currency == "INR" && m.AmountPaise >= 1 && m.AmountPaise <= 9000000000000000
}
func sameOffer(q Quote, o OfferState) bool {
	return q.CourseID == o.CourseID && q.BatchID == o.BatchID && q.MerchantContext == o.MerchantContext
}

func ReducePurchase(q Quote, prior PurchaseState, observation VerifiedObservation, decision DecisionContext) (Transition, error) {
	result := Transition{Financial: prior.Financial, Access: prior.Access}
	review := func(reason ReviewReason) (Transition, error) {
		result.ReviewReasons = append(result.ReviewReasons, reason)
		return result, nil
	}
	admissionReview := func(reason ReviewReason) (Transition, error) {
		result.Access.AdmissionHeld = true
		return review(reason)
	}
	if !validQuote(q) {
		return result, ErrInvalidQuote
	}
	if _, err := entitlements.AccessExpiresAt(decision.CommitTime); err != nil || decision.CommitTime.Before(q.IssuedAt) {
		return result, ErrInvalidEvidence
	}
	if observation.CaptureTiming.CapturedBy.After(decision.CommitTime) || observation.RefundsObservedAt.After(decision.CommitTime) {
		return result, ErrInvalidEvidence
	}
	if prior.Financial.Captured && (prior.Financial.CapturedPaymentID == "" || prior.Financial.CapturedTotal != q.Total || prior.Financial.PurchaseConfirmedAt.IsZero() || prior.Financial.PurchaseConfirmedAt.After(decision.CommitTime)) {
		return result, ErrInvalidEvidence
	}
	if prior.Financial.ProcessedRefundPaise < 0 || prior.Financial.ProcessedRefundPaise > q.Total.AmountPaise {
		return result, ErrInvalidEvidence
	}
	if !validAccessState(prior.Access) {
		return result, ErrInvalidEvidence
	}
	order, payment := observation.Order, observation.Payment
	if prior.Financial.ProviderOrderID == "" || prior.Financial.ProviderOrderID != order.ID || payment.ID == "" || payment.OrderID != order.ID || order.MerchantContext != q.MerchantContext || payment.MerchantContext != q.MerchantContext || !sameOffer(q, decision.Offer) {
		return review(IdentityMismatch)
	}
	if order.Total != q.Total || payment.Total != q.Total || order.PartialPayment {
		return review(AmountMismatch)
	}
	captured := payment.Captured && (payment.Status == "captured" || payment.Status == "refunded")
	if !captured {
		return review(NotCaptured)
	}
	if order.Status != "paid" || order.AmountPaidPaise < q.Total.AmountPaise || order.AmountDuePaise != 0 {
		return review(AmountMismatch)
	}
	if prior.Financial.Captured && prior.Financial.CapturedPaymentID != payment.ID {
		return review(DuplicatePurchase)
	}
	if !prior.Financial.Captured {
		result.Financial.Captured = true
		result.Financial.CapturedPaymentID = payment.ID
		result.Financial.CapturedTotal = payment.Total
		result.Financial.PurchaseConfirmedAt = decision.CommitTime.UTC()
		result.NewlyConfirmedCapture = true
	}
	if other := decision.ExistingStudentBatchPurchase; other != nil && (other.LocalOrderID != q.LocalOrderID || other.PaymentID != payment.ID) {
		return review(DuplicatePurchase)
	}
	refundTotal, complete := processedRefunds(observation, decision.CommitTime)
	if !complete || refundTotal < prior.Financial.ProcessedRefundPaise {
		return review(RefundsIncomplete)
	}
	result.Financial.ProcessedRefundPaise = refundTotal
	if refundTotal == q.Total.AmountPaise || (refundTotal > 0 && prior.Access.RefundAccess == RefundRevoke) {
		result.Access.EnrollmentState = entitlements.Revoked
		return review(Revoked)
	}
	if prior.Access.EnrollmentState == entitlements.Revoked || prior.Access.EnrollmentState == entitlements.Expired {
		return review(Revoked)
	}
	if prior.Access.AuditedSuspension || prior.Access.DisputeSuspended || prior.Access.EnrollmentState == entitlements.Suspended {
		return review(Suspended)
	}
	if prior.Access.AdmissionHeld {
		return review(AdmissionHeld)
	}
	if refundTotal > 0 && prior.Access.RefundAccess != RefundRetain {
		return review(RefundAccessUnreviewed)
	}
	// Existing access is governed by the canonical resolver, not current sales state.
	if prior.Access.EnrollmentState == entitlements.Active {
		return result, nil
	}
	if !decision.Offer.CoursePublished || !decision.Offer.BatchPublished || decision.Offer.Canceled {
		return admissionReview(OfferUnavailable)
	}
	if !decision.Offer.QuotedVersionsValid || decision.Offer.MateriallyChanged {
		return admissionReview(OfferChanged)
	}
	timing := observation.CaptureTiming
	if timing.Kind != ServerObserved || timing.Reference == "" || timing.CapturedBy.IsZero() || timing.CapturedBy.Before(q.IssuedAt) {
		return admissionReview(CaptureTimingUnproven)
	}
	if !timing.CapturedBy.Before(q.ExpiresAt) {
		return admissionReview(CaptureAfterCutoff)
	}
	expiry, err := entitlements.AccessExpiresAt(result.Financial.PurchaseConfirmedAt)
	if err != nil {
		return result, fmt.Errorf("purchase access term: %w", ErrInvalidEvidence)
	}
	if !decision.CommitTime.Before(expiry) {
		result.Access.EnrollmentState = entitlements.Expired
		return review(Revoked)
	}
	result.Access.EnrollmentState = entitlements.Active
	result.FulfillmentRequested = true
	return result, nil
}

func validAccessState(a AccessState) bool {
	switch a.EnrollmentState {
	case entitlements.PendingAdmission, entitlements.Active, entitlements.Suspended, entitlements.Revoked, entitlements.Expired:
	default:
		return false
	}
	switch a.RefundAccess {
	case RefundUnreviewed, RefundRetain, RefundRevoke:
		return true
	default:
		return false
	}
}

func processedRefunds(o VerifiedObservation, now time.Time) (int64, bool) {
	if !o.RefundsComplete || o.RefundsObservedAt.IsZero() || o.RefundsObservedAt.After(now) || o.Payment.AmountRefundedPaise < 0 || o.Payment.AmountRefundedPaise > o.Payment.Total.AmountPaise {
		return 0, false
	}
	seen := make(map[string]bool, len(o.Refunds))
	var sum int64
	for _, r := range o.Refunds {
		if r.ID == "" || seen[r.ID] || r.PaymentID != o.Payment.ID || !validMoney(r.Total) || r.Total.Currency != o.Payment.Total.Currency {
			return 0, false
		}
		seen[r.ID] = true
		switch r.Status {
		case "processed":
			if r.Total.AmountPaise > o.Payment.Total.AmountPaise-sum {
				return 0, false
			}
			sum += r.Total.AmountPaise
		case "pending", "failed":
		default:
			return 0, false
		}
	}
	return sum, sum == o.ProcessedRefundPaise && sum == o.Payment.AmountRefundedPaise
}
