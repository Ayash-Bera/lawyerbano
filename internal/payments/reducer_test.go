package payments

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
)

func purchaseFixture() (Quote, PurchaseState, VerifiedObservation, DecisionContext) {
	now := time.Date(2028, 2, 29, 10, 0, 0, 0, time.UTC)
	q := Quote{LocalOrderID: "local_1", QuoteID: "quote_1", StudentID: "student_1", CourseID: "course_1", BatchID: "batch_1", PriceVersionID: "price_1", PolicyVersionID: "policy_1", TaxProfileVersionID: "tax_1", SnapshotHash: "approved_snapshot", MerchantContext: "merchant:test", Total: Money{15000, "INR"}, CourseRevision: 2, BatchRevision: 3, IssuedAt: now, ExpiresAt: now.Add(15 * time.Minute), SalesCloseAt: now.Add(time.Hour), FirstClassAt: now.Add(2 * time.Hour)}
	s := PurchaseState{Financial: FinancialState{ProviderOrderID: "order_1"}, Access: AccessState{EnrollmentState: entitlements.PendingAdmission, RefundAccess: RefundUnreviewed}}
	o := VerifiedObservation{Order: ProviderOrder{ID: "order_1", Receipt: "original_receipt", Status: "paid", MerchantContext: q.MerchantContext, Total: q.Total, AmountPaidPaise: 15000}, Payment: ProviderPayment{ID: "pay_1", OrderID: "order_1", Status: "captured", Captured: true, MerchantContext: q.MerchantContext, Total: q.Total}, RefundsComplete: true, RefundsObservedAt: now.Add(time.Minute), CaptureTiming: CaptureEvidence{Kind: ServerObserved, CapturedBy: now.Add(time.Minute), Reference: "fetch_receipt_1"}}
	c := DecisionContext{CommitTime: now.Add(2 * time.Minute), Offer: OfferState{CourseID: q.CourseID, BatchID: q.BatchID, MerchantContext: q.MerchantContext, PriceVersionID: q.PriceVersionID, PolicyVersionID: q.PolicyVersionID, TaxProfileVersionID: q.TaxProfileVersionID, Total: q.Total, CourseRevision: 2, BatchRevision: 3, StartsAt: q.FirstClassAt, SalesOpenAt: now.Add(-time.Hour), SalesCloseAt: q.SalesCloseAt, CoursePublished: true, BatchPublished: true, QuotedVersionsValid: true}}
	return q, s, o, c
}

func TestQuoteExpiryUsesEarliestExclusiveCutoff(t *testing.T) {
	now := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		close, class time.Duration
		want         time.Duration
		invalid      bool
	}{
		{"fifteen minutes", time.Hour, 2 * time.Hour, 15 * time.Minute, false},
		{"sale cutoff", 10 * time.Minute, time.Hour, 10 * time.Minute, false},
		{"first class", time.Hour, 5 * time.Minute, 5 * time.Minute, false},
		{"equal cutoff", 0, time.Hour, 0, true},
		{"past class", time.Hour, -time.Nanosecond, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := QuoteExpiry(now, now.Add(tc.close), now.Add(tc.class))
			if tc.invalid {
				if !errors.Is(err, ErrInvalidQuote) {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err != nil || !got.Equal(now.Add(tc.want)) {
				t.Fatalf("expiry=%v err=%v", got, err)
			}
		})
	}
	if _, err := QuoteExpiry(time.Time{}, now, now); !errors.Is(err, ErrInvalidQuote) {
		t.Fatal("zero issue time accepted")
	}
}

func TestEvaluateQuoteRequiresCurrentOfferAndExclusiveTime(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Quote, *OfferState, *time.Time)
		want   ReviewReason
	}{
		{"positive", func(*Quote, *OfferState, *time.Time) {}, ""},
		{"before issue", func(q *Quote, _ *OfferState, n *time.Time) { *n = q.IssuedAt.Add(-time.Nanosecond) }, QuoteExpired},
		{"expiry equality", func(q *Quote, _ *OfferState, n *time.Time) { *n = q.ExpiresAt }, QuoteExpired},
		{"last nanosecond", func(q *Quote, _ *OfferState, n *time.Time) { *n = q.ExpiresAt.Add(-time.Nanosecond) }, ""},
		{"wrong ancestry", func(_ *Quote, o *OfferState, _ *time.Time) { o.CourseID = "other" }, IdentityMismatch},
		{"wrong merchant", func(_ *Quote, o *OfferState, _ *time.Time) { o.MerchantContext = "merchant:live" }, IdentityMismatch},
		{"new price", func(_ *Quote, o *OfferState, _ *time.Time) { o.PriceVersionID = "new" }, OfferChanged},
		{"new revision", func(_ *Quote, o *OfferState, _ *time.Time) { o.BatchRevision++ }, OfferChanged},
		{"closed course", func(_ *Quote, o *OfferState, _ *time.Time) { o.CoursePublished = false }, OfferUnavailable},
		{"held class", func(_ *Quote, o *OfferState, _ *time.Time) { o.HasHeldClasses = true }, OfferUnavailable},
		{"future sales", func(_ *Quote, o *OfferState, n *time.Time) { o.SalesOpenAt = n.Add(time.Minute) }, OfferUnavailable},
		{"invalid original version", func(_ *Quote, o *OfferState, _ *time.Time) { o.QuotedVersionsValid = false }, OfferChanged},
		{"missing tax snapshot", func(q *Quote, _ *OfferState, _ *time.Time) { q.TaxProfileVersionID = "" }, InvalidQuote},
		{"non INR", func(q *Quote, _ *OfferState, _ *time.Time) { q.Total.Currency = "USD" }, InvalidQuote},
		{"upper amount", func(q *Quote, o *OfferState, _ *time.Time) { q.Total.AmountPaise = 9000000000000000; o.Total = q.Total }, ""},
		{"above upper amount", func(q *Quote, _ *OfferState, _ *time.Time) { q.Total.AmountPaise = 9000000000000001 }, InvalidQuote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, _, _, c := purchaseFixture()
			n := c.CommitTime
			tc.mutate(&q, &c.Offer, &n)
			got := EvaluateQuote(q, c.Offer, n)
			if tc.want == "" {
				if !got.Eligible || len(got.Reasons) != 0 {
					t.Fatalf("decision=%+v", got)
				}
			} else if got.Eligible || !slices.Contains(got.Reasons, tc.want) {
				t.Fatalf("decision=%+v want=%s", got, tc.want)
			}
		})
	}
}

func TestReducePurchaseCaptureAndDuplicateTerm(t *testing.T) {
	q, s, o, c := purchaseFixture()
	got, err := ReducePurchase(q, s, o, c)
	if err != nil || !got.NewlyConfirmedCapture || !got.FulfillmentRequested || got.Access.EnrollmentState != entitlements.Active || got.Financial.CapturedPaymentID != "pay_1" || !got.Financial.PurchaseConfirmedAt.Equal(c.CommitTime) {
		t.Fatalf("transition=%+v err=%v", got, err)
	}
	expiry, err := entitlements.AccessExpiresAt(got.Financial.PurchaseConfirmedAt)
	if err != nil || expiry.Day() != 28 || expiry.Year() != 2033 {
		t.Fatalf("expiry=%v err=%v", expiry, err)
	}
	s = PurchaseState{Financial: got.Financial, Access: got.Access}
	c.CommitTime = c.CommitTime.Add(time.Hour)
	again, err := ReducePurchase(q, s, o, c)
	if err != nil || again.NewlyConfirmedCapture || again.FulfillmentRequested || again.Financial != s.Financial {
		t.Fatalf("duplicate=%+v err=%v", again, err)
	}
	o.Payment.Status = "failed"
	o.Payment.Captured = false
	o.CaptureTiming = CaptureEvidence{}
	late, err := ReducePurchase(q, s, o, c)
	if err != nil || late.Financial != s.Financial || late.Access != s.Access {
		t.Fatalf("late failure downgraded capture: %+v %v", late, err)
	}
}

func TestReducePurchaseAdmissionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mutate   func(*Quote, *PurchaseState, *VerifiedObservation, *DecisionContext)
		reason   ReviewReason
		captured bool
	}{
		{"authorized", func(_ *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.Payment.Status = "authorized"
			o.Payment.Captured = false
			o.Order.Status = "attempted"
		}, NotCaptured, false},
		{"wrong order", func(_ *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.Payment.OrderID = "order_other"
		}, IdentityMismatch, false},
		{"missing persisted order", func(_ *Quote, s *PurchaseState, _ *VerifiedObservation, _ *DecisionContext) {
			s.Financial.ProviderOrderID = ""
		}, IdentityMismatch, false},
		{"wrong merchant", func(_ *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.Payment.MerchantContext = "merchant:live"
		}, IdentityMismatch, false},
		{"wrong amount", func(_ *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.Payment.Total.AmountPaise--
		}, AmountMismatch, false},
		{"wrong currency", func(_ *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.Order.Total.Currency = "USD"
		}, AmountMismatch, false},
		{"unknown capture time", func(_ *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.CaptureTiming = CaptureEvidence{}
		}, CaptureTimingUnproven, true},
		{"created time is not capture", func(q *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.CaptureTiming = CaptureEvidence{}
			o.Payment.CreatedAt = q.IssuedAt
		}, CaptureTimingUnproven, true},
		{"cutoff equality", func(q *Quote, _ *PurchaseState, o *VerifiedObservation, c *DecisionContext) {
			o.CaptureTiming.CapturedBy = q.ExpiresAt
			c.CommitTime = q.ExpiresAt.Add(time.Hour)
		}, CaptureAfterCutoff, true},
		{"material schedule change", func(_ *Quote, _ *PurchaseState, _ *VerifiedObservation, c *DecisionContext) {
			c.Offer.MateriallyChanged = true
		}, OfferChanged, true},
		{"canceled", func(_ *Quote, _ *PurchaseState, _ *VerifiedObservation, c *DecisionContext) { c.Offer.Canceled = true }, OfferUnavailable, true},
		{"explicit hold", func(_ *Quote, s *PurchaseState, _ *VerifiedObservation, _ *DecisionContext) {
			s.Access.AdmissionHeld = true
		}, AdmissionHeld, true},
		{"audited suspension", func(_ *Quote, s *PurchaseState, _ *VerifiedObservation, _ *DecisionContext) {
			s.Access.AuditedSuspension = true
		}, Suspended, true},
		{"revoked", func(_ *Quote, s *PurchaseState, _ *VerifiedObservation, _ *DecisionContext) {
			s.Access.EnrollmentState = entitlements.Revoked
		}, Revoked, true},
		{"refund history unknown", func(_ *Quote, _ *PurchaseState, o *VerifiedObservation, _ *DecisionContext) {
			o.RefundsComplete = false
		}, RefundsIncomplete, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, s, o, c := purchaseFixture()
			tc.mutate(&q, &s, &o, &c)
			got, err := ReducePurchase(q, s, o, c)
			if err != nil || got.FulfillmentRequested || got.Financial.Captured != tc.captured || !slices.Contains(got.ReviewReasons, tc.reason) {
				t.Fatalf("transition=%+v err=%v want=%s", got, err, tc.reason)
			}
			if s.Access.EnrollmentState == entitlements.Revoked && got.Access.EnrollmentState != entitlements.Revoked {
				t.Fatal("revocation reopened")
			}
		})
	}
}

func TestReducePurchaseTimelyCaptureReconciledAfterCloseAndNewDefaults(t *testing.T) {
	q, s, o, c := purchaseFixture()
	c.CommitTime = q.FirstClassAt.Add(time.Hour)
	c.Offer.HasHeldClasses = true
	c.Offer.PriceVersionID = "new_price"
	c.Offer.PolicyVersionID = "new_policy"
	c.Offer.CourseRevision++
	c.Offer.BatchRevision++
	c.Offer.Total.AmountPaise++
	got, err := ReducePurchase(q, s, o, c)
	if err != nil || !got.FulfillmentRequested {
		t.Fatalf("original valid quote rejected: %+v %v", got, err)
	}
}

func TestReducePurchaseDuplicatePurchasePreservesWinner(t *testing.T) {
	for _, sameOrder := range []bool{false, true} {
		t.Run(map[bool]string{false: "other order", true: "same order"}[sameOrder], func(t *testing.T) {
			q, s, o, c := purchaseFixture()
			if sameOrder {
				s.Financial.Captured = true
				s.Financial.CapturedPaymentID = "pay_original"
				s.Financial.CapturedTotal = q.Total
				s.Financial.PurchaseConfirmedAt = q.IssuedAt
				s.Access.EnrollmentState = entitlements.Active
			} else {
				c.ExistingStudentBatchPurchase = &ExistingPurchase{LocalOrderID: "local_original", PaymentID: "pay_original", PurchaseConfirmedAt: q.IssuedAt}
			}
			got, err := ReducePurchase(q, s, o, c)
			if err != nil || got.FulfillmentRequested || !slices.Contains(got.ReviewReasons, DuplicatePurchase) {
				t.Fatalf("duplicate=%+v err=%v", got, err)
			}
			if sameOrder && got.Financial != s.Financial {
				t.Fatal("winning payment or timestamp changed")
			}
		})
	}
}

func TestReducePurchaseRefundEvidenceAndAccessDecisions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		amount   int64
		decision RefundAccessDecision
		mutate   func(*VerifiedObservation)
		want     entitlements.State
		reason   ReviewReason
	}{
		{"partial retain", 5000, RefundRetain, func(*VerifiedObservation) {}, entitlements.Active, ""},
		{"partial revoke", 5000, RefundRevoke, func(*VerifiedObservation) {}, entitlements.Revoked, Revoked},
		{"partial unreviewed", 5000, RefundUnreviewed, func(*VerifiedObservation) {}, entitlements.PendingAdmission, RefundAccessUnreviewed},
		{"full overrides retain", 15000, RefundRetain, func(*VerifiedObservation) {}, entitlements.Revoked, Revoked},
		{"duplicate refund ID", 5000, RefundRetain, func(o *VerifiedObservation) { o.Refunds = append(o.Refunds, o.Refunds[0]) }, entitlements.PendingAdmission, RefundsIncomplete},
		{"incomplete list", 5000, RefundRetain, func(o *VerifiedObservation) { o.RefundsComplete = false }, entitlements.PendingAdmission, RefundsIncomplete},
		{"mismatched sum", 5000, RefundRetain, func(o *VerifiedObservation) { o.ProcessedRefundPaise++ }, entitlements.PendingAdmission, RefundsIncomplete},
		{"wrong payment", 5000, RefundRetain, func(o *VerifiedObservation) { o.Refunds[0].PaymentID = "pay_other" }, entitlements.PendingAdmission, RefundsIncomplete},
		{"wrong currency", 5000, RefundRetain, func(o *VerifiedObservation) { o.Refunds[0].Total.Currency = "USD" }, entitlements.PendingAdmission, RefundsIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, s, o, c := purchaseFixture()
			s.Access.RefundAccess = tc.decision
			o.Payment.AmountRefundedPaise = tc.amount
			o.ProcessedRefundPaise = tc.amount
			o.Refunds = []ProviderRefund{{ID: "rfnd_1", PaymentID: o.Payment.ID, Status: "processed", Total: Money{tc.amount, "INR"}}}
			tc.mutate(&o)
			got, err := ReducePurchase(q, s, o, c)
			if err != nil || got.Access.EnrollmentState != tc.want || (tc.reason != "" && !slices.Contains(got.ReviewReasons, tc.reason)) {
				t.Fatalf("transition=%+v err=%v", got, err)
			}
			if tc.want != entitlements.Active && got.FulfillmentRequested {
				t.Fatal("held refund fulfilled")
			}
		})
	}
}

func TestReducePurchasePreservesExistingAccessAndRefundMonotonicity(t *testing.T) {
	q, s, o, c := purchaseFixture()
	s.Financial = FinancialState{ProviderOrderID: "order_1", CapturedPaymentID: "pay_1", Captured: true, CapturedTotal: q.Total, ProcessedRefundPaise: 5000, PurchaseConfirmedAt: q.IssuedAt}
	s.Access = AccessState{EnrollmentState: entitlements.Active, RefundAccess: RefundRetain}
	for _, state := range []entitlements.State{entitlements.Active, entitlements.Suspended, entitlements.Revoked, entitlements.Expired} {
		t.Run(string(state), func(t *testing.T) {
			s.Access.EnrollmentState = state
			o.RefundsComplete = false
			got, err := ReducePurchase(q, s, o, c)
			if err != nil || got.Access != s.Access || got.Financial != s.Financial || got.FulfillmentRequested {
				t.Fatalf("unknown refunds changed state: %+v %v", got, err)
			}
		})
	}
	o.RefundsComplete = true
	s.Access.EnrollmentState = entitlements.Revoked
	s.Financial.ProcessedRefundPaise = q.Total.AmountPaise
	got, err := ReducePurchase(q, s, o, c)
	if err != nil || got.Financial.ProcessedRefundPaise != q.Total.AmountPaise || got.Access.EnrollmentState != entitlements.Revoked {
		t.Fatalf("stale capture reopened refund: %+v %v", got, err)
	}
}

func TestReducePurchaseRejectsInvalidCommitAndFutureEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*VerifiedObservation, *DecisionContext)
	}{{"zero commit", func(_ *VerifiedObservation, c *DecisionContext) { c.CommitTime = time.Time{} }}, {"future capture proof", func(o *VerifiedObservation, c *DecisionContext) {
		o.CaptureTiming.CapturedBy = c.CommitTime.Add(time.Nanosecond)
	}}} {
		t.Run(tc.name, func(t *testing.T) {
			q, s, o, c := purchaseFixture()
			tc.mutate(&o, &c)
			_, err := ReducePurchase(q, s, o, c)
			if !errors.Is(err, ErrInvalidEvidence) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestReducePurchaseRefundRevokeWaitsForProcessedEvidence(t *testing.T) {
	for _, status := range []string{"none", "pending", "failed", "processed"} {
		t.Run(status, func(t *testing.T) {
			q, s, o, c := purchaseFixture()
			s.Financial = FinancialState{ProviderOrderID: "order_1", CapturedPaymentID: "pay_1", Captured: true, CapturedTotal: q.Total, PurchaseConfirmedAt: q.IssuedAt}
			s.Access = AccessState{EnrollmentState: entitlements.Active, RefundAccess: RefundRevoke}
			if status != "none" {
				o.Refunds = []ProviderRefund{{ID: "rfnd_1", PaymentID: "pay_1", Status: status, Total: Money{5000, "INR"}}}
			}
			want := entitlements.Active
			if status == "processed" {
				o.Payment.AmountRefundedPaise = 5000
				o.ProcessedRefundPaise = 5000
				want = entitlements.Revoked
			}
			got, err := ReducePurchase(q, s, o, c)
			if err != nil || got.Access.EnrollmentState != want || got.FulfillmentRequested {
				t.Fatalf("status=%s transition=%+v err=%v", status, got, err)
			}
		})
	}
}

func TestReducePurchaseAdmissionReviewPersistsUntilAuditedRelease(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Quote, *VerifiedObservation, *DecisionContext)
	}{
		{"unknown timing", func(_ *Quote, o *VerifiedObservation, _ *DecisionContext) { o.CaptureTiming = CaptureEvidence{} }},
		{"capture observed after cutoff", func(q *Quote, o *VerifiedObservation, c *DecisionContext) {
			o.CaptureTiming.CapturedBy = q.ExpiresAt
			c.CommitTime = q.ExpiresAt.Add(time.Minute)
		}},
		{"material offer change", func(_ *Quote, _ *VerifiedObservation, c *DecisionContext) { c.Offer.MateriallyChanged = true }},
		{"canceled batch", func(_ *Quote, _ *VerifiedObservation, c *DecisionContext) { c.Offer.Canceled = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, s, o, c := purchaseFixture()
			tc.mutate(&q, &o, &c)
			first, err := ReducePurchase(q, s, o, c)
			if err != nil || !first.Financial.Captured || !first.Access.AdmissionHeld || first.FulfillmentRequested {
				t.Fatalf("review did not persist hold: %+v %v", first, err)
			}
			s = PurchaseState{Financial: first.Financial, Access: first.Access}
			_, _, o, restored := purchaseFixture()
			restored.CommitTime = c.CommitTime.Add(time.Minute)
			second, err := ReducePurchase(q, s, o, restored)
			if err != nil || second.FulfillmentRequested || !second.Access.AdmissionHeld || second.Financial.PurchaseConfirmedAt != first.Financial.PurchaseConfirmedAt {
				t.Fatalf("ordinary reconciliation released hold: %+v %v", second, err)
			}
			s.Access.AdmissionHeld = false
			approved, err := ReducePurchase(q, s, o, restored)
			if err != nil || !approved.FulfillmentRequested || approved.Access.EnrollmentState != entitlements.Active || approved.Financial.PurchaseConfirmedAt != first.Financial.PurchaseConfirmedAt {
				t.Fatalf("approved release changed term or stayed held: %+v %v", approved, err)
			}
		})
	}
}
