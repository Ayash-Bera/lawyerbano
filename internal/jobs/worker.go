package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

var ErrInvalidContract = errors.New("unsupported job contract")

const MaxDeliveries = 5

type Message struct {
	ID           int64  `json:"-"`
	ReadCount    int    `json:"-"`
	Kind         string `json:"kind"`
	OperationKey string `json:"operation_key"`
}
type Queue interface {
	Next(context.Context) (*Message, error)
	Archive(context.Context, Message) error
	Fail(context.Context, Message, string, bool) error
}
type Worker struct {
	Queue        Queue
	Handle       func(context.Context, Message) error
	PollInterval time.Duration
	Logger       *slog.Logger
	ObserveCycle func(context.Context, time.Time)
}

func (w Worker) Run(ctx context.Context) error {
	if w.Queue == nil || w.Handle == nil || w.PollInterval <= 0 {
		return errors.New("worker requires queue, handler and positive poll interval")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		msg, err := w.Queue.Next(ctx)
		if msg != nil && errors.Is(err, ErrInvalidContract) {
			err = w.Queue.Fail(ctx, *msg, "invalid_contract", true)
		} else if err == nil && msg != nil {
			if msg.ReadCount > MaxDeliveries && msg.Kind != "attachment_scan" {
				err = w.Queue.Fail(ctx, *msg, "retry_exhausted", true)
			} else {
				err = w.Handle(ctx, *msg)
				if ctx.Err() == nil {
					if err == nil {
						err = w.Queue.Archive(ctx, *msg)
					} else {
						err = w.Queue.Fail(ctx, *msg, "handler_failed", msg.ReadCount >= MaxDeliveries)
					}
				}
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && w.Logger != nil {
			w.Logger.WarnContext(ctx, "job attempt deferred", "error_class", "queue_or_handler")
		}
		if err == nil && w.ObserveCycle != nil {
			w.ObserveCycle(ctx, time.Now())
		}
		timer := time.NewTimer(w.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func Decode(id int64, raw []byte) (Message, error) {
	msg := Message{ID: id}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return msg, ErrInvalidContract
	}
	seen := make(map[string]bool, 2)
	for decoder.More() {
		field, err := decoder.Token()
		name, ok := field.(string)
		if err != nil || !ok || seen[name] {
			return msg, ErrInvalidContract
		}
		seen[name] = true
		var target *string
		switch name {
		case "kind":
			target = &msg.Kind
		case "operation_key":
			target = &msg.OperationKey
		default:
			return msg, ErrInvalidContract
		}
		if err := decoder.Decode(target); err != nil {
			return msg, ErrInvalidContract
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || len(seen) != 2 {
		return msg, ErrInvalidContract
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return msg, ErrInvalidContract
	}
	switch msg.Kind {
	case "payment_reconcile", "payment_event", "finance_report", "document_render", "export_csv",
		"live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording", "live_media_prepare",
		"attachment_finalize", "attachment_scan", "notification_project", "live_media_ingest", "certificate_evaluate", "certificate_render":
		id, err := uuid.Parse(msg.OperationKey)
		if err != nil || id == uuid.Nil || id.String() != msg.OperationKey {
			return msg, ErrInvalidContract
		}
		return msg, nil
	}
	if msg.Kind != "prune_rate_windows" || msg.OperationKey == "" || len(msg.OperationKey) > 200 {
		return msg, ErrInvalidContract
	}
	return msg, nil
}
