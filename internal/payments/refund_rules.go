package payments

import (
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
)

// RefundBudgetFor proposes totals from current locked facts; it does not reserve funds.
func RefundBudgetFor(input RefundBudgetInput) (RefundBudget, error) {
	if !input.RefundsComplete || !validID(input.PaymentID, "pay_") {
		return RefundBudget{}, ErrInvalidEvidence
	}
	facts, processed, pending, _, err := refundFacts(input.Captured, input.Refunds, input.PaymentID)
	if err != nil {
		return RefundBudget{}, err
	}
	result := RefundBudget{CapturedPaise: input.Captured.AmountPaise, ProcessedPaise: processed, ReservedPaise: pending}
	operations, bindings := map[string]bool{}, map[string]bool{}
	for _, r := range input.Reservations {
		if !validOperation(r.OperationID) || operations[r.OperationID] || r.PaymentID != input.PaymentID || !validRefundAmount(r.Total) || r.Total.AmountPaise > result.CapturedPaise {
			return RefundBudget{}, ErrInvalidEvidence
		}
		operations[r.OperationID] = true
		outstanding := false
		switch r.State {
		case RefundApproved, RefundSubmitting, RefundPending, RefundUnknown:
			outstanding = true
		case RefundProcessed, RefundFailed, RefundCanceled:
		default:
			return RefundBudget{}, ErrInvalidEvidence
		}
		if r.ProviderRefundID == "" {
			if r.State == RefundPending || r.State == RefundProcessed {
				return RefundBudget{}, ErrInvalidEvidence
			}
			if outstanding {
				available := result.CapturedPaise - result.ProcessedPaise - result.ReservedPaise
				if r.Total.AmountPaise > available {
					return RefundBudget{}, ErrInvalidEvidence
				}
				result.ReservedPaise += r.Total.AmountPaise
			}
			continue
		}
		fact, found := facts[r.ProviderRefundID]
		if !found || bindings[r.ProviderRefundID] || fact.Total != r.Total || r.State == RefundCanceled || (r.State == RefundProcessed && fact.Status != "processed") || (r.State == RefundFailed && fact.Status != "failed") {
			return RefundBudget{}, ErrInvalidEvidence
		}
		bindings[r.ProviderRefundID] = true
		// Bound pending/processed amounts are already counted; a verified failure releases them.
	}
	result.AvailablePaise = result.CapturedPaise - result.ProcessedPaise - result.ReservedPaise
	return result, nil
}

// ApplyRefundAccess consumes complete provider facts and approved per-refund treatment.
// It never activates enrolment or clears an independent hold.
func ApplyRefundAccess(existing AccessState, captured Money, refunds []ProviderRefund, treatments []RefundTreatment) (RefundAccessResult, error) {
	facts, processed, _, paymentID, err := refundFacts(captured, refunds, "")
	if err != nil {
		return RefundAccessResult{}, err
	}
	operations, bindings := map[string]bool{}, map[string]bool{}
	effective := map[string]RefundAccessDecision{}
	for _, t := range treatments {
		if !validOperation(t.OperationID) || operations[t.OperationID] || !validID(t.PaymentID, "pay_") || !validID(t.ProviderRefundID, "rfnd_") || bindings[t.ProviderRefundID] || !validMoney(t.Total) || t.Total.AmountPaise > captured.AmountPaise || (t.Access != RefundRetain && t.Access != RefundRevoke) {
			return RefundAccessResult{}, ErrInvalidEvidence
		}
		if paymentID == "" {
			paymentID = t.PaymentID
		}
		if t.PaymentID != paymentID {
			return RefundAccessResult{}, ErrInvalidEvidence
		}
		operations[t.OperationID], bindings[t.ProviderRefundID] = true, true
		if fact, found := facts[t.ProviderRefundID]; found {
			if fact.Total != t.Total {
				return RefundAccessResult{}, ErrInvalidEvidence
			}
			if fact.Status == "processed" {
				effective[fact.ID] = t.Access
			}
		}
	}
	result := RefundAccessResult{State: existing}
	revoke := existing.RefundAccess == RefundRevoke || existing.EnrollmentState == entitlements.Revoked || processed == captured.AmountPaise
	retain := false
	for id, fact := range facts {
		if fact.Status != "processed" {
			continue
		}
		switch effective[id] {
		case RefundRevoke:
			revoke = true
		case RefundRetain:
			retain = true
		default:
			result.ReviewRequired = true
		}
	}
	if revoke {
		result.State.EnrollmentState = entitlements.Revoked
		result.State.RefundAccess = RefundRevoke
		if processed == captured.AmountPaise {
			result.ReviewRequired = false
		}
	} else if retain {
		result.State.RefundAccess = RefundRetain
	}
	return result, nil
}

func validOperation(id string) bool { return id != "" && len(id) <= 100 && strings.TrimSpace(id) == id }

func validRefundAmount(total Money) bool { return validMoney(total) && total.AmountPaise >= 100 }

func refundFacts(captured Money, refunds []ProviderRefund, paymentID string) (map[string]ProviderRefund, int64, int64, string, error) {
	if !validMoney(captured) {
		return nil, 0, 0, "", ErrInvalidEvidence
	}
	facts := make(map[string]ProviderRefund, len(refunds))
	var processed, pending int64
	for _, r := range refunds {
		if paymentID == "" {
			paymentID = r.PaymentID
		}
		_, duplicate := facts[r.ID]
		if !validID(r.ID, "rfnd_") || !validID(r.PaymentID, "pay_") || r.PaymentID != paymentID || duplicate || !validMoney(r.Total) || r.Total.AmountPaise > captured.AmountPaise {
			return nil, 0, 0, "", ErrInvalidEvidence
		}
		if r.Status == "pending" || r.Status == "processed" {
			if r.Total.AmountPaise > captured.AmountPaise-processed-pending {
				return nil, 0, 0, "", ErrInvalidEvidence
			}
			if r.Status == "processed" {
				processed += r.Total.AmountPaise
			} else {
				pending += r.Total.AmountPaise
			}
		} else if r.Status != "failed" {
			return nil, 0, 0, "", ErrInvalidEvidence
		}
		facts[r.ID] = r
	}
	return facts, processed, pending, paymentID, nil
}
