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
func (q blockingQueue) Fail(context.Context, Message, string, bool) error {
	return errors.New("unexpected failure receipt")
}
func (q blockingQueue) Archive(context.Context, Message) error {
	return errors.New("unexpected archive")
}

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

type retryQueue struct {
	reads    int
	archived []int64
	failed   []string
	terminal bool
	poisoned bool
}

func (q *retryQueue) Next(ctx context.Context) (*Message, error) {
	if q.terminal {
		return &Message{ID: 2, ReadCount: 1, Kind: "prune_rate_windows", OperationKey: "valid"}, nil
	}
	q.reads++
	if q.poisoned {
		msg, err := Decode(1, []byte(`{"kind":"unknown","operation_key":"poison"}`))
		msg.ReadCount = q.reads
		return &msg, err
	}
	return &Message{ID: 1, ReadCount: q.reads, Kind: "prune_rate_windows", OperationKey: "transient"}, nil
}
func (q *retryQueue) Archive(ctx context.Context, msg Message) error {
	q.archived = append(q.archived, msg.ID)
	return nil
}
func (q *retryQueue) Fail(ctx context.Context, msg Message, reason string, terminal bool) error {
	q.failed = append(q.failed, reason)
	q.terminal = terminal
	return nil
}
func TestWorkerRemovesUnknownBeforeValidMessage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	q := &retryQueue{poisoned: true}
	handled := 0
	_ = (Worker{Queue: q, PollInterval: time.Millisecond, Handle: func(ctx context.Context, m Message) error {
		if m.ID != 2 {
			t.Fatal("invalid contract reached handler")
		}
		handled++
		cancel()
		return nil
	}}).Run(ctx)
	if !q.terminal || len(q.failed) != 1 || handled != 1 {
		t.Fatalf("poison blocked valid work: terminal=%v failures=%d handled=%d", q.terminal, len(q.failed), handled)
	}
}
func TestWorkerExhaustsHandlerRetries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	q := &retryQueue{}
	attempts := 0
	_ = (Worker{Queue: q, PollInterval: time.Millisecond, Handle: func(ctx context.Context, m Message) error {
		if m.ID == 2 {
			cancel()
			return nil
		}
		attempts++
		return errors.New("private handler error")
	}}).Run(ctx)
	if !q.terminal || attempts != 5 || len(q.failed) != 5 {
		t.Fatalf("unbounded retries: terminal=%v attempts=%d failures=%d", q.terminal, attempts, len(q.failed))
	}
	for _, reason := range q.failed {
		if reason != "handler_failed" {
			t.Fatalf("unexpected or sensitive failure reason: %q", reason)
		}
	}
}
func TestDecodeCannotReplaceTrustedQueueID(t *testing.T) {
	msg, err := Decode(7, []byte(`{"ID":999,"kind":`))
	if err == nil || msg.ID != 7 {
		t.Fatalf("malformed message lost trusted ID: %+v %v", msg, err)
	}
}

func TestPaymentJobsRequireCanonicalOperationIdentity(t *testing.T) {
	for _, kind := range []string{"payment_event", "payment_reconcile", "finance_report", "document_render", "export_csv"} {
		for _, tc := range []struct {
			key   string
			valid bool
		}{{"00000000-0000-4000-8000-000000000001", true}, {"urn:uuid:00000000-0000-4000-8000-000000000001", false}, {"00000000-0000-0000-0000-000000000000", false}, {"", false}} {
			v, err := Decode(42, []byte(`{"kind":"`+kind+`","operation_key":"`+tc.key+`"}`))
			if (err == nil) != tc.valid || v.ID != 42 {
				t.Fatal("payment message boundary", kind, tc.key, err)
			}
		}
	}
}

func TestLiveJobsRequireCanonicalOperationIdentity(t *testing.T) {
	for _, kind := range []string{"live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording"} {
		for _, key := range []string{"00000000-0000-4000-8000-000000000001", "", "00000000-0000-0000-0000-000000000000", "urn:uuid:00000000-0000-4000-8000-000000000001"} {
			_, err := Decode(42, []byte(`{"kind":"`+kind+`","operation_key":"`+key+`"}`))
			if (err == nil) != (key == "00000000-0000-4000-8000-000000000001") {
				t.Fatal("live message boundary", kind, key, err)
			}
		}
	}
}
