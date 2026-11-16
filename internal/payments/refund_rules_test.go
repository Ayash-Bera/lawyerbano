package payments

import (
	"errors"
	"math"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
)

func refundFact(id, status string, amount int64) ProviderRefund {
	return ProviderRefund{ID: id, PaymentID: "pay_1", Status: status, Total: Money{amount, "INR"}}
}

func reservation(id, providerID string, state RefundExecutionState, amount int64) RefundReservation {
	return RefundReservation{OperationID: id, PaymentID: "pay_1", ProviderRefundID: providerID, State: state, Total: Money{amount, "INR"}}
}

func TestRefundBudgetCountsEachFinancialObligationOnce(t *testing.T) {
	for _, tc := range []struct {
		name                string
		refunds             []ProviderRefund
		reservations        []RefundReservation
		processed, reserved int64
	}{
		{"empty", nil, nil, 0, 0},
		{"competing approvals", nil, []RefundReservation{reservation("one", "", RefundApproved, 6000), reservation("two", "", RefundApproved, 4000)}, 0, 10000},
		{"unknown never expires", nil, []RefundReservation{reservation("one", "", RefundUnknown, 6000)}, 0, 6000},
		{"submitting", nil, []RefundReservation{reservation("one", "", RefundSubmitting, 6000)}, 0, 6000},
		{"external pending", []ProviderRefund{refundFact("rfnd_1", "pending", 1500)}, nil, 0, 1500},
		{"pending overlap", []ProviderRefund{refundFact("rfnd_1", "pending", 1500)}, []RefundReservation{reservation("one", "rfnd_1", RefundPending, 1500)}, 0, 1500},
		{"processed overlap", []ProviderRefund{refundFact("rfnd_1", "processed", 1500)}, []RefundReservation{reservation("one", "rfnd_1", RefundUnknown, 1500)}, 1500, 0},
		{"processed terminal", []ProviderRefund{refundFact("rfnd_1", "processed", 1500)}, []RefundReservation{reservation("one", "rfnd_1", RefundProcessed, 1500)}, 1500, 0},
		{"failed releases", []ProviderRefund{refundFact("rfnd_1", "failed", 1500)}, []RefundReservation{reservation("one", "rfnd_1", RefundUnknown, 1500)}, 0, 0},
		{"proven canceled", nil, []RefundReservation{reservation("one", "", RefundCanceled, 1500)}, 0, 0},
		{"proven failed", nil, []RefundReservation{reservation("one", "", RefundFailed, 1500)}, 0, 0},
		{"external historical subminimum", []ProviderRefund{refundFact("rfnd_1", "processed", 1)}, nil, 1, 0},
		{"external plus local", []ProviderRefund{refundFact("rfnd_1", "processed", 2000), refundFact("rfnd_2", "pending", 1000)}, []RefundReservation{reservation("one", "", RefundApproved, 3000)}, 2000, 4000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RefundBudgetFor(RefundBudgetInput{PaymentID: "pay_1", Captured: Money{10000, "INR"}, Refunds: tc.refunds, RefundsComplete: true, Reservations: tc.reservations})
			want := RefundBudget{10000, tc.processed, tc.reserved, 10000 - tc.processed - tc.reserved}
			if err != nil || got != want {
				t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
			}
		})
	}
}

func TestRefundBudgetRejectsIncompleteOrConflictingFacts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*RefundBudgetInput)
	}{
		{"incomplete", func(i *RefundBudgetInput) { i.RefundsComplete = false }},
		{"invalid payment", func(i *RefundBudgetInput) { i.PaymentID = "order_1" }},
		{"foreign refund", func(i *RefundBudgetInput) { i.Refunds[0].PaymentID = "pay_other" }},
		{"wrong currency", func(i *RefundBudgetInput) { i.Refunds[0].Total.Currency = "USD" }},
		{"unknown status", func(i *RefundBudgetInput) { i.Refunds[0].Status = "created" }},
		{"duplicate refund", func(i *RefundBudgetInput) { i.Refunds = append(i.Refunds, i.Refunds[0]) }},
		{"duplicate operation", func(i *RefundBudgetInput) { i.Reservations = append(i.Reservations, i.Reservations[0]) }},
		{"duplicate binding", func(i *RefundBudgetInput) {
			r := i.Reservations[0]
			r.OperationID = "two"
			i.Reservations = append(i.Reservations, r)
		}},
		{"missing binding", func(i *RefundBudgetInput) { i.Reservations[0].ProviderRefundID = "rfnd_missing" }},
		{"unbound pending", func(i *RefundBudgetInput) {
			i.Reservations[0].ProviderRefundID = ""
			i.Reservations[0].State = RefundPending
		}},
		{"unbound processed", func(i *RefundBudgetInput) {
			i.Reservations[0].ProviderRefundID = ""
			i.Reservations[0].State = RefundProcessed
		}},
		{"foreign reservation", func(i *RefundBudgetInput) { i.Reservations[0].PaymentID = "pay_other" }},
		{"bound amount mismatch", func(i *RefundBudgetInput) { i.Reservations[0].Total.AmountPaise++ }},
		{"terminal conflict", func(i *RefundBudgetInput) { i.Reservations[0].State = RefundFailed }},
		{"canceled conflict", func(i *RefundBudgetInput) { i.Reservations[0].State = RefundCanceled }},
		{"processed not processed", func(i *RefundBudgetInput) { i.Reservations[0].State = RefundProcessed; i.Refunds[0].Status = "pending" }},
		{"reservation minimum", func(i *RefundBudgetInput) {
			i.Reservations = []RefundReservation{reservation("one", "", RefundApproved, 99)}
		}},
		{"overcommitted", func(i *RefundBudgetInput) {
			i.Reservations = append(i.Reservations, reservation("two", "", RefundApproved, 9000))
		}},
		{"external overdraw", func(i *RefundBudgetInput) { i.Refunds = append(i.Refunds, refundFact("rfnd_2", "pending", 9000)) }},
		{"overflow", func(i *RefundBudgetInput) { i.Reservations[0].Total.AmountPaise = math.MaxInt64 }},
		{"unknown execution", func(i *RefundBudgetInput) { i.Reservations[0].State = "expired" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := RefundBudgetInput{PaymentID: "pay_1", Captured: Money{10000, "INR"}, RefundsComplete: true, Refunds: []ProviderRefund{refundFact("rfnd_1", "processed", 2000)}, Reservations: []RefundReservation{reservation("one", "rfnd_1", RefundUnknown, 2000)}}
			tc.change(&i)
			if got, err := RefundBudgetFor(i); !errors.Is(err, ErrInvalidEvidence) || got != (RefundBudget{}) {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}

func TestRefundAccessRequiresItsOwnProcessedRefund(t *testing.T) {
	old := refundFact("rfnd_old", "processed", 1000)
	oldTreatment := RefundTreatment{"old", "rfnd_old", "pay_1", old.Total, RefundRetain}
	newTreatment := RefundTreatment{"new", "rfnd_new", "pay_1", Money{2000, "INR"}, RefundRevoke}
	existing := AccessState{EnrollmentState: entitlements.Active, RefundAccess: RefundRetain}
	for _, status := range []string{"absent", "pending", "failed", "processed"} {
		t.Run(status, func(t *testing.T) {
			facts := []ProviderRefund{old}
			if status != "absent" {
				facts = append(facts, refundFact("rfnd_new", status, 2000))
			}
			got, err := ApplyRefundAccess(existing, Money{10000, "INR"}, facts, []RefundTreatment{oldTreatment, newTreatment})
			want := existing
			if status == "processed" {
				want.EnrollmentState = entitlements.Revoked
				want.RefundAccess = RefundRevoke
			}
			if err != nil || got.State != want || got.ReviewRequired {
				t.Fatalf("got=%+v err=%v want=%+v", got, err, want)
			}
		})
	}
}

func TestRefundAccessPreservesHoldsAndUsesFullProcessedSum(t *testing.T) {
	active := AccessState{EnrollmentState: entitlements.Active, RefundAccess: RefundUnreviewed}
	for _, tc := range []struct {
		name       string
		existing   AccessState
		refunds    []ProviderRefund
		treatments []RefundTreatment
		want       AccessState
		review     bool
	}{
		{"no refunds", active, nil, nil, active, false},
		{"unapproved external partial", active, []ProviderRefund{refundFact("rfnd_1", "processed", 2000)}, nil, active, true},
		{"external pending", active, []ProviderRefund{refundFact("rfnd_1", "pending", 2000)}, nil, active, false},
		{"full cumulative", active, []ProviderRefund{refundFact("rfnd_1", "processed", 4000), refundFact("rfnd_2", "processed", 6000)}, nil, AccessState{EnrollmentState: entitlements.Revoked, RefundAccess: RefundRevoke}, false},
		{"partial retain", active, []ProviderRefund{refundFact("rfnd_1", "processed", 2000)}, []RefundTreatment{{"one", "rfnd_1", "pay_1", Money{2000, "INR"}, RefundRetain}}, AccessState{EnrollmentState: entitlements.Active, RefundAccess: RefundRetain}, false},
		{"prior revoke survives retain", AccessState{EnrollmentState: entitlements.Revoked, RefundAccess: RefundRevoke}, []ProviderRefund{refundFact("rfnd_1", "processed", 2000)}, []RefundTreatment{{"one", "rfnd_1", "pay_1", Money{2000, "INR"}, RefundRetain}}, AccessState{EnrollmentState: entitlements.Revoked, RefundAccess: RefundRevoke}, false},
		{"suspension and admission survive retain", AccessState{EnrollmentState: entitlements.Suspended, AdmissionHeld: true, AuditedSuspension: true, RefundAccess: RefundUnreviewed}, []ProviderRefund{refundFact("rfnd_1", "processed", 2000)}, []RefundTreatment{{"one", "rfnd_1", "pay_1", Money{2000, "INR"}, RefundRetain}}, AccessState{EnrollmentState: entitlements.Suspended, AdmissionHeld: true, AuditedSuspension: true, RefundAccess: RefundRetain}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ApplyRefundAccess(tc.existing, Money{10000, "INR"}, tc.refunds, tc.treatments)
			if err != nil || got.State != tc.want || got.ReviewRequired != tc.review {
				t.Fatalf("got=%+v err=%v want=%+v review=%v", got, err, tc.want, tc.review)
			}
		})
	}
}

func TestRefundAccessRejectsConflictingTreatmentEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*[]ProviderRefund, *[]RefundTreatment)
	}{
		{"duplicate treatment", func(_ *[]ProviderRefund, t *[]RefundTreatment) { *t = append(*t, (*t)[0]) }},
		{"duplicate binding", func(_ *[]ProviderRefund, t *[]RefundTreatment) {
			n := (*t)[0]
			n.OperationID = "two"
			*t = append(*t, n)
		}},
		{"wrong amount", func(_ *[]ProviderRefund, t *[]RefundTreatment) { (*t)[0].Total.AmountPaise++ }},
		{"wrong payment", func(_ *[]ProviderRefund, t *[]RefundTreatment) { (*t)[0].PaymentID = "pay_other" }},
		{"missing refund binding", func(_ *[]ProviderRefund, t *[]RefundTreatment) { (*t)[0].ProviderRefundID = "" }},
		{"unreviewed approval", func(_ *[]ProviderRefund, t *[]RefundTreatment) { (*t)[0].Access = RefundUnreviewed }},
		{"duplicate refund", func(r *[]ProviderRefund, _ *[]RefundTreatment) { *r = append(*r, (*r)[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := []ProviderRefund{refundFact("rfnd_1", "processed", 2000)}
			tr := []RefundTreatment{{"one", "rfnd_1", "pay_1", Money{2000, "INR"}, RefundRevoke}}
			tc.change(&r, &tr)
			got, err := ApplyRefundAccess(AccessState{EnrollmentState: entitlements.Active}, Money{10000, "INR"}, r, tr)
			if !errors.Is(err, ErrInvalidEvidence) || got != (RefundAccessResult{}) {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}
