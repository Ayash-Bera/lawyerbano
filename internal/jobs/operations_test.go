package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type cycleQueue struct {
	next   func(context.Context) (*Message, error)
	settle func(context.Context) error
}

func (q cycleQueue) Next(ctx context.Context) (*Message, error)   { return q.next(ctx) }
func (q cycleQueue) Archive(ctx context.Context, _ Message) error { return q.settle(ctx) }
func (q cycleQueue) Fail(ctx context.Context, _ Message, _ string, _ bool) error {
	return q.settle(ctx)
}

func awaitCycle(t *testing.T, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(time.Second):
		t.Fatal("cycle boundary not reached")
	}
}

func TestOperationsCycleWaitsForSettlement(t *testing.T) {
	for _, stage := range []string{"next", "handle", "archive", "fail"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			entered, release, observed := make(chan struct{}), make(chan struct{}), make(chan struct{}, 2)
			var calls atomic.Int32
			block := func() error {
				close(entered)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			queue := cycleQueue{next: func(context.Context) (*Message, error) {
				if stage == "next" {
					if err := block(); err != nil {
						return nil, err
					}
				}
				return &Message{ID: 1, ReadCount: 1}, nil
			}, settle: func(context.Context) error {
				if stage == "archive" || stage == "fail" {
					return block()
				}
				return nil
			}}
			done := make(chan error, 1)
			go func() {
				done <- (Worker{Queue: queue, PollInterval: time.Millisecond, Handle: func(context.Context, Message) error {
					if stage == "handle" {
						return block()
					}
					if stage == "fail" {
						return errors.New("private handler body")
					}
					return nil
				}, ObserveCycle: func(got context.Context, at time.Time) {
					if got != ctx || at.IsZero() {
						t.Error("cycle lost context or timestamp")
					}
					calls.Add(1)
					observed <- struct{}{}
					cancel()
				}}).Run(ctx)
			}()
			awaitCycle(t, entered)
			select {
			case <-observed:
				t.Fatal("heartbeat preceded settlement")
			case <-time.After(10 * time.Millisecond):
			}
			close(release)
			awaitCycle(t, observed)
			if err := <-done; !errors.Is(err, context.Canceled) || calls.Load() != 1 {
				t.Fatal("cycle did not stop after one observation", err, calls.Load())
			}
		})
	}
}

func TestOperationsCycleErrorsAndCancellation(t *testing.T) {
	for _, mode := range []string{"queue_error", "archive_error", "fail_error", "cancel", "empty", "nil_observer"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			reads, observed := 0, 0
			queue := cycleQueue{next: func(context.Context) (*Message, error) {
				reads++
				if reads == 2 {
					cancel()
					return nil, ctx.Err()
				}
				switch mode {
				case "queue_error":
					return nil, errors.New("queue unavailable")
				case "cancel":
					cancel()
					return nil, nil
				case "empty", "nil_observer":
					return nil, nil
				}
				return &Message{ID: 1, ReadCount: 1}, nil
			}, settle: func(context.Context) error { return errors.New("settlement unavailable") }}
			worker := Worker{Queue: queue, PollInterval: time.Millisecond, Handle: func(context.Context, Message) error {
				if mode == "fail_error" {
					return errors.New("handler failed")
				}
				return nil
			}, ObserveCycle: func(context.Context, time.Time) { observed++ }}
			if mode == "nil_observer" {
				worker.ObserveCycle = nil
			}
			if err := worker.Run(ctx); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			want := 0
			if mode == "empty" {
				want = 1
			}
			if observed != want {
				t.Fatal("unexpected progress after error/cancel", observed)
			}
			if mode != "cancel" && reads != 2 {
				t.Fatal("next cycle not reached")
			}
		})
	}
}

func TestOperationsCycleCancellationAtWait(t *testing.T) {
	for _, stage := range []string{"next", "handle", "archive", "fail"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			entered, done := make(chan struct{}), make(chan struct{})
			observed := make(chan struct{}, 1)
			block := func() error { close(entered); <-ctx.Done(); return ctx.Err() }
			queue := cycleQueue{next: func(context.Context) (*Message, error) {
				if stage == "next" {
					return nil, block()
				}
				return &Message{ID: 1, ReadCount: 1}, nil
			}, settle: func(context.Context) error { return block() }}
			var runErr error
			go func() {
				defer close(done)
				runErr = (Worker{Queue: queue, PollInterval: time.Millisecond, Handle: func(context.Context, Message) error {
					if stage == "handle" {
						return block()
					}
					if stage == "fail" {
						return errors.New("handler failed")
					}
					return nil
				}, ObserveCycle: func(context.Context, time.Time) { observed <- struct{}{} }}).Run(ctx)
			}()
			defer func() { cancel(); awaitCycle(t, done) }()
			awaitCycle(t, entered)
			cancel()
			awaitCycle(t, done)
			if !errors.Is(runErr, context.Canceled) || len(observed) != 0 {
				t.Fatal("cancelled wait emitted progress", runErr)
			}
		})
	}
}
