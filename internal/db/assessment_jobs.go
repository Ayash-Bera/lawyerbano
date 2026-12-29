package db

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) IsAssessmentOrder(ctx context.Context, id string) (bool, error) {
	if !canonicalID(id) {
		return false, checkout.ErrValidation
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var exists bool
		e := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.assessment_orders WHERE id=$1)", id).Scan(&exists)
		return exists, e
	})
}
