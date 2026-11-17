package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func withTx[T any](parent context.Context, pool *pgxpool.Pool, fn func(context.Context, pgx.Tx) (T, error)) (value T, result error) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return value, fmt.Errorf("begin database operation: %w", err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if err := tx.Rollback(cleanup); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			result = errors.Join(result, fmt.Errorf("rollback database operation: %w", err))
		}
	}()
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout='15s'; SET LOCAL lock_timeout='5s'"); err != nil {
		return value, fmt.Errorf("set transaction budgets: %w", err)
	}
	if err = checkLiveDelivery(ctx, tx); err != nil {
		return value, err
	}
	if err = checkPaymentDelivery(ctx, tx); err != nil {
		return value, err
	}
	if err = checkRefundResultDeadline(ctx, tx); err != nil {
		return value, err
	}
	value, err = fn(ctx, tx)
	if err != nil {
		return value, err
	}
	if err = checkLiveDelivery(ctx, tx); err != nil {
		return value, err
	}
	if err = checkPaymentDelivery(ctx, tx); err != nil {
		return value, err
	}
	if err = checkRefundResultDeadline(ctx, tx); err != nil {
		return value, err
	}
	if err := tx.Commit(ctx); err != nil {
		return value, fmt.Errorf("commit database operation: %w", err)
	}
	return value, nil
}

func withTxErr(ctx context.Context, pool *pgxpool.Pool, fn func(context.Context, pgx.Tx) error) error {
	_, err := withTx(ctx, pool, func(ctx context.Context, tx pgx.Tx) (struct{}, error) { return struct{}{}, fn(ctx, tx) })
	return err
}
