package finance

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

func TestDisputeReleasePreservesOtherRestrictionsAndPurchaseClock(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                       string
		initial                    entitlements.State
		admission, audited, refund bool
		want                       entitlements.State
	}{
		{"active", entitlements.Active, false, false, false, entitlements.Active},
		{"pending", entitlements.PendingAdmission, false, false, false, entitlements.PendingAdmission},
		{"admission", entitlements.Active, true, false, false, entitlements.PendingAdmission},
		{"audited", entitlements.Active, false, true, false, entitlements.Suspended},
		{"older suspension", entitlements.Suspended, false, false, false, entitlements.Suspended},
		{"revoked", entitlements.Revoked, false, false, false, entitlements.Revoked},
		{"processed during hold", entitlements.Active, false, false, true, entitlements.Revoked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := payments.PurchaseState{Financial: payments.FinancialState{Captured: true, CapturedTotal: payments.Money{AmountPaise: 10000, Currency: "INR"}, PurchaseConfirmedAt: now.Add(-time.Hour)}, Access: payments.AccessState{EnrollmentState: tc.initial, AdmissionHeld: tc.admission, AuditedSuspension: tc.audited}}
			first, err := DisputeAccess(state, true, now)
			if err != nil {
				t.Fatal(err)
			}
			second, err := DisputeAccess(first, true, now)
			if err != nil || second.Access.DisputeResumeState != tc.initial {
				t.Fatal(second, err)
			}
			if tc.refund {
				second.Financial.ProcessedRefundPaise = 10000
			}
			released, err := DisputeAccess(second, false, now)
			if err != nil || released.Access.EnrollmentState != tc.want || released.Access.DisputeSuspended || released.Financial.PurchaseConfirmedAt != state.Financial.PurchaseConfirmedAt {
				t.Fatal(released, err)
			}
		})
	}
}
