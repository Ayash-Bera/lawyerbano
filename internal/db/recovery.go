package db

import (
	"context"
	"fmt"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func (s *Store) State(ctx context.Context) (recovery.State, error) {
	var state recovery.State
	if err := s.pool.QueryRow(ctx, "SELECT epoch,held FROM app.recovery_barrier WHERE singleton=true").Scan(&state.Epoch, &state.Held); err != nil {
		return state, fmt.Errorf("load recovery state: %w", err)
	}
	return state, nil
}
