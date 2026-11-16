package recovery

import (
	"context"
	"errors"
	"fmt"
)

var ErrUnavailable = errors.New("independent recovery evidence unavailable")
var ErrHeld = errors.New("recovery barrier held")
var ErrStale = errors.New("recovery epoch changed")

type State struct {
	Epoch int64
	Held  bool
}
type StateStore interface {
	State(context.Context) (State, error)
}
type Journal interface{ Ready(context.Context) error }
type Gate struct {
	Store   StateStore
	Journal Journal
}

// Check is a preflight only. Future dispatch transactions must lock and recheck the epoch.
func (g Gate) Check(ctx context.Context, expectedEpoch int64) error {
	if g.Store == nil || g.Journal == nil {
		return ErrUnavailable
	}
	state, err := g.Store.State(ctx)
	if err != nil {
		return fmt.Errorf("read recovery barrier: %w", errors.Join(ErrUnavailable, err))
	}
	if state.Held {
		return ErrHeld
	}
	if state.Epoch < 1 || expectedEpoch != state.Epoch {
		return ErrStale
	}
	if err := g.Journal.Ready(ctx); err != nil {
		return fmt.Errorf("check independent journal: %w", errors.Join(ErrUnavailable, err))
	}
	return nil
}
