package finance

import (
	"errors"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

func TestRefundDecisionRequiresExplicitApprovedAmountAndTreatment(t *testing.T) {
	amount := int64(100)
	retain := payments.RefundRetain
	good := DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Reviewed purchased terms", AmountPaise: &amount, AccessTreatment: &retain}
	for _, tc := range []struct {
		name   string
		change func(*DecideRefund)
	}{
		{"missing amount", func(v *DecideRefund) { v.AmountPaise = nil }},
		{"missing treatment", func(v *DecideRefund) { v.AccessTreatment = nil }},
		{"unreviewed treatment", func(v *DecideRefund) { x := payments.RefundUnreviewed; v.AccessTreatment = &x }},
		{"below provider minimum", func(v *DecideRefund) { x := int64(99); v.AmountPaise = &x }},
		{"unsafe amount", func(v *DecideRefund) { x := int64(9000000000000001); v.AmountPaise = &x }},
		{"absent revision", func(v *DecideRefund) { v.ExpectedRevision = 0 }},
		{"revision outside bigint", func(v *DecideRefund) { v.ExpectedRevision = ^uint64(0) }},
		{"unknown decision", func(v *DecideRefund) { v.Decision = "refund" }},
		{"missing reason", func(v *DecideRefund) { v.Reason = " \n\t" }},
		{"NUL reason", func(v *DecideRefund) { v.Reason = "terms\x00review" }},
		{"reject with approval facts", func(v *DecideRefund) { v.Decision = "reject" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := good
			tc.change(&v)
			if err := ValidateRefundDecision(v); !errors.Is(err, ErrValidation) {
				t.Fatalf("invalid decision accepted: %v", err)
			}
		})
	}
	if err := ValidateRefundDecision(good); err != nil {
		t.Fatal("explicit approval", err)
	}
	if err := ValidateRefundDecision(DecideRefund{ExpectedRevision: 1, Decision: "reject", Reason: "Manual policy review"}); err != nil {
		t.Fatal("manual rejection", err)
	}
}

func TestRefundRequestUnicodeLimitAndStoredTextBoundary(t *testing.T) {
	for _, reason := range []string{"", " \t\n", "a\x00b", strings.Repeat("𑀓", 2001)} {
		if err := ValidateRefundRequest(RequestRefund{Reason: reason}); !errors.Is(err, ErrValidation) {
			t.Fatal("invalid reason accepted")
		}
	}
	for _, reason := range []string{"Purchased terms\nPlease review", strings.Repeat("𑀓", 2000)} {
		if err := ValidateRefundRequest(RequestRefund{Reason: reason}); err != nil {
			t.Fatal("valid prose refused", err)
		}
	}
}
