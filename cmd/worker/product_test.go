package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
)

type productWaitingQueue struct {
	entered chan struct{}
	exited  chan struct{}
}

func (q *productWaitingQueue) Next(ctx context.Context) (*jobs.Message, error) {
	close(q.entered)
	<-ctx.Done()
	close(q.exited)
	return nil, ctx.Err()
}
func (*productWaitingQueue) Archive(context.Context, jobs.Message) error { return nil }
func (*productWaitingQueue) Fail(context.Context, jobs.Message, string, bool) error {
	return nil
}

func TestProductWorkersCancelAndJoin(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	queues := []*productWaitingQueue{{make(chan struct{}), make(chan struct{})}, {make(chan struct{}), make(chan struct{})}}
	workers := make([]jobs.Worker, 0, len(queues))
	for _, queue := range queues {
		workers = append(workers, jobs.Worker{Queue: queue, Handle: func(context.Context, jobs.Message) error { return nil }, PollInterval: time.Millisecond})
	}
	done := make(chan error, 1)
	go func() { done <- runProductWorkers(ctx, workers...) }()
	for _, queue := range queues {
		select {
		case <-queue.entered:
		case <-time.After(time.Second):
			t.Fatal("dedicated worker did not start")
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker group did not stop")
	}
	for _, queue := range queues {
		select {
		case <-queue.exited:
		default:
			t.Fatal("worker outlived group")
		}
	}
}

func TestProductWorkerConfigurationFailureCancelsPeers(t *testing.T) {
	queue := &productWaitingQueue{make(chan struct{}), make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- runProductWorkers(context.Background(), jobs.Worker{Queue: queue, Handle: func(context.Context, jobs.Message) error { return nil }, PollInterval: time.Millisecond}, jobs.Worker{})
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, context.Canceled) {
			t.Fatal("configuration failure lost", err)
		}
	case <-time.After(time.Second):
		t.Fatal("peer outlived configuration failure")
	}
}

func TestNotificationCycleBounds(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		if canceled {
			cancel()
		}
		calls := 0
		want := errors.New("projection held")
		err := cycleNotifications(ctx, func(ctx context.Context, limit int) error {
			calls++
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > 20*time.Second || limit != 100 {
				t.Fatal("unbounded notification synchronization", limit)
			}
			return want
		})
		cancel()
		if canceled && (calls != 0 || !errors.Is(err, context.Canceled)) || !canceled && (calls != 1 || err != want) {
			t.Fatal("synchronization result changed", calls, err)
		}
	}
}
