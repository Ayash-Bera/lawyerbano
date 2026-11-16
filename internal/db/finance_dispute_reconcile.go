package db

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func disputeReportDate(d finance.Dispute) (string, error) {
	z, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		return "", err
	}
	date := d.CreatedAt.In(z).Format("2006-01-02")
	_, _, err = finance.ReportBounds(date)
	return date, err
}

func (s *PaymentStore) QueueDisputeReconciliation(ctx context.Context, session identity.Session, id, key string, in finance.RevisionRequest) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(key) || in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 {
		return finance.Operation{}, checkout.ErrValidation
	}
	fence, err := s.verifyDocumentFence(ctx, key, true, true)
	if err != nil {
		return finance.Operation{}, err
	}
	before, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Dispute, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return finance.Dispute{}, err
		}
		if err := checkDocumentFence(ctx, tx, fence, true); err != nil {
			return finance.Dispute{}, err
		}
		if _, err := s.reportActor(ctx, tx, session, true); err != nil {
			return finance.Dispute{}, err
		}
		d, _, err := loadDispute(ctx, tx, id, s.options.MerchantContext, false)
		return d, err
	})
	if err != nil {
		return finance.Operation{}, err
	}
	date, err := disputeReportDate(before)
	if err != nil {
		return finance.Operation{}, err
	}
	check := func(ctx context.Context, tx pgx.Tx) error {
		if _, err := s.reportActor(ctx, tx, session, true); err != nil {
			return err
		}
		d, _, err := loadDispute(ctx, tx, id, s.options.MerchantContext, true)
		if err != nil {
			return err
		}
		if d.Revision != in.ExpectedRevision || !d.CreatedAt.Equal(before.CreatedAt) || d.ProviderDisputeID != before.ProviderDisputeID {
			return checkout.ErrConflict
		}
		var last, change string
		if err = tx.QueryRow(ctx, "SELECT last_operation_id,change_operation_id FROM app.finance_disputes WHERE id=$1", id).Scan(&last, &change); err != nil {
			return err
		}
		ok, err := confirmedReportOperation(ctx, tx, change)
		if err != nil {
			return err
		}
		if !ok {
			return checkout.ErrRecovery
		}
		if last != key {
			if _, err = confirmedReportOperation(ctx, tx, last); err != nil {
				return err
			}
		}
		available, err := reportDateAvailable(ctx, tx, s.options.MerchantContext, date, key)
		if err != nil {
			return err
		}
		if !available {
			return checkout.ErrConflict
		}
		return nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := check(ctx, tx); err != nil {
			return err
		}
		var issuer, subject, reset string
		if err := tx.QueryRow(ctx, `SELECT a.provider_issuer,a.provider_subject,s.password_reset FROM app.accounts a JOIN app.identity_security s ON (s.issuer,s.subject)=(a.provider_issuer,a.provider_subject) WHERE a.id=$1`, session.Account.ID).Scan(&issuer, &subject, &reset); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_report_requests(id,actor_id,merchant_context,report_date,epoch,provider_issuer,provider_subject,password_reset) VALUES($1,$2,$3,$4::date,$5,$6,$7,$8)`, key, session.Account.ID, s.options.MerchantContext, date, fence.Epoch, issuer, subject, reset); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'dispute',$2)`, key, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_report_dates(merchant_context,report_date,request_id) VALUES($1,$2::date,$3) ON CONFLICT(merchant_context,report_date) DO UPDATE SET request_id=excluded.request_id`, s.options.MerchantContext, date, key); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE app.finance_disputes SET last_operation_id=$2 WHERE id=$1", id, key)
		return err
	}
	payload := struct {
		DisputeID string `json:"dispute_id"`
		Date      string `json:"date"`
		Merchant  string `json:"merchant_context"`
		Revision  uint64 `json:"expected_revision"`
	}{id, date, s.options.MerchantContext, in.ExpectedRevision}
	_, opErr := s.documentCritical(ctx, key, "dispute_reconcile", session.Account.ID, "", payload, reserve, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := check(ctx, tx); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_reports(id,status,change_operation_id,last_operation_id) VALUES($1,'pending',$1,$1)`, key); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.finance_disputes SET change_operation_id=$2,revision=revision+1 WHERE id=$1", id, key); err != nil {
			return nil, err
		}
		audit, err := reportAudit(ctx, tx, session.Account.ID, id, key, "dispute_reconcile", in.ExpectedRevision+1, "")
		if err == nil {
			_, err = s.reportActor(ctx, tx, session, true)
		}
		return map[string]any{"dispute_id": id, "report_id": key, "date": date, "revision": in.ExpectedRevision + 1, "audit_id": audit}, err
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	out, err := s.FinanceOperation(ctx, session, key)
	if err != nil {
		return finance.Operation{}, err
	}
	return out, opErr
}

func (s *PaymentStore) disputeActions(ctx context.Context, tx pgx.Tx, d *finance.Dispute, ready, confirmed, superAdmin bool) error {
	d.AllowedActions = finance.DisputeActions{}
	if !ready || !confirmed || d.OperationStatus != "confirmed" || !superAdmin {
		return nil
	}
	d.AllowedActions.Review = true
	date, err := disputeReportDate(*d)
	if err != nil {
		return err
	}
	available, err := reportDateAvailable(ctx, tx, s.options.MerchantContext, date, "")
	if err != nil && !errors.Is(err, checkout.ErrPending) {
		return err
	}
	d.AllowedActions.Reconcile = err == nil && available
	if d.OrderID == nil {
		return nil
	}
	o, err := loadOrder(ctx, tx, *d.OrderID, false)
	if err != nil {
		return err
	}
	if !o.Confirmed || !o.State.Financial.Captured || o.State.Financial.CapturedPaymentID != d.ProviderPaymentID {
		return nil
	}
	var enrolled bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.purchase_enrollments e JOIN app.financial_operations f ON f.id=e.change_operation_id WHERE e.order_id=$1 AND e.payment_id=$2 AND f.state='confirmed')`, *d.OrderID, d.ProviderPaymentID).Scan(&enrolled); err != nil {
		return err
	}
	d.AllowedActions.Suspend = enrolled && !d.AccessSuspended
	d.AllowedActions.ReleaseSuspension = enrolled && d.AccessSuspended
	return nil
}
