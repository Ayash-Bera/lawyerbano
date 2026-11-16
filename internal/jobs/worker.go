package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

type Message struct {
	ID           int64
	Kind         string `json:"kind"`
	OperationKey string `json:"operation_key"`
}
type Queue interface {
	Next(context.Context) (*Message, error)
	Archive(context.Context, int64) error
}
type Worker struct {
	Queue        Queue
	Handle       func(context.Context, Message) error
	PollInterval time.Duration
	Logger       *slog.Logger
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
		if err == nil && msg != nil {
			err = w.Handle(ctx, *msg)
			if err == nil {
				err = w.Queue.Archive(ctx, msg.ID)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && w.Logger != nil {
			w.Logger.WarnContext(ctx, "job attempt deferred", "error_class", "queue_or_handler")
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
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return msg, fmt.Errorf("decode job: %w", err)
	}
	msg.ID = id
	if msg.Kind != "prune_rate_windows" || msg.OperationKey == "" || len(msg.OperationKey) > 200 {
		return msg, errors.New("unsupported job contract")
	}
	return msg, nil
}
