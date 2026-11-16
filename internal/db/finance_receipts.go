package db

import (
	"context"
	"encoding/json"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) ReconcileFinancial(ctx context.Context) error {
	if s.journal == nil {
		return checkout.ErrRecovery
	}
	pending, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]financialOperation, error) {
		epoch, _, err := s.lock(ctx, tx)
		if err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE state='applied' OR (state='prepared' AND created_at<clock_timestamp()-interval '2 minutes') ORDER BY created_at LIMIT 20 FOR UPDATE")
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (financialOperation, error) { return scanFinancial(row) })
		if err != nil {
			return nil, err
		}
		for i := range list {
			o := &list[i]
			if o.Epoch != epoch {
				return nil, checkout.ErrRecovery
			}
			if o.State == "prepared" {
				o.Result, _ = json.Marshal(financialResult{Error: "operation_aborted"})
				o.State = "applied"
				if _, err := tx.Exec(ctx, "UPDATE app.financial_operations SET state='applied',result_body=$2 WHERE id=$1 AND state='prepared'", o.ID, o.Result); err != nil {
					return nil, err
				}
				if err := bumpFinance(ctx, tx); err != nil {
					return nil, err
				}
			}
		}
		return list, nil
	})
	if err != nil {
		return err
	}
	for _, o := range pending {
		if err := s.confirm(ctx, o); err != nil {
			return err
		}
	}
	return nil
}
