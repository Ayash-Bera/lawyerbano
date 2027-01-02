package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/attachmentruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/certificatebootstrap"
	"github.com/Ayash-Bera/lawyerbano/internal/certificateruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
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
	var accounts *db.IdentityStore
	var financial *db.PaymentStore
	var service *checkout.Service
	var assessmentService *assessments.Service
	financeJobs := financeJobHandler{reports: cfg.Finance.Reports, assets: cfg.Finance.Assets}
	assessmentJobs := assessmentDocumentJobs{}
	if cfg.Payments.Configured || cfg.Cashfree.Configured {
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
		accounts = db.NewIdentityStore(pool, securityJournal)
		cashfree, err := payments.NewCashfree(cfg.Cashfree.Provider, nil)
		if err != nil {
			return fmt.Errorf("initialize cashfree provider: %w", err)
		}
		options := db.PaymentOptions{KeyID: cfg.Payments.Provider.KeyID, MaximumPaise: cfg.Payments.MaximumPaise, RequireAssessmentGateway: true}
		var entries []payments.GatewayEntry
		if cfg.Payments.Configured {
			options.MerchantContext = cfg.Payments.Provider.MerchantAccountID + ":" + cfg.Payments.Provider.Mode
			binding, err := payments.LegacyRazorpayBinding(options.MerchantContext)
			if err != nil {
				return err
			}
			entries = append(entries, payments.GatewayEntry{Binding: binding, Provider: provider})
		}
		if cfg.Cashfree.Configured {
			binding := cfg.Cashfree.Binding()
			options.AssessmentGateway, options.AssessmentMaximumPaise, options.AssessmentEnabled = &binding, cfg.Cashfree.MaximumPaise, cfg.Cashfree.Enabled
			options.GatewayBindings = append(options.GatewayBindings, binding)
			entries = append(entries, payments.GatewayEntry{Binding: binding, Provider: cashfree})
		}
		gateways, err := payments.NewGatewayRegistry(entries...)
		if err != nil {
			return fmt.Errorf("initialize payment routing: %w", err)
		}
		financial = db.NewPaymentStore(pool, accounts, financialJournal, options)
		service = checkout.NewService(financial, provider)
		assessmentStore := db.NewAssessmentStore(financial, cfg.Environment == "production")
		assessmentService = assessments.NewGatewayService(assessmentStore, gateways)
		assessmentJobs.store, assessmentJobs.financial = assessmentStore, financial
		financeJobs.store = financial
		if cfg.Finance.Reports {
			financeJobs.report = finance.NewReportService(financial, provider).Process
		}
		if cfg.Finance.Assets {
			objects, err := finance.NewArtifacts(cfg.Finance.Storage, nil)
			if err != nil {
				return fmt.Errorf("initialize artifact storage: %w", err)
			}
			renderer, err := documentrender.New(cfg.Finance.Renderer)
			if err != nil {
				return fmt.Errorf("initialize document runtime: %w", err)
			}
			financeJobs.export = finance.NewExportService(exportTaskRepository{financial}, objects).Process
			assessmentStore.SetInvoiceOptions(db.AssessmentInvoiceOptions{ImageID: cfg.Finance.Renderer.ImageID, ManifestSHA256: cfg.Finance.Renderer.ManifestSHA256, AppOrigin: cfg.Identity.FrontendOrigin, DeliveryEnabled: cfg.Announcements.Enabled})
			assessmentJobs.documents = finance.NewDocumentService(assessmentStore, renderer, objects, cfg.Finance.Renderer.ImageID, cfg.Finance.Renderer.ManifestSHA256)
			financeJobs.document = func(ctx context.Context, id, request string) error {
				repo := documentTaskRepository{DocumentRepository: financial, id: id, request: request}
				return finance.NewDocumentService(repo, renderer, objects, cfg.Finance.Renderer.ImageID, cfg.Finance.Renderer.ManifestSHA256).Process(ctx, id)
			}
		}
	}
	var liveRuntime liveWorkerRuntime
	if cfg.Live.Configured {
		journal, err := recovery.NewLiveR2Journal(cfg.Identity.Journal)
		if err != nil {
			return fmt.Errorf("initialize live journal: %w", err)
		}
		liveRuntime, err = newWorkerLiveRuntime(cfg.Live, pool, accounts, financial, journal)
		if err != nil {
			return err
		}
	}
	if err := liveRuntime.configureDiscovery(cfg.Media); err != nil {
		return fmt.Errorf("initialize recording discovery planning: %w", err)
	}
	certificateRuntime, closeCertificates, err := certificatebootstrap.New(ctx, cfg, certificateruntime.Dependencies{Pool: pool, Accounts: accounts, Payments: financial, Live: liveRuntime.store, InboxKey: cfg.Live.InboxEncryptionKey, RateKey: cfg.RateLimitKey, AppOrigins: cfg.AllowedOrigins})
	if err != nil {
		return fmt.Errorf("initialize certificate worker: %w", err)
	}
	defer closeCertificates()
	var coursework *db.CourseworkStore
	var notifications *db.NotificationStore
	var announcementDelivery *announcements.Worker
	if accounts != nil && financial != nil {
		coursework = db.NewCourseworkStore(pool, accounts, financial)
		notifications = db.NewNotificationStore(pool, accounts, financial)
	}
	if cfg.Announcements.Enabled {
		sender, err := announcements.NewProvider(cfg.Announcements.Provider, nil)
		if err != nil {
			return err
		}
		announcementDelivery = &announcements.Worker{Repository: db.NewAnnouncementStore(pool, accounts, financial), Sender: sender}
		assessmentJobs.sender = sender
	}
	attachmentService, err := attachmentruntime.New(db.NewAttachmentStore(pool, coursework), cfg.Attachments)
	if err != nil {
		return err
	}
	defer attachmentService.Close()
	operations, err := newWorkerOperations(ctx, cfg.Operations, pool, accounts, log)
	if err != nil {
		return err
	}
	defer operations.stop()
	var observeCycle func(context.Context, time.Time)
	if operations != nil {
		observeCycle = operations.observeCycle
	}
	handle := func(ctx context.Context, message jobs.Message) error {
		if handled, err := assessmentJobs.Handle(ctx, message); handled || err != nil {
			return err
		}
		if message.Kind == "finance_report" || message.Kind == "document_render" || message.Kind == "export_csv" {
			return financeJobs.Handle(ctx, message)
		}
		if message.Kind != "payment_reconcile" && message.Kind != "payment_event" {
			return store.HandleJob(ctx, message)
		}
		if (!cfg.Payments.Enabled && !cfg.Cashfree.Enabled) || financial == nil {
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
		assessmentOrder, err := financial.IsAssessmentOrder(ctx, id)
		if err != nil {
			return err
		}
		if assessmentOrder {
			err = assessmentService.Reconcile(ctx, id)
		} else {
			err = service.Reconcile(ctx, id)
		}
		if err != nil {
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
	defer func() { certificateRuntime.Deactivate(); stop(); <-scheduleDone }()
	go func() {
		defer close(scheduleDone)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		lastCleanup := time.Now()
		lastFinance := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := announcementDelivery.Cycle(ctx); err != nil && ctx.Err() == nil {
					log.Warn("announcement delivery deferred", "error_class", "announcement_delivery")
				}
				if certificateRuntime != nil && certificateRuntime.ActivationError() == nil {
					if err := certificateRuntime.Reconcile(ctx); err != nil && ctx.Err() == nil {
						log.Warn("certificate receipts remain pending", "error_class", "certificate_recovery_unavailable")
					}
				}
				if notifications != nil {
					if err := cycleNotifications(ctx, notifications.Sync); err != nil && ctx.Err() == nil {
						log.Warn("notification synchronization deferred")
					}
				}
				if liveRuntime.handler.intake {
					err := cycleLive(ctx, liveRuntime.store.ReconcileLive, liveRuntime.enqueue)
					if err != nil && ctx.Err() == nil {
						log.Warn("live reconciliation or enqueue deferred")
					}
				}
				if time.Since(lastCleanup) >= time.Hour {
					if err := store.EnqueueCleanup(ctx); err != nil {
						log.Warn("maintenance enqueue deferred")
					} else {
						lastCleanup = time.Now()
					}
				}
				if financial != nil && time.Since(lastFinance) >= time.Minute {
					lastFinance = time.Now()
					cycle, cancel := context.WithTimeout(ctx, 30*time.Second)
					if err := financial.ReconcileFinancial(cycle); err != nil {
						log.Warn("financial receipt reconciliation deferred")
					}
					if (cfg.Payments.Enabled || cfg.Cashfree.Enabled) && financial.CheckHistory(cycle) == nil {
						if err := financial.EnqueueReconciliation(cycle); err != nil {
							log.Warn("payment reconciliation enqueue deferred")
						}
						if cfg.Finance.Assets {
							if assessmentJobs.store != nil {
								if err := assessmentJobs.store.SyncAssessmentDocuments(cycle); err != nil {
									log.Warn("assessment document synchronization deferred")
								}
							}
							if err := financial.SyncDocuments(cycle, 100); err != nil {
								log.Warn("document synchronization deferred")
							}
						}
						if cfg.Finance.Reports || cfg.Finance.Assets {
							if err := financial.EnqueueFinanceTasks(cycle, cfg.Finance.Reports, cfg.Finance.Assets, 100); err != nil {
								log.Warn("finance task enqueue deferred")
							}
						}
					}
					cancel()
				}
			}
		}
	}()
	log.Info("maintenance worker starting", "payment_reads_configured", cfg.Payments.Enabled || cfg.Cashfree.Enabled, "report_reads_configured", cfg.Finance.Reports, "finance_assets_configured", cfg.Finance.Assets)
	queue := db.NewMediaDiscoveryQueue(store, liveRuntime.store, cfg.Live.Webhooks, cfg.Live.Scheduling, cfg.Live.Joining, cfg.Media.DiscoveryPlanning)
	queue = db.NewProductQueue(queue, coursework, attachmentService.Available())
	workers := []jobs.Worker{{Queue: queue, Handle: attachmentruntime.Route(attachmentService, routeLiveJobs(liveRuntime.handler, handle)), PollInterval: time.Second, Logger: log, ObserveCycle: observeCycle}}
	if notifications != nil {
		workers = append(workers, jobs.Worker{Queue: notifications, Handle: notifications.Project, PollInterval: time.Second, Logger: log})
	}
	if certificateRuntime != nil {
		worker, err := certificateRuntime.Worker(log)
		if err != nil {
			log.Warn("certificate worker held", "error_class", "certificate_coverage_unavailable")
		} else {
			workers = append(workers, worker)
		}
	}
	return runProductWorkers(ctx, workers...)
}
