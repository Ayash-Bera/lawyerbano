package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/jackc/pgx/v5"
)

func followupProofLabel(p followupProof) string {
	if p.verified {
		return "verified"
	}
	return "unverified"
}
func followupListQuery(q followup.Query) error {
	if err := followup.ValidateQuery(q); err != nil {
		return err
	}
	if q.Type != "" || q.Severity != "" || q.Unread {
		return followup.ErrValidation
	}
	return nil
}
func (s *FollowupStore) Leads(ctx context.Context, session identity.Session, q followup.Query) (followup.LeadPage, error) {
	if err := followupListQuery(q); err != nil {
		return followup.LeadPage{}, err
	}
	return followupTx(ctx, s, session, "read", q.Scope, func(ctx context.Context, tx pgx.Tx, p followupProof, _ models.Account) (followup.LeadPage, error) {
		return s.leadsAt(ctx, tx, p, q, q.Limit)
	})
}
func (s *FollowupStore) leadsAt(ctx context.Context, tx pgx.Tx, p followupProof, q followup.Query, limit int) (followup.LeadPage, error) {
	out := followup.LeadPage{Leads: []followup.Lead{}, FinanceProof: followupProofLabel(p)}
	var err error
	out.AsOf, err = scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, `SELECT source_id,source,name,phone,email,course_id,created_at FROM (
 SELECT 'callback:'||id::text source_id,'callback' source,name,phone,email,coalesce(course_id::text,'') course_id,created_at
 FROM app.callback_requests WHERE ($1='platform' OR ($1='course' AND course_id=nullif($2,'')::uuid))
 UNION ALL
 SELECT 'account:'||a.id::text,'account',a.name,a.phone,a.email,'',a.created_at FROM app.accounts a
 WHERE a.role='student' AND a.email_verified AND a.name<>'' AND a.phone<>'' AND NOT a.blocked AND a.security_pending IS NULL
 AND ($1='platform' OR EXISTS(SELECT 1 FROM app.checkout_orders o JOIN app.payment_quotes p ON p.id=o.quote_id WHERE p.student_id=a.id AND (($1='course' AND p.course_id=nullif($2,'')::uuid) OR ($1='batch' AND p.batch_id=nullif($2,'')::uuid))))
 ) src WHERE ($3='' OR source=$3) AND ($4='' OR source_id>$4) AND ($5='' OR position(lower($5) in lower(name||' '||phone||' '||email))>0)
 ORDER BY source_id LIMIT 1001`, q.Scope.Kind, q.Scope.ID, q.Source, q.After, q.Q)
	if err != nil {
		return out, err
	}
	candidates, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (followup.Lead, error) {
		var v followup.Lead
		e := r.Scan(&v.SourceID, &v.Source, &v.Name, &v.Phone, &v.Email, &v.CourseID, &v.CreatedAt)
		v.Related = []string{}
		return v, e
	})
	if err != nil {
		return out, err
	}
	if len(candidates) > followup.ScanMaxRows {
		return out, followup.ErrLimit
	}
	for _, v := range candidates {
		if v.Source == "callback" {
			v.State = "callback_interest"
			v.Purpose = "Callback requested; purpose acknowledgment was not recorded."
		} else {
			v.Purpose = "Profile contact; no callback request established."
			evidence, err := s.accountEvidence(ctx, tx, p, strings.TrimPrefix(v.SourceID, "account:"))
			if err != nil {
				return out, err
			}
			v.State = followup.Classify(evidence)
			if v.State == "captured" {
				continue
			}
		}
		if q.State != "" && v.State != q.State {
			continue
		}
		out.Leads = append(out.Leads, v)
		if len(out.Leads) > limit {
			out.Leads = out.Leads[:limit]
			out.NextCursor = out.Leads[len(out.Leads)-1].SourceID
			break
		}
	}
	// Equal callback contact details relate requests, never establish an account identity.
	for i := range out.Leads {
		for j := range out.Leads {
			a, b := &out.Leads[i], out.Leads[j]
			if i != j && a.Source == "callback" && b.Source == "callback" && a.Phone == b.Phone && a.Email == b.Email {
				a.Related = append(a.Related, b.SourceID)
			}
		}
	}
	return out, nil
}
func (s *FollowupStore) accountEvidence(ctx context.Context, tx pgx.Tx, p followupProof, account string) (followup.Evidence, error) {
	e := followup.Evidence{Verified: p.verified}
	if !p.verified {
		return e, nil
	}
	rows, err := tx.Query(ctx, `SELECT o.id FROM app.checkout_orders o WHERE o.student_id=$1 OR EXISTS(SELECT 1 FROM app.payment_quotes q WHERE q.id=o.quote_id AND q.student_id=$1)
 UNION SELECT order_id FROM app.financial_operations WHERE actor_id=$1 AND kind='order_create' AND order_id IS NOT NULL ORDER BY id LIMIT 101`, account)
	if err != nil {
		return e, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return e, err
	}
	if len(ids) > 100 {
		return e, followup.ErrLimit
	}
	for _, id := range ids {
		v, err := s.purchaseAt(ctx, tx, p, id)
		if errors.Is(err, followup.ErrNotFound) {
			e.Unknown = true
			continue
		}
		if err != nil {
			return e, err
		}
		switch v.State {
		case "captured":
			e.Captured = true
		case "unknown":
			e.Unknown = true
		case "review_required":
			e.Review = true
		default:
			e.Pending = true
		}
	}
	var pending bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.financial_operations WHERE actor_id=$1 AND kind IN('order_create','payment_observe') AND state<>'confirmed')`, account).Scan(&pending); err != nil {
		return e, err
	}
	e.Pending = e.Pending || pending
	return e, nil
}
func (s *FollowupStore) Purchases(ctx context.Context, session identity.Session, q followup.Query) (followup.PurchasePage, error) {
	if err := followupListQuery(q); err != nil || q.Source != "" {
		return followup.PurchasePage{}, followup.ErrValidation
	}
	return followupTx(ctx, s, session, "read", q.Scope, func(ctx context.Context, tx pgx.Tx, p followupProof, _ models.Account) (followup.PurchasePage, error) {
		out := followup.PurchasePage{Purchases: []followup.Purchase{}, FinanceProof: followupProofLabel(p)}
		var err error
		out.AsOf, err = scheduleClock(ctx, tx)
		if err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT o.id FROM app.checkout_orders o JOIN app.payment_quotes q ON q.id=o.quote_id JOIN app.accounts a ON a.id=q.student_id
 WHERE ($1='platform' OR ($1='course' AND q.course_id=nullif($2,'')::uuid) OR ($1='batch' AND o.batch_id=nullif($2,'')::uuid))
 AND ($3='' OR 'order:'||o.id::text>$3) AND ($4='' OR position(lower($4) in lower(a.name||' '||o.id::text))>0) ORDER BY o.id LIMIT 1001`, q.Scope.Kind, q.Scope.ID, q.After, q.Q)
		if err != nil {
			return out, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return out, err
		}
		if len(ids) > followup.ScanMaxRows {
			return out, followup.ErrLimit
		}
		for _, id := range ids {
			v, err := s.purchaseAt(ctx, tx, p, id)
			if err != nil {
				return out, err
			}
			if q.State != "" && q.State != v.State && !(q.State == "review_required" && len(v.ReviewReasons) > 0) {
				continue
			}
			out.Purchases = append(out.Purchases, v)
			if len(out.Purchases) > q.Limit {
				out.Purchases = out.Purchases[:q.Limit]
				out.NextCursor = "order:" + out.Purchases[q.Limit-1].ID
				break
			}
		}
		return out, nil
	})
}
func (s *FollowupStore) purchaseAt(ctx context.Context, tx pgx.Tx, p followupProof, id string) (followup.Purchase, error) {
	out := followup.Purchase{ID: id, State: "unknown", OrderState: "unknown", PaymentState: "unknown", ReconciliationState: "unverified", ReviewReasons: []string{}}
	var change, student, batch, merchant, quoteStudent, quoteBatch, quoteCourse, quoteID string
	err := tx.QueryRow(ctx, `SELECT o.student_id,o.batch_id,o.merchant_context,o.change_operation_id,q.id,q.student_id,q.batch_id,q.course_id,o.created_at,o.revision,left(a.name,120),left(c.title,160),left(b.title,160)
 FROM app.checkout_orders o JOIN app.payment_quotes q ON q.id=o.quote_id JOIN app.accounts a ON a.id=q.student_id JOIN app.batches b ON b.id=q.batch_id JOIN app.courses c ON c.id=q.course_id
 WHERE o.id=$1 FOR SHARE OF o`, id).Scan(&student, &batch, &merchant, &change, &quoteID, &quoteStudent, &quoteBatch, &quoteCourse, &out.CreatedAt, &out.Revision, &out.AccountName, &out.CourseTitle, &out.BatchTitle)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, followup.ErrNotFound
	}
	if err != nil {
		return out, err
	}
	out.AccountID = quoteStudent
	out.BatchID = quoteBatch
	out.CourseID = quoteCourse
	if !p.verified {
		return out, nil
	}
	o, err := loadOrder(ctx, tx, id, false)
	if err != nil {
		return out, nil
	}
	q := o.Order.Quote
	if !o.Confirmed || o.Epoch != p.finance.Epoch || q.ID != quoteID || q.StudentID != student || q.StudentID != quoteStudent || q.BatchID != batch || q.BatchID != quoteBatch || q.CourseID != quoteCourse || o.Snapshot.MerchantContext != merchant || merchant != s.access.payments.options.MerchantContext {
		return out, nil
	}
	original, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
	if err != nil {
		return out, err
	}
	if learningOriginalPurchase(original, o) != nil {
		return out, nil
	}
	last, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", change))
	if err != nil {
		return out, err
	}
	if _, err = learningReceiptRequest(last, o); err != nil {
		return out, nil
	}
	if err = followupOrderState(last, original, o); err != nil {
		return out, nil
	}
	out.State = "pending"
	out.OrderState = "awaiting_payment"
	out.PaymentState = "pending"
	out.ReconciliationState = "verified"
	if last.Kind == "order_dispatch" {
		out.State = "unknown"
		out.OrderState = "unknown"
		out.PaymentState = "unknown"
	}
	if last.Kind == "order_unsent" {
		out.OrderState = "not_sent"
	}
	if last.Kind == "payment_observe" {
		var result financialResult
		var data struct {
			Transition  payments.Transition          `json:"transition"`
			Observation payments.VerifiedObservation `json:"observation"`
		}
		if json.Unmarshal(last.Result, &result) != nil || json.Unmarshal(result.Data, &data) != nil {
			return followup.Purchase{}, followup.ErrUnavailable
		}
		for _, reason := range data.Transition.ReviewReasons {
			out.ReviewReasons = append(out.ReviewReasons, string(reason))
		}
		out.PaymentState = data.Observation.Payment.Status
		if len(out.ReviewReasons) > 0 {
			out.State = "review_required"
			out.OrderState = "review_required"
		}
	}
	if o.State.Financial.Captured {
		f := o.State.Financial
		out.State = "captured"
		out.CapturedAt = &f.PurchaseConfirmedAt
		out.CapturedPaise = &f.CapturedTotal.AmountPaise
		out.RefundedPaise = &f.ProcessedRefundPaise
		out.EnrollmentState = string(o.State.Access.EnrollmentState)
		if last.Kind == "dispute_access" {
			out.PaymentState = "captured"
		}
		for reason, active := range map[string]bool{"dispute_suspended": o.State.Access.DisputeSuspended, "admission_held": o.State.Access.AdmissionHeld, "suspended": o.State.Access.AuditedSuspension, "refund_access_unreviewed": f.ProcessedRefundPaise > 0 && o.State.Access.RefundAccess == payments.RefundUnreviewed} {
			if active && !slices.Contains(out.ReviewReasons, reason) {
				out.ReviewReasons = append(out.ReviewReasons, reason)
			}
		}
		slices.Sort(out.ReviewReasons)
		if len(out.ReviewReasons) > 0 {
			out.OrderState = "review_required"
		}
		if out.OrderState != "review_required" {
			out.OrderState = "paid"
		}
	}
	return out, nil
}
func followupOrderState(last, original financialOperation, o checkout.StoredOrder) error {
	if last.Kind == "payment_observe" || last.Kind == "dispute_access" {
		return learningPurchaseReceipt(last, o)
	}
	source := last
	if last.Kind == "order_dispatch" || last.Kind == "order_unsent" {
		source = original
	} else if last.Kind != "order_create" && last.Kind != "order_associate" {
		return followup.ErrUnavailable
	}
	var result financialResult
	var data struct {
		State         *payments.PurchaseState `json:"state"`
		SnapshotHash  string                  `json:"snapshot_hash"`
		ProviderOrder payments.ProviderOrder  `json:"provider_order"`
	}
	if json.Unmarshal(source.Result, &result) != nil || result.Error != "" || json.Unmarshal(result.Data, &data) != nil || data.State == nil || *data.State != o.State || data.SnapshotHash != o.SnapshotHash {
		return followup.ErrUnavailable
	}
	if last.Kind == "order_associate" && (o.Order.ProviderOrderID == nil || *o.Order.ProviderOrderID != data.ProviderOrder.ID || data.ProviderOrder.MerchantContext != o.Snapshot.MerchantContext || data.ProviderOrder.Receipt != o.Receipt) {
		return followup.ErrUnavailable
	}
	return nil
}
