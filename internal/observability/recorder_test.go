package observability

import (
	"context"
	"errors"
	"testing"
	"time"
)

type sinkFunc func(context.Context, Observation) error

func (f sinkFunc) WriteObservation(ctx context.Context, o Observation) error { return f(ctx, o) }

func TestRecorderSaturationFailureAndCancellation(t *testing.T) {
	entered, release, second := make(chan struct{}), make(chan struct{}), make(chan struct{})
	calls := 0
	r, err := NewRecorder(1, time.Second, sinkFunc(func(ctx context.Context, _ Observation) error {
		calls++
		if calls == 1 {
			close(entered)
			select {
			case <-release:
				return errors.New("private provider response")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		close(second)
		<-ctx.Done()
		return ctx.Err()
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := Observation{Key{WorkerHeartbeat, Main}, 1, time.Now(), true}
	if !r.TryObserve(ctx, o) {
		t.Fatal("initial observation rejected")
	}
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("sink not reached")
	}
	if !r.TryObserve(ctx, o) {
		t.Fatal("buffer not reached")
	}
	if r.TryObserve(ctx, o) {
		t.Fatal("saturated buffer accepted")
	}
	if err := r.Run(ctx); !errors.Is(err, ErrRecorderRunning) {
		t.Fatal("concurrent drain accepted", err)
	}
	close(release)
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Fatal("sink error prevented next observation")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not stop sink")
	}
	if got := r.Stats(); got.Accepted != 2 || got.Dropped != 1 || got.Failed != 2 {
		t.Fatal(got)
	}
	if r.TryObserve(ctx, o) {
		t.Fatal("canceled observation accepted")
	}
}

func TestRecorderSinkDeadlineAndInvalidObservation(t *testing.T) {
	completed := make(chan error, 1)
	r, err := NewRecorder(1, 10*time.Millisecond, sinkFunc(func(ctx context.Context, _ Observation) error { <-ctx.Done(); completed <- ctx.Err(); return ctx.Err() }))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	defer func() { cancel(); <-done }()
	go func() { done <- r.Run(ctx) }()
	if r.TryObserve(ctx, Observation{Key{Signal("contact@invalid"), Main}, 1, time.Now(), true}) {
		t.Fatal("invalid label reached sink")
	}
	r.TryObserve(ctx, Observation{Key{WorkerHeartbeat, Main}, 1, time.Now(), true})
	select {
	case err := <-completed:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("sink deadline absent")
	}
}
