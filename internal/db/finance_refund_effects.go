package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func validateRefundDetails(v payments.VerifiedObservation, list []payments.RefundDetails) error {
	if list == nil || !v.RefundsComplete || len(list) != len(v.Refunds) || len(list) > 100 {
		return finance.ErrRefundEvidence
	}
	encoded, err := json.Marshal(map[string]any{"observation": v, "details": list})
	if err != nil || len(encoded) > 96<<10 {
		return finance.ErrRefundEvidence
	}
	seen := map[string]bool{}
	facts := map[string]payments.ProviderRefund{}
	for _, r := range v.Refunds {
		if facts[r.ID].ID != "" {
			return finance.ErrRefundEvidence
		}
		facts[r.ID] = r
	}
	for _, r := range list {
		if seen[r.Refund.ID] || r.MerchantContext != v.Payment.MerchantContext || r.Refund.PaymentID != v.Payment.ID || r.Refund != facts[r.Refund.ID] {
			return finance.ErrRefundEvidence
		}
		seen[r.Refund.ID] = true
	}
	return nil
}

type refundChange struct {
	Refund   finance.Refund
	Dispatch finance.RefundDispatch
	Provider payments.RefundDetails
}

func applyObservedRefunds(ctx context.Context, tx pgx.Tx, o checkout.StoredOrder, op string, v payments.VerifiedObservation, details []payments.RefundDetails, now time.Time, t *payments.Transition) ([]any, error) {
	out := []any{}
	if !v.RefundsComplete || !t.Financial.Captured || t.Financial.CapturedPaymentID != v.Payment.ID || t.Financial.ProcessedRefundPaise != v.ProcessedRefundPaise || v.Payment.AmountRefundedPaise != v.ProcessedRefundPaise || slices.Contains(t.ReviewReasons, payments.RefundsIncomplete) {
		return out, nil
	}
	for _, reason := range []payments.ReviewReason{payments.IdentityMismatch, payments.AmountMismatch, payments.NotCaptured, payments.DuplicatePurchase} {
		if slices.Contains(t.ReviewReasons, reason) {
			return out, nil
		}
	}
	rows, err := tx.Query(ctx, `SELECT r.id::text FROM app.refund_cases r JOIN app.refund_dispatches d ON d.refund_id=r.id WHERE r.order_id=$1 AND d.payment_id=$2 AND d.merchant_context=$3 AND r.approval_status='approved' ORDER BY r.id LIMIT 501`, o.Order.ID, v.Payment.ID, o.Snapshot.MerchantContext)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(ids) > 500 {
		return nil, checkout.ErrRecovery
	}
	facts := map[string]payments.ProviderRefund{}
	for _, fact := range v.Refunds {
		facts[fact.ID] = fact
	}
	provided := map[string]payments.RefundDetails{}
	for _, detail := range details {
		provided[detail.Refund.ID] = detail
	}
	changes := []refundChange{}
	treatments := []payments.RefundTreatment{}
	for _, id := range ids {
		r, confirmed, err := loadRefund(ctx, tx, id, true)
		if err != nil {
			return nil, err
		}
		if !confirmed || r.OperationStatus != "confirmed" {
			return nil, checkout.ErrRecovery
		}
		d, err := loadRefundDispatch(ctx, tx, r, o)
		if err != nil {
			return nil, err
		}
		var dispatched bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.refund_dispatch_claims c JOIN app.financial_operations f ON f.id=c.operation_id WHERE c.refund_id=$1 AND c.consumed_at IS NOT NULL AND f.state='confirmed')`, id).Scan(&dispatched); err != nil {
			return nil, err
		}
		if !dispatched {
			continue
		}
		var selected *payments.RefundDetails
		if r.ProviderRefundID != nil {
			if fact, ok := facts[*r.ProviderRefundID]; ok {
				copy := payments.RefundDetails{Refund: fact, Receipt: id, MerchantContext: d.MerchantContext}
				if details != nil {
					var found bool
					copy, found = provided[*r.ProviderRefundID]
					if !found || !refundMatches(d, copy) {
						return nil, checkout.ErrConflict
					}
				}
				selected = &copy
			}
		}
		matches := 0
		for _, detail := range details {
			if detail.Receipt != id {
				continue
			}
			matches++
			if !refundMatches(d, detail) || (r.ProviderRefundID != nil && *r.ProviderRefundID != detail.Refund.ID) {
				return nil, checkout.ErrConflict
			}
			copy := detail
			selected = &copy
		}
		if matches > 1 {
			return nil, finance.ErrRefundEvidence
		}
		if selected == nil {
			continue
		}
		if !refundMatches(d, *selected) {
			return nil, checkout.ErrConflict
		}
		treatments = append(treatments, payments.RefundTreatment{OperationID: d.ApprovalOperationID, ProviderRefundID: selected.Refund.ID, PaymentID: d.Request.PaymentID, Total: d.Request.Total, Access: *r.AccessTreatment})
		changes = append(changes, refundChange{r, d, *selected})
	}
	effective, err := payments.ApplyRefundAccess(t.Access, t.Financial.CapturedTotal, v.Refunds, treatments)
	if err != nil {
		return nil, finance.ErrRefundEvidence
	}
	t.Access = effective.State
	if t.Access.EnrollmentState == entitlements.Revoked {
		t.FulfillmentRequested = false
		if !slices.Contains(t.ReviewReasons, payments.Revoked) {
			t.ReviewReasons = append(t.ReviewReasons, payments.Revoked)
		}
	}
	if effective.ReviewRequired {
		if !slices.Contains(t.ReviewReasons, payments.RefundAccessUnreviewed) {
			t.ReviewReasons = append(t.ReviewReasons, payments.RefundAccessUnreviewed)
		}
	} else {
		t.ReviewReasons = slices.DeleteFunc(t.ReviewReasons, func(r payments.ReviewReason) bool { return r == payments.RefundAccessUnreviewed })
	}
	associated := false
	for _, change := range changes {
		r, d, p := change.Refund, change.Dispatch, change.Provider
		status, effect := p.Refund.Status, r.EffectiveAccess
		processedAt := r.ProcessedAt
		if r.ExecutionStatus == "processed" && status != "processed" {
			return nil, finance.ErrRefundEvidence
		}
		if status == "processed" && processedAt == nil {
			stamp := now
			processedAt = &stamp
			effect = "retained"
			if *r.AccessTreatment == payments.RefundRevoke || v.ProcessedRefundPaise == t.Financial.CapturedTotal.AmountPaise {
				effect = "revoked"
			}
		}
		if r.ExecutionStatus == status && r.ProviderRefundID != nil && *r.ProviderRefundID == p.Refund.ID && r.EffectiveAccess == effect {
			continue
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.refund_observations(id,refund_id,merchant_context,payment_id,provider_refund_id,observation) VALUES($1,$2,$3,$4,$5,$6)`, op, r.ID, p.MerchantContext, p.Refund.PaymentID, p.Refund.ID, raw); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.refund_cases SET provider_refund_id=$2,execution_status=$3,effective_access=$4,processed_at=$5,change_operation_id=$6,last_operation_id=$6,claim_token=NULL,claim_expires_at=NULL,revision=revision+1,updated_at=$7 WHERE id=$1`, r.ID, p.Refund.ID, status, effect, processedAt, op, now); err != nil {
			return nil, err
		}
		if !associated {
			if _, err = tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'refund',$2)`, op, r.ID); err != nil {
				return nil, err
			}
			associated = true
		}
		effects := []any{}
		if status == "processed" && r.ProcessedAt == nil {
			for _, kind := range []string{"credit_note", "refund_notification"} {
				id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("refund:"+r.ID+":"+kind)).String()
				payload := map[string]any{"effect_id": id, "kind": kind, "refund_id": r.ID, "order_id": r.OrderID, "provider": p, "approval_operation_id": d.ApprovalOperationID, "approved_treatment": r.AccessTreatment, "effective_access": effect, "processed_at": processedAt, "purchase_confirmed_at": t.Financial.PurchaseConfirmedAt, "quote_id": o.Snapshot.Quote.ID, "snapshot_hash": o.SnapshotHash}
				body, err := json.Marshal(payload)
				if err != nil {
					return nil, err
				}
				if _, err = tx.Exec(ctx, `INSERT INTO app.refund_outbox(id,refund_id,order_id,kind,operation_id,payload) VALUES($1,$2,$3,$4,$5,$6)`, id, r.ID, r.OrderID, kind, op, body); err != nil {
					return nil, err
				}
				hash := sha256.Sum256(body)
				effects = append(effects, map[string]any{"effect_id": id, "kind": kind, "payload_sha256": hex.EncodeToString(hash[:])})
			}
		}
		out = append(out, map[string]any{"refund_id": r.ID, "revision": r.Revision + 1, "provider": p, "approval_operation_id": d.ApprovalOperationID, "approved_treatment": r.AccessTreatment, "execution_status": status, "effective_access": effect, "processed_at": processedAt, "outbox": effects})
	}
	return out, nil
}
