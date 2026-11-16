package db

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/jackc/pgx/v5"
)

type FinanceTask struct {
	ID, RequestID string
	Done          bool
}

func (s *PaymentStore) EnqueueFinanceTasks(ctx context.Context, reports, assets bool, limit int) error {
	if limit < 1 || limit > 100 {
		return checkout.ErrValidation
	}
	proof, err := s.reportFence(ctx)
	if err != nil {
		return err
	}
	history, err := s.verifiedHistory(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		epoch, revision, err := s.lock(ctx, tx)
		if err != nil {
			return err
		}
		if epoch != history.Epoch || revision != history.Revision {
			return checkout.ErrRecovery
		}
		if err := checkReportFence(ctx, tx, proof); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `WITH candidates AS (
 SELECT 'finance_report'::text AS kind,r.id AS target,r.id AS request
 FROM app.finance_reports r JOIN app.finance_report_requests q ON q.id=r.id
 JOIN app.finance_report_dates d ON d.request_id=r.id AND d.merchant_context=q.merchant_context AND d.report_date=q.report_date
 JOIN app.financial_operations o ON o.id=r.id
 WHERE $1 AND q.merchant_context=$3 AND r.status='pending' AND r.last_operation_id=r.id AND r.change_operation_id=r.id AND o.state='confirmed'
 UNION ALL
 SELECT 'document_render',d.id,d.change_operation_id FROM app.finance_documents d
 JOIN app.checkout_orders c ON c.id=d.order_id JOIN app.document_render_requests r ON r.operation_id=d.change_operation_id AND r.document_id=d.id
 JOIN app.financial_operations o ON o.id=r.operation_id
 WHERE $2 AND c.merchant_context=$3 AND d.status='render_pending' AND d.change_operation_id=d.last_operation_id AND o.state='confirmed'
 UNION ALL
 SELECT 'export_csv',e.id,e.id FROM app.finance_exports e
 JOIN app.finance_export_current_requests c ON c.operation_id=e.id
 JOIN app.financial_operations o ON o.id=e.id
 WHERE $2 AND e.status IN ('queued','running') AND e.last_operation_id=e.id AND o.state='confirmed'
 ) SELECT c.kind,c.target,c.request FROM candidates c
 WHERE NOT EXISTS(SELECT 1 FROM app.finance_job_schedules s WHERE s.kind=c.kind AND s.request_operation_id=c.request)
 ORDER BY c.kind,c.request LIMIT $4`, reports, assets, s.options.MerchantContext, limit)
		if err != nil {
			return err
		}
		type task struct{ Kind, ID, Request string }
		tasks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[task])
		if err != nil {
			return err
		}
		for _, task := range tasks {
			if _, err := tx.Exec(ctx, "SELECT app.enqueue_finance_job($1,$2,$3)", task.Kind, task.ID, task.Request); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *PaymentStore) FinanceTask(ctx context.Context, message jobs.Message) (FinanceTask, error) {
	if !canonicalID(message.OperationKey) || message.ID <= 0 || message.ReadCount <= 0 {
		return FinanceTask{}, checkout.ErrValidation
	}
	history, err := s.verifiedHistory(ctx)
	if err != nil {
		return FinanceTask{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (FinanceTask, error) {
		var task FinanceTask
		epoch, revision, err := s.lock(ctx, tx)
		if err != nil {
			return task, err
		}
		if epoch != history.Epoch || revision != history.Revision {
			return task, checkout.ErrRecovery
		}
		err = tx.QueryRow(ctx, `SELECT target_id,request_operation_id,
 CASE kind
 WHEN 'finance_report' THEN EXISTS(SELECT 1 FROM app.finance_report_observations r JOIN app.financial_operations o ON o.id=r.id WHERE r.request_id=s.request_operation_id AND o.state='confirmed')
 WHEN 'document_render' THEN EXISTS(SELECT 1 FROM app.document_render_results r JOIN app.financial_operations o ON o.id=r.operation_id WHERE r.document_id=s.target_id AND r.request_operation_id=s.request_operation_id AND o.state='confirmed')
 WHEN 'export_csv' THEN EXISTS(SELECT 1 FROM app.finance_export_results r JOIN app.financial_operations o ON o.id=r.operation_id WHERE r.export_id=s.target_id AND o.state='confirmed')
 ELSE false END
 FROM app.finance_job_schedules s WHERE msg_id=$1 AND kind=$2 AND request_operation_id=$3`, message.ID, message.Kind, message.OperationKey).Scan(&task.ID, &task.RequestID, &task.Done)
		if errors.Is(err, pgx.ErrNoRows) {
			return FinanceTask{}, checkout.ErrConflict
		}
		return task, err
	})
}
