package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
)

func main() {
	if err := run(); err != nil && !errors.Is(err, context.Canceled) {
		os.Exit(1)
	}
}
func run() error {
	log := observability.New(os.Stdout)
	cfg, err := config.Load()
	if err != nil {
		log.Error("configuration rejected", "error_class", "invalid_configuration")
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := db.Migrate(ctx, cfg.MigrationDatabaseURL); err != nil {
		log.Error("startup migration failed")
		return err
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("runtime database unavailable")
		return err
	}
	defer pool.Close()
	store := db.NewStore(pool, cfg.RateLimitKey)
	if err := store.EnqueueCleanup(ctx); err != nil {
		log.Error("maintenance enqueue failed")
		return err
	}
	scheduleDone := make(chan struct{})
	defer func() { stop(); <-scheduleDone }()
	go func() {
		defer close(scheduleDone)
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := store.EnqueueCleanup(ctx); err != nil {
					log.Warn("maintenance enqueue deferred")
				}
			}
		}
	}()
	log.Info("maintenance worker starting", "external_effects", false)
	return (jobs.Worker{Queue: store, Handle: store.HandleJob, PollInterval: time.Second, Logger: log}).Run(ctx)
}
