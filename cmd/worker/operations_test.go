package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/jackc/pgx/v5/pgxpool"
)

type operationsRepoFixture struct {
	write  func(context.Context, observability.Observation) error
	sample func(context.Context) ([]observability.Observation, error)
}

func (f operationsRepoFixture) WriteObservation(ctx context.Context, o observability.Observation) error {
	return f.write(ctx, o)
}
func (f operationsRepoFixture) QueueObservations(ctx context.Context) ([]observability.Observation, error) {
	return f.sample(ctx)
}

func awaitOperations(t *testing.T, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(time.Second):
		t.Fatal("operational boundary not reached")
	}
}

type operationsQueueFixture struct {
	next    func(context.Context) (*jobs.Message, error)
	archive func(context.Context, jobs.Message) error
}

func (q operationsQueueFixture) Next(ctx context.Context) (*jobs.Message, error) { return q.next(ctx) }
func (q operationsQueueFixture) Archive(ctx context.Context, message jobs.Message) error {
	return q.archive(ctx, message)
}
func (q operationsQueueFixture) Fail(context.Context, jobs.Message, string, bool) error {
	return errors.New("unexpected job failure")
}

func TestOperationsWorkerSaturationDoesNotBlockJobs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entered, release, second := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var writes atomic.Int32
	repo := operationsRepoFixture{write: func(ctx context.Context, o observability.Observation) error {
		if o.Key != (observability.Key{Signal: observability.WorkerHeartbeat, Component: observability.Main}) || o.Value != 1 || !o.Complete {
			t.Error("unexpected worker telemetry")
		}
		if writes.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
				return errors.New("private sink error")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		close(second)
		<-ctx.Done()
		return ctx.Err()
	}, sample: func(context.Context) ([]observability.Observation, error) {
		return nil, errors.New("unexpected sample")
	}}
	runtime, err := startWorkerOperations(ctx, config.Operations{RecorderCapacity: 1, RecorderTimeout: time.Second, QueueSampleInterval: time.Minute}, repo, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.stop()
	workerCtx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	reads, handled, archived, cycles := 0, 0, 0, 0
	queue := operationsQueueFixture{next: func(ctx context.Context) (*jobs.Message, error) {
		reads++
		if reads == 2 {
			select {
			case <-entered:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &jobs.Message{ID: int64(reads), ReadCount: 1, OperationKey: "private-operation"}, nil
	}, archive: func(context.Context, jobs.Message) error { archived++; return nil }}
	err = (jobs.Worker{Queue: queue, PollInterval: time.Millisecond, Handle: func(context.Context, jobs.Message) error { handled++; return nil }, ObserveCycle: func(ctx context.Context, at time.Time) {
		runtime.observeCycle(ctx, at)
		cycles++
		if cycles == 3 {
			stopWorker()
		}
	}}).Run(workerCtx)
	if !errors.Is(err, context.Canceled) || handled != 3 || archived != 3 {
		t.Fatal("telemetry changed successful jobs", err, handled, archived)
	}
	if stats := runtime.recorder.Stats(); stats.Accepted != 2 || stats.Dropped != 1 {
		t.Fatal("saturation was not reached", stats)
	}
	close(release)
	awaitOperations(t, second)
	runtime.stop()
	if stats := runtime.recorder.Stats(); stats.Failed != 2 {
		t.Fatal("sink failure/cancellation not retained", stats)
	}
}

func TestOperationsSamplerPreservesEvidenceAndCancels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	observed := make(chan observability.Observation, 4)
	failure, blocked := make(chan struct{}), make(chan struct{})
	at := time.Now().Add(-time.Minute).UTC()
	samples := []observability.Observation{
		{Key: observability.Key{Signal: observability.QueueAge, Component: observability.Main}, Value: 40, ObservedAt: at, Complete: false},
		{Key: observability.Key{Signal: observability.QueueFailures, Component: observability.Main}, Value: 2, ObservedAt: at, Complete: false},
	}
	reads := 0
	repo := operationsRepoFixture{write: func(_ context.Context, o observability.Observation) error { observed <- o; return nil }, sample: func(ctx context.Context) ([]observability.Observation, error) {
		reads++
		switch reads {
		case 1:
			return samples, nil
		case 2:
			close(failure)
			return nil, errors.New("private provider body")
		default:
			close(blocked)
			<-ctx.Done()
			return samples, nil
		}
	}}
	recorder, err := observability.NewRecorder(4, time.Second, repo)
	if err != nil {
		t.Fatal(err)
	}
	drain, sampler := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(drain)
		if err := recorder.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	ticks := make(chan time.Time)
	go func() { defer close(sampler); sampleOperations(ctx, ticks, repo, recorder, nil) }()
	defer func() { cancel(); awaitOperations(t, sampler); awaitOperations(t, drain) }()
	ticks <- time.Now()
	for _, want := range samples {
		select {
		case got := <-observed:
			if got != want {
				t.Fatal("database evidence changed", got, want)
			}
		case <-ctx.Done():
			t.Fatal("successful sample not written")
		}
	}
	ticks <- time.Now()
	awaitOperations(t, failure)
	ticks <- time.Now()
	awaitOperations(t, blocked)
	if len(observed) != 0 {
		t.Fatal("failed query emitted a fresh sample")
	}
	cancel()
	awaitOperations(t, sampler)
	awaitOperations(t, drain)
	if len(observed) != 0 || recorder.Stats().Accepted != 2 {
		t.Fatal("cancelled query emitted observations", recorder.Stats())
	}
}

func TestOperationsLifecycleMissingGraphAndJoin(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	options := config.Operations{RecorderCapacity: 1, RecorderTimeout: time.Second, QueueSampleInterval: time.Minute}
	pool := &pgxpool.Pool{}
	accounts := db.NewIdentityStore(pool, nil)
	for _, pair := range []struct {
		pool     *pgxpool.Pool
		accounts *db.IdentityStore
	}{{nil, accounts}, {pool, nil}} {
		runtime, err := newWorkerOperations(ctx, options, pair.pool, pair.accounts, nil)
		if err != nil || runtime != nil {
			t.Fatal("missing graph started telemetry", err)
		}
		runtime.stop()
	}
	runtime, err := newWorkerOperations(ctx, options, pool, accounts, nil)
	if err != nil || runtime == nil {
		t.Fatal("configured graph unavailable", err)
	}
	runtime.stop()
	awaitOperations(t, runtime.drain)
	awaitOperations(t, runtime.sampler)
	if runtime.recorder.Stats().Accepted != 0 {
		t.Fatal("constructor fabricated telemetry")
	}
}
