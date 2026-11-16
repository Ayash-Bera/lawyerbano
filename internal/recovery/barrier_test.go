package recovery

import (
	"context"
	"errors"
	"testing"
)

type stateStore struct {
	state State
	err   error
}

func (s stateStore) State(context.Context) (State, error) { return s.state, s.err }

type journal struct{ err error }

func (j journal) Ready(context.Context) error { return j.err }

func TestBarrierDeniesMissingJournalHeldAndStaleEpoch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		store   StateStore
		journal Journal
		epoch   int64
		want    error
	}{
		{"no independent journal", stateStore{state: State{Epoch: 2}}, nil, 2, ErrUnavailable},
		{"held restore", stateStore{state: State{Held: true, Epoch: 2}}, journal{}, 2, ErrHeld},
		{"old dispatch", stateStore{state: State{Epoch: 3}}, journal{}, 2, ErrStale},
		{"journal outage", stateStore{state: State{Epoch: 2}}, journal{errors.New("offline")}, 2, ErrUnavailable},
		{"matching open epoch", stateStore{state: State{Epoch: 2}}, journal{}, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Gate{Store: tc.store, Journal: tc.journal}.Check(context.Background(), tc.epoch)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
