package finance

import (
	"math"
	"strings"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

func validReason(v string) bool {
	return utf8.ValidString(v) && !strings.ContainsRune(v, 0) && strings.TrimSpace(v) != "" && utf8.RuneCountInString(v) <= 2000
}

func ValidateRefundRequest(v RequestRefund) error {
	if !validReason(v.Reason) {
		return ErrValidation
	}
	return nil
}

func ValidateRefundDecision(v DecideRefund) error {
	if v.ExpectedRevision == 0 || v.ExpectedRevision > math.MaxInt64 || !validReason(v.Reason) {
		return ErrValidation
	}
	switch v.Decision {
	case "approve":
		if v.AmountPaise == nil || *v.AmountPaise < 100 || *v.AmountPaise > 9000000000000000 || v.AccessTreatment == nil || (*v.AccessTreatment != payments.RefundRetain && *v.AccessTreatment != payments.RefundRevoke) {
			return ErrValidation
		}
	case "reject":
		if v.AmountPaise != nil || v.AccessTreatment != nil {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}
