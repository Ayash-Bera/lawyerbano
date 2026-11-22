package main

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"golang.org/x/sync/errgroup"
)

func runProductWorkers(parent context.Context, workers ...jobs.Worker) error {
	group, ctx := errgroup.WithContext(parent)
	for _, worker := range workers {
		group.Go(func() error { return worker.Run(ctx) })
	}
	return group.Wait()
}

func cycleNotifications(parent context.Context, sync func(context.Context, int) error) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return sync(ctx, 100)
}
