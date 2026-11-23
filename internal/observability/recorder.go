package observability

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

type Sink interface {
	WriteObservation(context.Context, Observation) error
}

var ErrRecorderConfiguration = errors.New("invalid operational recorder configuration")
var ErrRecorderRunning = errors.New("operational recorder already running")

type Recorder struct {
	sink     Sink
	pending  chan Observation
	timeout  time.Duration
	running  atomic.Bool
	accepted atomic.Uint64
	dropped  atomic.Uint64
	failed   atomic.Uint64
}

type RecorderStats struct{ Accepted, Dropped, Failed uint64 }

func NewRecorder(capacity int, timeout time.Duration, sink Sink) (*Recorder, error) {
	if capacity < 1 || capacity > 256 || timeout <= 0 || timeout > 5*time.Second || sink == nil {
		return nil, ErrRecorderConfiguration
	}
	return &Recorder{sink: sink, pending: make(chan Observation, capacity), timeout: timeout}, nil
}

func (r *Recorder) TryObserve(ctx context.Context, o Observation) bool {
	if r == nil {
		return false
	}
	if ctx == nil || ctx.Err() != nil || o.Validate() != nil {
		r.dropped.Add(1)
		return false
	}
	select {
	case r.pending <- o:
		r.accepted.Add(1)
		return true
	default:
		r.dropped.Add(1)
		return false
	}
}

func (r *Recorder) Stats() RecorderStats {
	if r == nil {
		return RecorderStats{}
	}
	return RecorderStats{r.accepted.Load(), r.dropped.Load(), r.failed.Load()}
}

// Run belongs to the process lifecycle. Sinks must honor their context deadline.
func (r *Recorder) Run(ctx context.Context) error {
	if r == nil || ctx == nil {
		return ErrRecorderConfiguration
	}
	if !r.running.CompareAndSwap(false, true) {
		return ErrRecorderRunning
	}
	defer r.running.Store(false)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case o := <-r.pending:
			bounded, cancel := context.WithTimeout(ctx, r.timeout)
			err := r.sink.WriteObservation(bounded, o)
			cancel()
			if err != nil {
				r.failed.Add(1)
			}
		}
	}
}
