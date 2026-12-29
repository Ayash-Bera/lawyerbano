package certificateruntime

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
)

type activatedQueue struct{ runtime *Runtime }

func (q activatedQueue) Next(ctx context.Context) (*jobs.Message, error) {
	if err := q.runtime.ActivationError(); err != nil {
		return nil, err
	}
	return q.runtime.store.Next(ctx)
}

func (q activatedQueue) Archive(ctx context.Context, message jobs.Message) error {
	if err := q.runtime.ActivationError(); err != nil {
		return err
	}
	return q.runtime.store.Archive(ctx, message)
}

func (q activatedQueue) Fail(ctx context.Context, message jobs.Message, code string, terminal bool) error {
	if err := q.runtime.ActivationError(); err != nil {
		return err
	}
	return q.runtime.store.Fail(ctx, message, code, terminal)
}
