package db

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) Reconciliation(ctx context.Context, session identity.Session, date string) (finance.Reconciliation, error) {
	if _, _, err := finance.ReportBounds(date); err != nil {
		return finance.Reconciliation{}, err
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.Reconciliation{}, err
	}
	history, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Reconciliation, error) {
		out := finance.Reconciliation{Date: date, Timezone: "Asia/Kolkata", Status: "pending", OperationStatus: "confirmed", Exceptions: []finance.ReportException{}}
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return out, err
		}
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return out, err
		}
		a, err := s.reportActor(ctx, tx, session, false)
		if err != nil {
			return out, err
		}
		ready, err := financialReadCurrent(ctx, tx, history, historyErr == nil)
		if err != nil {
			return out, err
		}
		var id string
		err = tx.QueryRow(ctx, `SELECT request_id FROM app.finance_report_dates WHERE merchant_context=$1 AND report_date=$2::date`, s.options.MerchantContext, date).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			a, err = s.reportActor(ctx, tx, session, false)
			if err != nil {
				return out, err
			}
			out.AllowedActions.Reconcile = ready && a.Role == "super_admin"
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out.ID = &id
		out.Revision = 1
		out.LastOperationID = &id
		var raw []byte
		var last, change string
		err = tx.QueryRow(ctx, `SELECT revision,status,observed_at,exceptions,last_operation_id,change_operation_id FROM app.finance_reports WHERE id=$1`, id).Scan(&out.Revision, &out.Status, &out.ObservedAt, &raw, &last, &change)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		if err == nil {
			out.LastOperationID = &last
			if json.Unmarshal(raw, &out.Exceptions) != nil {
				return out, checkout.ErrRecovery
			}
		}
		available, e := reportDateAvailable(ctx, tx, s.options.MerchantContext, date, "")
		if e != nil && !errors.Is(e, checkout.ErrPending) {
			return out, e
		}
		if e != nil || !ready {
			out.OperationStatus = "pending"
			out.Status = "pending"
			out.ObservedAt = nil
			out.Exceptions = []finance.ReportException{}
		}
		if err != nil && e == nil && available {
			out.Status = "held"
			out.Exceptions = append(out.Exceptions, finance.ReportException{Code: "request_rejected"})
		}
		if change != "" {
			confirmed, e := confirmedReportOperation(ctx, tx, change)
			if e != nil || !confirmed {
				out.OperationStatus = "pending"
				out.Status = "pending"
				out.ObservedAt = nil
				out.Exceptions = []finance.ReportException{}
			}
		}
		if ready && e == nil && available && out.Status == "pending" && out.OperationStatus == "confirmed" {
			out.Status = "held"
			out.Exceptions = append(out.Exceptions, finance.ReportException{Code: "result_rejected"})
		}
		a, err = s.reportActor(ctx, tx, session, false)
		if err != nil {
			return out, err
		}
		out.AllowedActions.Reconcile = ready && e == nil && available && out.OperationStatus == "confirmed" && a.Role == "super_admin"
		return out, nil
	})
}

func validReportPage(limit int, cursor string) bool {
	return limit >= 1 && limit <= 100 && (cursor == "" || canonicalID(cursor))
}
func (s *PaymentStore) Settlements(ctx context.Context, session identity.Session, limit int, cursor string) (finance.SettlementPage, error) {
	if !validReportPage(limit, cursor) {
		return finance.SettlementPage{}, checkout.ErrValidation
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.SettlementPage{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.SettlementPage, error) {
		out := finance.SettlementPage{Settlements: []finance.Settlement{}}
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return out, err
		}
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return out, err
		}
		if _, err := s.reportActor(ctx, tx, session, false); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT s.id,s.provider_snapshot,s.observed_at FROM app.finance_settlements s JOIN app.financial_operations f ON f.id=s.observation_id WHERE s.merchant_context=$1 AND f.state='confirmed' AND ($2='' OR s.id>nullif($2,'')::uuid) ORDER BY s.id LIMIT $3`, s.options.MerchantContext, cursor, limit+1)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var v finance.Settlement
			var data []byte
			if err = rows.Scan(&v.ID, &data, &v.ObservedAt); err != nil {
				rows.Close()
				return out, err
			}
			var p payments.ProviderSettlement
			if json.Unmarshal(data, &p) != nil {
				rows.Close()
				return out, checkout.ErrRecovery
			}
			v.ProviderSettlementID = p.ID
			v.Status = p.Status
			v.BankReference = p.UTR
			v.ReconciliationStatus = "pending"
			fees, tax := strconv.FormatInt(p.FeesPaise, 10), strconv.FormatInt(p.FeeTaxPaise, 10)
			v.FeesPaise = &fees
			v.FeeTaxPaise = &tax
			out.Settlements = append(out.Settlements, v)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(out.Settlements) > limit {
			out.Settlements = out.Settlements[:limit]
			last := out.Settlements[limit-1].ID
			out.NextCursor = &last
		}
		_, err = s.reportActor(ctx, tx, session, false)
		return out, err
	})
}
func loadDispute(ctx context.Context, tx pgx.Tx, id, merchant string, lock bool) (finance.Dispute, bool, error) {
	var d finance.Dispute
	var data []byte
	var changeConfirmed, sourceConfirmed bool
	var lastState string
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF d"
	}
	err := tx.QueryRow(ctx, `SELECT d.id,d.provider_snapshot,d.order_id,d.purchase_consent,d.observed_at,d.revision,d.review_status,d.review_reason,d.access_suspended,d.last_operation_id,c.state='confirmed',s.state='confirmed',l.state FROM app.finance_disputes d JOIN app.financial_operations c ON c.id=d.change_operation_id JOIN app.financial_operations s ON s.id=d.observation_id JOIN app.financial_operations l ON l.id=d.last_operation_id WHERE d.id=$1 AND d.merchant_context=$2`+suffix, id, merchant).Scan(&d.ID, &data, &d.OrderID, &d.Evidence.PurchaseConsent, &d.ObservedAt, &d.Revision, &d.ReviewStatus, &d.ReviewReason, &d.AccessSuspended, &d.LastOperationID, &changeConfirmed, &sourceConfirmed, &lastState)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false, checkout.ErrNotFound
	}
	if err != nil {
		return d, false, err
	}
	if !sourceConfirmed {
		return finance.Dispute{}, false, checkout.ErrPending
	}
	if d.ReviewStatus == "unreviewed" {
		d.ReviewStatus = "open"
	}
	var p payments.ProviderDispute
	if json.Unmarshal(data, &p) != nil {
		return d, false, checkout.ErrRecovery
	}
	d.ProviderDisputeID = p.ID
	d.ProviderPaymentID = p.PaymentID
	d.ProviderStatus = p.Status
	d.ReasonCode = p.ReasonCode
	d.AmountPaise = strconv.FormatInt(p.Total.AmountPaise, 10)
	d.Currency = p.Total.Currency
	d.RespondBy = p.RespondBy
	d.CreatedAt = p.CreatedAt
	d.Evidence.DocumentIDs = []string{}
	d.Evidence.DeliverySummary = "Delivery evidence has not been evaluated."
	d.OperationStatus = "pending"
	ready := changeConfirmed && lastState == "confirmed"
	if ready {
		d.OperationStatus = "confirmed"
	} else if !changeConfirmed {
		d.ReviewStatus = "open"
		d.ReviewReason = nil
		var reason string
		err = tx.QueryRow(ctx, `SELECT r.reason FROM app.finance_dispute_reviews r JOIN app.financial_operations f ON f.id=r.id WHERE r.dispute_id=$1 AND f.state='confirmed' ORDER BY r.revision DESC LIMIT 1`, id).Scan(&reason)
		if err == nil {
			d.ReviewStatus = "reviewed"
			d.ReviewReason = &reason
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return d, false, err
		}
	}
	return d, ready, nil
}
func (s *PaymentStore) Disputes(ctx context.Context, session identity.Session, limit int, cursor string) (finance.DisputePage, error) {
	if !validReportPage(limit, cursor) {
		return finance.DisputePage{}, checkout.ErrValidation
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.DisputePage{}, err
	}
	history, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.DisputePage, error) {
		out := finance.DisputePage{Disputes: []finance.Dispute{}}
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return out, err
		}
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return out, err
		}
		a, err := s.reportActor(ctx, tx, session, false)
		if err != nil {
			return out, err
		}
		ready, err := financialReadCurrent(ctx, tx, history, historyErr == nil)
		if err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT d.id::text FROM app.finance_disputes d JOIN app.financial_operations f ON f.id=d.observation_id WHERE d.merchant_context=$1 AND f.state='confirmed' AND ($2='' OR d.id>nullif($2,'')::uuid) ORDER BY d.id LIMIT $3`, s.options.MerchantContext, cursor, limit+1)
		if err != nil {
			return out, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return out, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			last := ids[limit-1]
			out.NextCursor = &last
		}
		for _, id := range ids {
			d, confirmed, err := loadDispute(ctx, tx, id, s.options.MerchantContext, false)
			if err != nil {
				return out, err
			}
			if err = s.disputeActions(ctx, tx, &d, ready, confirmed, a.Role == "super_admin"); err != nil {
				return out, err
			}
			if !ready {
				d.OperationStatus = "pending"
			}
			out.Disputes = append(out.Disputes, d)
		}
		_, err = s.reportActor(ctx, tx, session, false)
		return out, err
	})
}
func (s *PaymentStore) Dispute(ctx context.Context, session identity.Session, id string) (finance.Dispute, error) {
	if !canonicalID(id) {
		return finance.Dispute{}, checkout.ErrValidation
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.Dispute{}, err
	}
	history, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Dispute, error) {
		var d finance.Dispute
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return d, err
		}
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return d, err
		}
		a, err := s.reportActor(ctx, tx, session, false)
		if err != nil {
			return d, err
		}
		d, confirmed, err := loadDispute(ctx, tx, id, s.options.MerchantContext, false)
		if err != nil {
			return d, err
		}
		ready, err := financialReadCurrent(ctx, tx, history, historyErr == nil)
		if err != nil {
			return d, err
		}
		a, err = s.reportActor(ctx, tx, session, false)
		if err != nil {
			return d, err
		}
		if err = s.disputeActions(ctx, tx, &d, ready, confirmed, a.Role == "super_admin"); err != nil {
			return d, err
		}
		if _, err = s.reportActor(ctx, tx, session, false); err != nil {
			return finance.Dispute{}, err
		}
		if !ready {
			d.OperationStatus = "pending"
		}
		return d, nil
	})
}
func (s *PaymentStore) ReviewDispute(ctx context.Context, session identity.Session, id, op string, in finance.ReasonRequest) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(op) || in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 || finance.ValidateRefundRequest(finance.RequestRefund{Reason: in.Reason}) != nil {
		return finance.Operation{}, checkout.ErrValidation
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.Operation{}, err
	}
	if err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.reportActor(ctx, tx, session, true)
		return err
	}); err != nil {
		return finance.Operation{}, err
	}
	check := func(ctx context.Context, tx pgx.Tx) (finance.Dispute, error) {
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return finance.Dispute{}, err
		}
		if _, err := s.reportActor(ctx, tx, session, true); err != nil {
			return finance.Dispute{}, err
		}
		d, _, err := loadDispute(ctx, tx, id, s.options.MerchantContext, true)
		if err != nil {
			return d, err
		}
		if d.Revision != in.ExpectedRevision {
			return d, checkout.ErrConflict
		}
		var last, change string
		if err = tx.QueryRow(ctx, `SELECT last_operation_id,change_operation_id FROM app.finance_disputes WHERE id=$1`, id).Scan(&last, &change); err != nil {
			return d, err
		}
		ok, err := confirmedReportOperation(ctx, tx, change)
		if err != nil {
			return d, err
		}
		if !ok {
			return d, checkout.ErrConflict
		}
		if last != op {
			if _, err = confirmedReportOperation(ctx, tx, last); err != nil {
				return d, err
			}
		}
		return d, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := check(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'dispute',$2)`, op, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app.finance_disputes SET last_operation_id=$2 WHERE id=$1`, id, op)
		return err
	}
	_, opErr := s.critical(ctx, op, "dispute_review", session.Account.ID, "", struct {
		ID      string
		Request finance.ReasonRequest
	}{id, in}, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		d, err := check(ctx, tx)
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.finance_dispute_reviews(id,dispute_id,actor_id,reason,revision) VALUES($1,$2,$3,$4,$5)`, op, id, session.Account.ID, in.Reason, d.Revision+1); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.finance_disputes SET review_status='reviewed',review_reason=$3,review_actor_id=$4,revision=revision+1,change_operation_id=$2 WHERE id=$1`, id, op, in.Reason, session.Account.ID); err != nil {
			return nil, err
		}
		if _, err = s.reportActor(ctx, tx, session, true); err != nil {
			return nil, err
		}
		audit, err := reportAudit(ctx, tx, session.Account.ID, id, op, "dispute_review", d.Revision+1, in.Reason)
		if err == nil {
			_, err = s.reportActor(ctx, tx, session, true)
		}
		return map[string]any{"dispute_id": id, "revision": d.Revision + 1, "reason": in.Reason, "audit_id": audit}, err
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	out, err := s.reportOperation(ctx, session, op)
	if err != nil {
		return out, err
	}
	return out, opErr
}
