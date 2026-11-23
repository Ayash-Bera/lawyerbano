package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/jackc/pgx/v5/pgxpool"
)

type operationalRepository interface {
	observability.Sink
	QueueObservations(context.Context) ([]observability.Observation, error)
}

type workerOperations struct {
	recorder *observability.Recorder
	cancel   context.CancelFunc
	drain    <-chan struct{}
	sampler  <-chan struct{}
}

func newWorkerOperations(ctx context.Context, options config.Operations, pool *pgxpool.Pool, accounts *db.IdentityStore, logger *slog.Logger) (*workerOperations, error) {
	if pool == nil || accounts == nil {
		return nil, nil
	}
	return startWorkerOperations(ctx, options, db.NewOperationalStore(pool, accounts), logger)
}

func startWorkerOperations(parent context.Context, options config.Operations, repository operationalRepository, logger *slog.Logger) (*workerOperations, error) {
	if parent == nil || options.QueueSampleInterval < time.Second || options.QueueSampleInterval > time.Minute {
		return nil, errors.New("invalid operational sampling configuration")
	}
	recorder, err := observability.NewRecorder(options.RecorderCapacity, options.RecorderTimeout, repository)
	if err != nil {
		return nil, fmt.Errorf("initialize operational recorder: %w", err)
	}
	ctx, cancel := context.WithCancel(parent)
	drain, sampler := make(chan struct{}), make(chan struct{})
	runtime := &workerOperations{recorder: recorder, cancel: cancel, drain: drain, sampler: sampler}
	go func() {
		defer close(drain)
		if err := recorder.Run(ctx); err != nil && ctx.Err() == nil && logger != nil {
			logger.Warn("operational recorder stopped", "error_class", "telemetry_unavailable")
		}
	}()
	go func() {
		defer close(sampler)
		ticker := time.NewTicker(options.QueueSampleInterval)
		defer ticker.Stop()
		sampleOperations(ctx, ticker.C, repository, recorder, logger)
	}()
	return runtime, nil
}

func (o *workerOperations) observeCycle(ctx context.Context, at time.Time) {
	if o != nil {
		o.recorder.TryObserve(ctx, observability.Observation{Key: observability.Key{Signal: observability.WorkerHeartbeat, Component: observability.Main}, Value: 1, ObservedAt: at, Complete: true})
	}
}

func (o *workerOperations) stop() {
	if o != nil {
		o.cancel()
		<-o.drain
		<-o.sampler
	}
}

func sampleOperations(ctx context.Context, ticks <-chan time.Time, repository operationalRepository, recorder *observability.Recorder, logger *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, open := <-ticks:
			if !open {
				return
			}
			if ctx.Err() != nil {
				return
			}
			observations, err := repository.QueueObservations(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				if logger != nil {
					logger.WarnContext(ctx, "operational queue observation unavailable", "error_class", "queue_sample")
				}
				continue
			}
			if len(observations) != 2 || observations[0].Key != (observability.Key{Signal: observability.QueueAge, Component: observability.Main}) || observations[1].Key != (observability.Key{Signal: observability.QueueFailures, Component: observability.Main}) {
				continue
			}
			for _, observation := range observations {
				recorder.TryObserve(ctx, observation)
			}
		}
	}
}
