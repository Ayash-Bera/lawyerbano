package db

import (
	"context"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/jackc/pgx/v5"
)

type paymentDeliveryKey struct{}

func (s *PaymentStore) BeginPaymentDelivery(ctx context.Context, msg jobs.Message) (context.Context, error) {
	err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		if err := tx.QueryRow(ctx, "SELECT app.claim_payment_delivery($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&claimed); err != nil {
			return err
		}
		if !claimed {
			return ErrStaleAttempt
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, paymentDeliveryKey{}, msg), nil
}

func checkPaymentDelivery(ctx context.Context, tx pgx.Tx) error {
	msg, ok := ctx.Value(paymentDeliveryKey{}).(jobs.Message)
	if !ok {
		return nil
	}
	var current bool
	if err := tx.QueryRow(ctx, "SELECT app.check_payment_delivery($1,$2)", msg.ID, msg.ReadCount).Scan(&current); err != nil {
		return err
	}
	if !current {
		return ErrStaleAttempt
	}
	return nil
}

func (s *PaymentStore) CompletePaymentDelivery(ctx context.Context) error {
	msg, ok := ctx.Value(paymentDeliveryKey{}).(jobs.Message)
	if !ok {
		return ErrStaleAttempt
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "UPDATE app.job_attempts SET completed_at=clock_timestamp() WHERE operation_key=$1 AND revision=$2", "payment-delivery:"+strconv.FormatInt(msg.ID, 10), msg.ReadCount)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrStaleAttempt
		}
		return nil
	})
}
