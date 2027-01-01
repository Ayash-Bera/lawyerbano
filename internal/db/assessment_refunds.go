package db

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type assessmentRefundIntent struct {
	ID, OrderID, AccountID, PaymentID string
	Input                             assessments.RefundInput
	Total                             payments.Money
	RequestedAt                       time.Time
	CapturedAt                        *time.Time `json:",omitempty"`
}
type assessmentRefundRecord struct {
	Intent          assessmentRefundIntent
	Revision        int64
	State, Decision string
	Provider        *payments.RefundDetails `json:",omitempty"`
}

func (s *AssessmentStore) refundAt(ctx context.Context, tx pgx.Tx, order string) (*assessmentRefundRecord, error) {
	own, _ := ctx.Value(assessmentOperationContext{}).(string)
	rows, err := tx.Query(ctx, `SELECT `+financialColumns+` FROM app.financial_operations WHERE order_id=$1 AND kind IN ('assessment_refund_request','assessment_refund_update') AND NOT(id::text=$2 AND state='prepared')`, order, own)
	if err != nil {
		return nil, err
	}
	ops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (financialOperation, error) { return scanFinancial(row) })
	if err != nil {
		return nil, err
	}
	records := []assessmentRefundRecord{}
	for _, op := range ops {
		if validateCertificateReadFinancialOriginal(op) != nil {
			return nil, checkout.ErrRecovery
		}
		var result financialResult
		var record assessmentRefundRecord
		if json.Unmarshal(op.Result, &result) != nil {
			return nil, checkout.ErrRecovery
		}
		if result.Error != "" {
			continue
		}
		if json.Unmarshal(result.Data, &record) != nil || record.Intent.OrderID != order || !canonicalID(record.Intent.ID) || !canonicalID(record.Intent.AccountID) || record.Intent.Input.Validate() != nil || record.Intent.Total.AmountPaise <= 0 || record.Intent.Total.Currency != "INR" || record.Intent.RequestedAt.IsZero() {
			return nil, checkout.ErrRecovery
		}
		if op.Kind == "assessment_refund_request" && (record.Revision != 1 || record.Intent.ID != op.ID || record.Intent.AccountID != op.ActorID || (record.State != "approved" && record.State != "review")) {
			return nil, checkout.ErrRecovery
		}
		if op.Kind == "assessment_refund_update" && record.Revision < 2 {
			return nil, checkout.ErrRecovery
		}
		records = append(records, record)
	}
	if len(records) == 0 {
		return nil, nil
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Revision < records[j].Revision })
	for i, r := range records {
		if r.Revision != int64(i+1) || !sameAssessmentJSON(assessmentJSON(records[0].Intent), assessmentJSON(r.Intent)) {
			return nil, checkout.ErrRecovery
		}
		if i > 0 && !assessmentRefundTransition(records[i-1].State, r.State) {
			return nil, checkout.ErrRecovery
		}
	}
	return &records[len(records)-1], nil
}
func assessmentRefundTransition(from, to string) bool {
	switch from {
	case "review":
		return to == "approved" || to == "rejected"
	case "approved":
		return to == "pending"
	case "pending":
		return to == "pending" || to == "processed" || to == "failed"
	case "processed":
		return to == "processed"
	case "failed":
		return to == "failed" || to == "processed"
	}
	return false
}
func (s *AssessmentStore) refundHoldAt(ctx context.Context, tx pgx.Tx, order string) (bool, error) {
	r, err := s.refundAt(ctx, tx, order)
	if err != nil || r == nil {
		return false, err
	}
	return r.State != "review" && r.State != "rejected", nil
}
func (s *AssessmentStore) refundEligibilityAt(ctx context.Context, tx pgx.Tx, o assessmentStoredOrder) (bool, string, error) {
	if o.State.Status != "paid" || o.Ambiguous || o.State.RefundedPaise != 0 {
		return false, "not_paid", nil
	}
	var started bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.assessment_attempts a WHERE a.access_order_id=$1 OR a.id::text=$2) OR EXISTS(SELECT 1 FROM app.financial_operations WHERE kind='assessment_start' AND state='confirmed' AND convert_from(result_body,'UTF8')::jsonb->'data'->>'OrderID'=$1::text)`, o.Created.ID, o.Created.AttemptID).Scan(&started); err != nil {
		return false, "", err
	}
	if started {
		return false, "assessment_started", nil
	}
	if o.CapturedAt.IsZero() || o.CapturedAt.After(o.View.ServerNow) {
		return false, "capture_time_unavailable", nil
	}
	if o.View.ServerNow.After(o.CapturedAt.Add(7 * 24 * time.Hour)) {
		return false, "refund_window_closed", nil
	}
	return true, "eligible", nil
}
func (s *AssessmentStore) refundViewAt(ctx context.Context, tx pgx.Tx, o assessmentStoredOrder) (assessments.Refund, error) {
	out := assessments.Refund{OrderID: o.Created.ID, State: "none"}
	eligible, reason, err := s.refundEligibilityAt(ctx, tx, o)
	if err != nil {
		return out, err
	}
	out.Eligible, out.Reason = eligible, reason
	r, err := s.refundAt(ctx, tx, o.Created.ID)
	if err != nil || r == nil {
		return out, err
	}
	out.ID, out.State, out.Reason = r.Intent.ID, r.State, r.Intent.Input.Reason
	out.RequestedAt = &r.Intent.RequestedAt
	out.Eligible = false
	return out, nil
}
func (s *AssessmentStore) Refund(ctx context.Context, session identity.Session, order string) (out assessments.Refund, err error) {
	if !canonicalID(order) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		o, e := s.resourceOrderAt(ctx, tx, session, order)
		if e != nil {
			return e
		}
		out, e = s.refundViewAt(ctx, tx, o)
		return e
	})
	return
}
func (s *AssessmentStore) RequestRefund(ctx context.Context, session identity.Session, order, key string, in assessments.RefundInput) (out assessments.Refund, err error) {
	if !canonicalID(order) || !canonicalID(key) || in.Validate() != nil {
		return out, assessments.ErrValidation
	}
	_, err = s.change(ctx, session, key, "assessment_refund_request", order, in, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, e := s.resourceOrderAt(ctx, tx, session, order)
		if e != nil {
			return nil, e
		}
		existing, e := s.refundAt(ctx, tx, order)
		if e != nil {
			return nil, e
		}
		if existing != nil {
			return nil, assessments.ErrConflict
		}
		eligible, reason, e := s.refundEligibilityAt(ctx, tx, o)
		if e != nil {
			return nil, e
		}
		if o.View.Status != "paid" || o.State.RefundedPaise != 0 {
			return nil, assessments.ErrAccess
		}
		state := "review"
		if in.Reason == "change_of_mind" {
			if eligible {
				state = "approved"
			} else if reason != "capture_time_unavailable" {
				return nil, assessments.ErrAccess
			}
		}
		intent := assessmentRefundIntent{ID: key, OrderID: order, AccountID: session.Account.ID, PaymentID: o.State.PaymentID, Input: in, Total: payments.Money{AmountPaise: o.Created.Choice.TotalPaise, Currency: o.Created.Choice.Currency}, RequestedAt: o.View.ServerNow}
		if !o.CapturedAt.IsZero() {
			intent.CapturedAt = &o.CapturedAt
		}
		return assessmentRefundRecord{Intent: intent, Revision: 1, State: state}, nil
	})
	if err != nil {
		return out, err
	}
	return s.Refund(ctx, session, order)
}

func (s *AssessmentStore) DecideRefund(ctx context.Context, session identity.Session, order, key string, in assessments.RefundDecision) (out assessments.Refund, err error) {
	if !canonicalID(order) || !canonicalID(key) || strings.TrimSpace(in.Reason) == "" || len(in.Reason) > 1000 {
		return out, assessments.ErrValidation
	}
	_, err = s.change(ctx, session, key, "assessment_refund_update", order, in, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, e := s.orderAt(ctx, tx, order)
		if e != nil {
			return nil, e
		}
		r, e := s.refundAt(ctx, tx, order)
		if e != nil {
			return nil, e
		}
		if r == nil || r.State != "review" {
			return nil, assessments.ErrConflict
		}
		if in.Approve && (o.View.Status != "paid" || o.State.RefundedPaise != 0) {
			return nil, assessments.ErrAccess
		}
		r.Revision++
		r.Decision = in.Reason
		r.State = "rejected"
		if in.Approve {
			r.State = "approved"
		}
		return r, nil
	})
	if err != nil {
		return out, err
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, true); e != nil {
			return e
		}
		o, e := s.orderAt(ctx, tx, order)
		if e != nil {
			return e
		}
		out, e = s.refundViewAt(ctx, tx, o)
		return e
	})
	return
}

func (s *AssessmentStore) refundWorkAt(ctx context.Context, tx pgx.Tx, session identity.Session, order string) (out assessments.RefundWork, err error) {
	o, err := s.resourceOrderAt(ctx, tx, session, order)
	if err != nil {
		return out, err
	}
	r, err := s.refundAt(ctx, tx, order)
	if err != nil {
		return out, err
	}
	if r == nil || (r.State != "pending" && r.State != "failed") || r.Intent.AccountID != session.Account.ID || r.Intent.PaymentID != o.State.PaymentID || r.Intent.Total.AmountPaise != o.Created.Choice.TotalPaise || r.Intent.Total.Currency != o.Created.Choice.Currency || o.Ambiguous {
		return out, assessments.ErrConflict
	}
	if o.State.Status != "paid" && o.State.Status != "revoked" {
		return out, assessments.ErrAccess
	}
	out.Payment = assessmentWork(o)
	out.Refund, err = s.refundViewAt(ctx, tx, o)
	out.Request = payments.RefundRequest{PaymentID: r.Intent.PaymentID, IdempotencyKey: r.Intent.ID, Receipt: r.Intent.ID, Total: r.Intent.Total}
	if r.Provider != nil {
		out.ProviderRefundID = r.Provider.Refund.ID
	}
	return
}
func (s *AssessmentStore) AuthorizeAssessmentRefund(ctx context.Context, session identity.Session, order string) (out assessments.RefundWork, err error) {
	if !canonicalID(order) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		out, e = s.refundWorkAt(ctx, tx, session, order)
		return e
	})
	return
}
func (s *AssessmentStore) ClaimAssessmentRefund(ctx context.Context, session identity.Session, order string) (out assessments.RefundWork, claimed bool, err error) {
	current, err := s.Refund(ctx, session, order)
	if err != nil {
		return out, false, err
	}
	if current.State != "approved" {
		out, err = s.AuthorizeAssessmentRefund(ctx, session, order)
		return out, false, err
	}
	key := uuid.NewSHA1(uuid.MustParse(current.ID), []byte("assessment-refund-dispatch-v1")).String()
	_, err = s.change(ctx, session, key, "assessment_refund_update", order, struct{ Action string }{"dispatch"}, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, e := s.resourceOrderAt(ctx, tx, session, order)
		if e != nil {
			return nil, e
		}
		r, e := s.refundAt(ctx, tx, order)
		if e != nil {
			return nil, e
		}
		if r == nil || r.State != "approved" || o.State.Status != "paid" || o.State.RefundedPaise != 0 {
			return nil, assessments.ErrConflict
		}
		if r.Intent.Input.Reason == "change_of_mind" && r.Decision == "" {
			eligible, _, e := s.refundEligibilityAt(ctx, tx, o)
			if e != nil {
				return nil, e
			}
			if !eligible {
				return nil, assessments.ErrAccess
			}
		}
		r.State = "pending"
		r.Revision++
		claimed = true
		return r, nil
	})
	if err != nil {
		return out, false, err
	}
	out, err = s.AuthorizeAssessmentRefund(ctx, session, order)
	return
}
func (s *AssessmentStore) RecordAssessmentRefund(ctx context.Context, session identity.Session, order string, in payments.RefundDetails) error {
	if !canonicalID(order) {
		return assessments.ErrValidation
	}
	_, err := s.change(ctx, session, uuid.NewString(), "assessment_refund_update", order, in, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, e := s.resourceOrderAt(ctx, tx, session, order)
		if e != nil {
			return nil, e
		}
		r, e := s.refundAt(ctx, tx, order)
		if e != nil {
			return nil, e
		}
		if r == nil {
			return nil, assessments.ErrConflict
		}
		if in.Receipt != r.Intent.ID || in.MerchantContext != o.Created.Merchant || in.Refund.ID == "" || in.Refund.PaymentID != r.Intent.PaymentID || in.Refund.Total != r.Intent.Total || !payments.SameGateway(in.Refund.Binding, o.Created.Gateway) || (r.Provider != nil && r.Provider.Refund.ID != in.Refund.ID) {
			return nil, assessments.ErrConflict
		}
		state := "pending"
		switch in.Refund.Status {
		case "processed":
			state = "processed"
		case "failed", "cancelled":
			state = "failed"
		case "pending", "created":
		default:
			return nil, assessments.ErrConflict
		}
		if !assessmentRefundTransition(r.State, state) {
			return nil, assessments.ErrConflict
		}
		r.Revision++
		r.State = state
		r.Provider = &in
		return r, nil
	})
	return err
}
