package db

import (
	"context"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

func (s *Store) State(ctx context.Context) (recovery.State, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (recovery.State, error) {
		var state recovery.State
		if err := tx.QueryRow(ctx, "SELECT epoch,held FROM app.recovery_barrier WHERE singleton=true").Scan(&state.Epoch, &state.Held); err != nil {
			return state, fmt.Errorf("load recovery state: %w", err)
		}
		return state, nil
	})
}
