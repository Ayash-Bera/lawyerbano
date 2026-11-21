package main

import (
	"context"
	"reflect"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

type liveJobStore interface {
	BeginLiveDelivery(context.Context, jobs.Message) (context.Context, error)
	CompleteLiveDelivery(context.Context) error
	PrepareRegistration(context.Context, string) (string, error)
}

type liveJobHandler struct {
	store                                          liveJobStore
	intake, scheduling, joining                    bool
	discovery                                      bool
	event, host, schedule, registration, recording func(context.Context, string) error
	prepareDiscovery                               func(context.Context, string) error
}

func (h liveJobHandler) Handle(parent context.Context, message jobs.Message) error {
	if liveJobMissing(parent) {
		return jobs.ErrInvalidContract
	}
	if err := parent.Err(); err != nil {
		return err
	}
	if message.ID <= 0 || message.ReadCount < 1 || message.ReadCount > jobs.MaxDeliveries || !liveJobID(message.OperationKey) {
		return jobs.ErrInvalidContract
	}
	var process func(context.Context, string) error
	enabled := h.intake
	switch message.Kind {
	case "live_webhook":
		process = h.event
	case "live_host":
		process, enabled = h.host, enabled && h.scheduling
	case "live_schedule":
		process, enabled = h.schedule, enabled && h.scheduling
	case "live_registration", "live_permit_registration":
		process, enabled = h.registration, enabled && h.scheduling && h.joining
	case "live_recording":
		process = h.recording
	case "live_media_prepare":
		process, enabled = h.prepareDiscovery, enabled && h.discovery
	default:
		return jobs.ErrInvalidContract
	}
	if !enabled || liveJobMissing(h.store) || process == nil {
		return live.ErrUnavailable
	}
	bounded, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	marker := new(byte)
	bounded = context.WithValue(bounded, liveDeliveryContextKey{}, marker)
	if err := liveJobCanceled(parent, bounded); err != nil {
		return err
	}
	delivery, err := h.store.BeginLiveDelivery(bounded, message)
	if canceled := liveJobCanceled(parent, bounded, delivery); canceled != nil {
		return canceled
	}
	if err != nil {
		return liveDeliveryError{stage: "begin", cause: err}
	}
	if liveJobMissing(delivery) {
		return live.ErrUnavailable
	}
	limit, _ := bounded.Deadline()
	deadline, ok := delivery.Deadline()
	if !ok || deadline.After(limit) || delivery.Value(liveDeliveryContextKey{}) != marker {
		return live.ErrUnavailable
	}
	key := message.OperationKey
	if message.Kind == "live_permit_registration" {
		if err := liveJobCanceled(parent, bounded, delivery); err != nil {
			return err
		}
		key, err = h.store.PrepareRegistration(delivery, key)
		if canceled := liveJobCanceled(parent, bounded, delivery); canceled != nil {
			return canceled
		}
		if err != nil {
			return liveDeliveryError{stage: "prepare", cause: err}
		}
		if key != "" && !liveJobID(key) {
			return jobs.ErrInvalidContract
		}
	}
	if key != "" {
		if err := liveJobCanceled(parent, bounded, delivery); err != nil {
			return err
		}
		err = process(delivery, key)
		if canceled := liveJobCanceled(parent, bounded, delivery); canceled != nil {
			return canceled
		}
		if err != nil {
			return liveDeliveryError{stage: "process", cause: err}
		}
	}
	if err := liveJobCanceled(parent, bounded, delivery); err != nil {
		return err
	}
	err = h.store.CompleteLiveDelivery(delivery)
	if canceled := liveJobCanceled(parent, bounded, delivery); canceled != nil {
		return canceled
	}
	if err != nil {
		return liveDeliveryError{stage: "complete", cause: err}
	}
	return nil
}

type liveDeliveryContextKey struct{}

type liveDeliveryError struct {
	stage string
	cause error
}

func (e liveDeliveryError) Error() string { return "live delivery " + e.stage + " failed" }
func (e liveDeliveryError) Unwrap() error { return e.cause }

func liveJobID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func liveJobMissing(value any) bool {
	if value == nil {
		return true
	}
	switch reflect.ValueOf(value).Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflect.ValueOf(value).IsNil()
	default:
		return false
	}
}

func liveJobCanceled(contexts ...context.Context) error {
	for _, ctx := range contexts {
		if !liveJobMissing(ctx) {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
	}
	return nil
}
