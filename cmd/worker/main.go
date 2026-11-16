package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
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
	var financial *db.PaymentStore
	var service *checkout.Service
	if cfg.Payments.Configured {
		securityJournal, err := recovery.NewR2Journal(cfg.Identity.Journal)
		if err != nil {
			return fmt.Errorf("initialize security journal: %w", err)
		}
		financialJournal, err := recovery.NewFinancialR2Journal(cfg.Identity.Journal)
		if err != nil {
			return fmt.Errorf("initialize financial journal: %w", err)
		}
		provider, err := payments.NewRazorpay(cfg.Payments.Provider, nil)
		if err != nil {
			return fmt.Errorf("initialize payment provider: %w", err)
		}
		financial = db.NewPaymentStore(pool, db.NewIdentityStore(pool, securityJournal), financialJournal, db.PaymentOptions{MerchantContext: cfg.Payments.Provider.MerchantAccountID + ":" + cfg.Payments.Provider.Mode, KeyID: cfg.Payments.Provider.KeyID, MaximumPaise: cfg.Payments.MaximumPaise})
		service = checkout.NewService(financial, provider)
	}
	handle := func(ctx context.Context, message jobs.Message) error {
		if message.Kind != "payment_reconcile" && message.Kind != "payment_event" {
			return store.HandleJob(ctx, message)
		}
		if !cfg.Payments.Enabled || financial == nil {
			return payments.ErrProviderDisabled
		}
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		ctx, err := financial.BeginPaymentDelivery(ctx, message)
		if err != nil {
			return err
		}
		id := message.OperationKey
		if message.Kind == "payment_event" {
			var err error
			id, err = financial.EventOrder(ctx, id)
			if err != nil {
				return err
			}
		}
		if err := service.Reconcile(ctx, id); err != nil {
			return err
		}
		if message.Kind == "payment_event" {
			if err := financial.CompleteEvent(ctx, message.OperationKey); err != nil {
				return err
			}
		}
		return financial.CompletePaymentDelivery(ctx)
	}
	if err := store.EnqueueCleanup(ctx); err != nil {
		log.Error("maintenance enqueue failed")
		return err
	}
	scheduleDone := make(chan struct{})
	defer func() { stop(); <-scheduleDone }()
	go func() {
		defer close(scheduleDone)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		lastCleanup := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if time.Since(lastCleanup) >= time.Hour {
					if err := store.EnqueueCleanup(ctx); err != nil {
						log.Warn("maintenance enqueue deferred")
					} else {
						lastCleanup = time.Now()
					}
				}
				if financial != nil {
					cycle, cancel := context.WithTimeout(ctx, 30*time.Second)
					if err := financial.ReconcileFinancial(cycle); err != nil {
						log.Warn("financial receipt reconciliation deferred")
					}
					if cfg.Payments.Enabled && financial.CheckHistory(cycle) == nil {
						if err := financial.EnqueueReconciliation(cycle); err != nil {
							log.Warn("payment reconciliation enqueue deferred")
						}
					}
					cancel()
				}
			}
		}
	}()
	log.Info("maintenance worker starting", "payment_reads_configured", cfg.Payments.Enabled)
	return (jobs.Worker{Queue: store, Handle: handle, PollInterval: time.Second, Logger: log}).Run(ctx)
}
