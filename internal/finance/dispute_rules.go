package finance

import (
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type DisputeAccessRequest struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Decision         string `json:"decision"`
	Reason           string `json:"reason"`
}

func DisputeAccess(state payments.PurchaseState, held bool, now time.Time) (payments.PurchaseState, error) {
	if !state.Financial.Captured || now.IsZero() {
		return state, ErrValidation
	}
	expires, err := entitlements.AccessExpiresAt(state.Financial.PurchaseConfirmedAt)
	if err != nil {
		return state, ErrValidation
	}
	a := state.Access
	if held && !a.DisputeSuspended {
		a.DisputeResumeState = a.EnrollmentState
	}
	wasHeld := a.DisputeSuspended
	a.DisputeSuspended = held
	switch {
	case a.EnrollmentState == entitlements.Revoked || a.RefundAccess == payments.RefundRevoke && state.Financial.ProcessedRefundPaise > 0 || state.Financial.ProcessedRefundPaise >= state.Financial.CapturedTotal.AmountPaise:
		a.EnrollmentState = entitlements.Revoked
	case a.EnrollmentState == entitlements.Expired || !now.Before(expires):
		a.EnrollmentState = entitlements.Expired
	case held || a.AuditedSuspension:
		a.EnrollmentState = entitlements.Suspended
	case a.AdmissionHeld:
		a.EnrollmentState = entitlements.PendingAdmission
	case wasHeld && a.EnrollmentState == entitlements.Suspended:
		switch a.DisputeResumeState {
		case entitlements.Active, entitlements.PendingAdmission, entitlements.Suspended, entitlements.Revoked, entitlements.Expired:
			a.EnrollmentState = a.DisputeResumeState
		default:
			return state, ErrValidation
		}
	}
	if !held {
		a.DisputeResumeState = ""
	}
	state.Access = a
	return state, nil
}
