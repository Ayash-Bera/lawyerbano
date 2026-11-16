package jobs

import (
	"context"
	"errors"
	"testing"
	"time"
)

type blockingQueue struct{ started chan struct{} }

func (q blockingQueue) Next(ctx context.Context) (*Message, error) {
	close(q.started)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (q blockingQueue) Archive(context.Context, int64) error { return errors.New("unexpected archive") }

func TestWorkerCancellationStopsBlockedRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	q := blockingQueue{make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- Worker{Queue: q, Handle: func(context.Context, Message) error { return nil }, PollInterval: time.Millisecond}.Run(ctx)
	}()
	<-q.started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker ignored cancellation")
	}
}

func TestWorkerRejectsUnconfiguredHandler(t *testing.T) {
	if err := (Worker{}).Run(context.Background()); err == nil {
		t.Fatal("worker accepted missing dependencies")
	}
}
