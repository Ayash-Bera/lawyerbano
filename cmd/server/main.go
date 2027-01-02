package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/attachmentruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/certificatebootstrap"
	"github.com/Ayash-Bera/lawyerbano/internal/certificateruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

const serverWriteTimeout = 25 * time.Second

func main() {
	if err := run(); err != nil {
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
		log.Error("startup migration failed", "error_class", "database_migration")
		return fmt.Errorf("migrate database: %w", err)
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("runtime database unavailable", "error_class", "database_connection")
		return err
	}
	defer pool.Close()
	store := db.NewStore(pool, cfg.RateLimitKey)
	var accounts *api.IdentityOptions
	var passwordEvents http.Handler
	var paymentAPI *api.PaymentOptions
	assessmentAPI := &api.AssessmentOptions{Catalogue: db.NewAssessmentCatalogue(pool, nil), RateLimiter: store, Secure: cfg.Environment == "production"}
	var financeAPI *api.FinanceOptions
	var reportAPI *api.FinanceReportOptions
	var assetAPI *api.FinanceAssetOptions
	var financial *db.PaymentStore
	var scheduleAPI *api.SchedulingOptions
	var liveAPI *api.LiveOptions
	var webhookAPI *api.LiveWebhookOptions
	var liveStore *db.LiveStore
	var discussionAPI *api.DiscussionOptions
	var announcementAPI *api.AnnouncementOptions
	var courseworkAPI *api.CourseworkOptions
	var attachmentAPI *api.AttachmentOptions
	var mediaAPI *api.MediaOptions
	var notificationAPI *api.NotificationOptions
	var followupAPI *api.FollowupOptions
	var teachingAPI *api.TeachingOptions
	var operationsAPI *api.OperationalOptions
	var certificateRuntime *certificateruntime.Runtime
	if cfg.Identity.Enabled {
		journal, err := recovery.NewR2Journal(cfg.Identity.Journal)
		if err != nil {
			return fmt.Errorf("initialize independent journal: %w", err)
		}
		repository := db.NewIdentityStore(pool, journal)
		operationsAPI = newServerOperations(pool, repository)
		passwordEvents, err = newPasswordChangeReceiver(cfg, repository)
		if err != nil {
			return fmt.Errorf("initialize password-change receiver: %w", err)
		}
		provider, err := identity.NewAuth0(ctx, identity.ProviderConfig{Issuer: cfg.Identity.Issuer, ClientID: cfg.Identity.ClientID, ClientSecret: cfg.Identity.ClientSecret, Audience: cfg.Identity.Audience, RedirectURL: cfg.Identity.CallbackURL, ManagementClientID: cfg.Identity.ManagementClientID, ManagementClientSecret: cfg.Identity.ManagementClientSecret, ManagementAudience: cfg.Identity.ManagementAudience}, nil)
		if err != nil {
			return fmt.Errorf("initialize managed provider: %w", err)
		}
		cipher, err := identity.NewTokenCipher(cfg.Identity.TokenKey)
		if err != nil {
			return fmt.Errorf("initialize credential protection: %w", err)
		}
		service, err := identity.NewService(identity.Config{Issuer: cfg.Identity.Issuer, AllowedOrigin: cfg.Identity.FrontendOrigin}, provider, repository, cipher)
		if err != nil {
			return fmt.Errorf("initialize identity service: %w", err)
		}
		accounts = &api.IdentityOptions{Service: service, Accounts: repository, Catalogue: repository, Cookies: identity.CookieConfig{Secure: cfg.Environment == "production"}, FrontendOrigin: cfg.Identity.FrontendOrigin}
		accounts.SetReady(repository.CheckHistory(ctx) == nil)
		var assessmentStore *db.AssessmentStore
		if cfg.Payments.Configured || cfg.Cashfree.Configured {
			financialJournal, err := recovery.NewFinancialR2Journal(cfg.Identity.Journal)
			if err != nil {
				return fmt.Errorf("initialize financial journal: %w", err)
			}
			paymentProvider, err := payments.NewRazorpay(cfg.Payments.Provider, nil)
			if err != nil {
				return fmt.Errorf("initialize payment provider: %w", err)
			}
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
				entries = append(entries, payments.GatewayEntry{Binding: binding, Provider: paymentProvider})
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
			financial = db.NewPaymentStore(pool, repository, financialJournal, options)
			purchaseService := checkout.NewService(financial, paymentProvider)
			assessmentStore = db.NewAssessmentStore(financial, cfg.Environment == "production")
			assessmentAPI.Catalogue = db.NewAssessmentCatalogue(pool, assessmentStore)
			assessmentAPI.Repository = assessmentStore
			assessmentAPI.Resources = assessmentStore
			assessmentAPI.Refunds = assessmentStore
			assessmentAPI.RefundsEnabled = cfg.Finance.Refunds
			assessmentAPI.Invoices = assessmentStore
			assessmentAPI.InvoicesEnabled = cfg.Finance.Assets
			assessmentAPI.Service = assessments.NewGatewayService(assessmentStore, gateways)
			assessmentAPI.PaymentsEnabled = cfg.Payments.Enabled || cfg.Cashfree.Enabled
			assessmentAPI.NewPurchasesDisabled = !cfg.Cashfree.Enabled
			assessmentAPI.CheckoutAvailable = func(provider string) bool {
				return (provider == "cashfree" && cfg.Cashfree.Enabled) || (provider == "" && cfg.Payments.Enabled)
			}
			paymentAPI = &api.PaymentOptions{Enabled: cfg.Payments.Enabled, Repository: financial, Provider: paymentProvider, Service: purchaseService, CashfreeEnabled: cfg.Cashfree.Enabled, CashfreeVerifier: cashfree}
			paymentAPI.SetReady(financial.CheckHistory(ctx) == nil)
			financeAPI = &api.FinanceOptions{Enabled: cfg.Finance.Refunds, Repository: financial, Service: finance.NewRefundService(financial, paymentProvider, purchaseService)}
			reportAPI = &api.FinanceReportOptions{Enabled: cfg.Finance.Reports, Repository: financial}
			assetAPI = &api.FinanceAssetOptions{Enabled: cfg.Finance.Assets, Repository: financial}
			if cfg.Finance.Assets {
				objects, err := finance.NewArtifacts(cfg.Finance.Storage, nil)
				if err != nil {
					return fmt.Errorf("initialize private financial artifacts: %w", err)
				}
				assetAPI.Service = finance.NewDownloadService(financial, objects)
				assessmentAPI.InvoiceObjects = objects
				assessmentStore.SetInvoiceOptions(db.AssessmentInvoiceOptions{ImageID: cfg.Finance.Renderer.ImageID, ManifestSHA256: cfg.Finance.Renderer.ManifestSHA256, AppOrigin: cfg.Identity.FrontendOrigin, DeliveryEnabled: cfg.Announcements.Enabled})
			}
		}
		var liveJournal recovery.EvidenceJournal
		if financial != nil || cfg.Live.Configured {
			liveJournal, err = recovery.NewLiveR2Journal(cfg.Identity.Journal)
			if err != nil {
				return fmt.Errorf("initialize live journal: %w", err)
			}
		}
		if financial != nil {
			discussionAPI = &api.DiscussionOptions{Repository: db.NewDiscussionStore(pool, repository, financial)}
			announcementAPI = &api.AnnouncementOptions{Repository: db.NewAnnouncementStore(pool, repository, financial)}
			notificationAPI = &api.NotificationOptions{Repository: db.NewNotificationStore(pool, repository, financial)}
			followupAPI = &api.FollowupOptions{Repository: db.NewFollowupStore(pool, repository, financial)}
			teachingAPI = &api.TeachingOptions{Repository: db.NewTeachingStore(pool, repository, financial, liveJournal)}
			coursework := db.NewCourseworkStore(pool, repository, financial)
			courseworkAPI = &api.CourseworkOptions{Enabled: true, Repository: coursework}
			resourceStore := db.NewAttachmentStore(pool, coursework, cfg.Attachments.Options.ScanPolicy)
			assessmentStore.SetResourceStore(resourceStore)
			attachments, err := attachmentruntime.New(resourceStore, cfg.Attachments)
			if err != nil {
				return err
			}
			defer attachments.Close()
			attachmentAPI = &api.AttachmentOptions{Enabled: cfg.Attachments.Enabled, DownloadsEnabled: cfg.Attachments.Options.DownloadsEnabled, Service: attachments}
			assessmentAPI.ResourceFiles = attachments
		}
		if cfg.Live.Configured {
			runtime, err := newServerLiveRuntime(cfg.Live, pool, repository, financial, liveJournal)
			if err != nil {
				return fmt.Errorf("initialize live server: %w", err)
			}
			liveStore, scheduleAPI, webhookAPI = runtime.store, runtime.scheduling, runtime.webhooks
			liveAPI = &api.LiveOptions{Enabled: runtime.joining, Repository: runtime.repository}
			if runtime.credentials != nil {
				liveAPI.Credentials = runtime.credentials
			}
		}
		mediaAPI, err = newServerMediaRuntime(cfg.Media, liveStore)
		if err != nil {
			return fmt.Errorf("initialize recording playback: %w", err)
		}
		var closeCertificates func()
		certificateRuntime, closeCertificates, err = certificatebootstrap.New(ctx, cfg, certificateruntime.Dependencies{Pool: pool, Accounts: repository, Payments: financial, Live: liveStore, InboxKey: cfg.Live.InboxEncryptionKey, RateKey: cfg.RateLimitKey, AppOrigins: cfg.AllowedOrigins})
		if err != nil {
			return fmt.Errorf("initialize certificate server: %w", err)
		}
		defer closeCertificates()
		if certificateRuntime != nil && certificateRuntime.ActivationError() != nil {
			log.Warn("certificate registration held", "error_class", "certificate_coverage_unavailable")
		}
		receiptCtx, cancelReceipts := context.WithCancel(ctx)
		var receipts sync.WaitGroup
		receipts.Add(1)
		go func() {
			defer receipts.Done()
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-receiptCtx.Done():
					return
				case <-ticker.C:
					if err := repository.ReconcileApplied(receiptCtx); err != nil && receiptCtx.Err() == nil {
						log.Warn("security receipts remain pending", "error_class", "recovery_unavailable")
					}
					accounts.SetReady(repository.CheckHistory(receiptCtx) == nil)
					if financial != nil {
						if err := financial.ReconcileFinancial(receiptCtx); err != nil && receiptCtx.Err() == nil {
							log.Warn("financial receipts remain pending", "error_class", "recovery_unavailable")
						}
						paymentAPI.SetReady(financial.CheckHistory(receiptCtx) == nil)
					}
					if liveStore != nil && cfg.Live.Webhooks {
						liveCtx, cancelLive := context.WithTimeout(receiptCtx, 20*time.Second)
						err := liveStore.ReconcileLive(liveCtx)
						cancelLive()
						if err != nil && receiptCtx.Err() == nil {
							log.Warn("live receipts remain pending", "error_class", "recovery_unavailable")
						}
					}
				}
			}
		}()
		defer func() { certificateRuntime.Deactivate(); cancelReceipts(); receipts.Wait() }()
	}
	host := "127.0.0.1"
	if cfg.Environment == "production" {
		host = ""
	}
	server := &http.Server{Addr: net.JoinHostPort(host, strconv.Itoa(cfg.Port)), Handler: api.New(api.Options{Catalog: store, Leads: store, Ready: pool.Ping, Origins: cfg.AllowedOrigins, CallbackTrustedProxies: cfg.CallbackTrustedProxies, Logger: log, Identity: accounts, PasswordChange: passwordEvents, Payments: paymentAPI, Assessments: assessmentAPI, Finance: financeAPI, FinanceReports: reportAPI, FinanceAssets: assetAPI, Scheduling: scheduleAPI, Live: liveAPI, LiveWebhooks: webhookAPI, Discussions: discussionAPI, Announcements: announcementAPI, Coursework: courseworkAPI, Attachments: attachmentAPI, Media: mediaAPI, Notifications: notificationAPI, Followup: followupAPI, Teaching: teachingAPI, Operations: operationsAPI, Certificates: certificateRuntime.API()}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: serverWriteTimeout, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	server.Handler, err = api.IsolatedFilesHost(server.Handler, api.IsolatedFilesOptions{Attachments: attachmentAPI, Certificates: certificateRuntime.API(), CertificateOrigin: cfg.Certificates.FilesOrigin, AppOrigins: append(append([]string{}, cfg.AllowedOrigins...), cfg.Identity.FrontendOrigin, cfg.Identity.CallbackURL)})
	if err != nil {
		return fmt.Errorf("initialize isolated file delivery: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	log.Info("public API starting", "port", cfg.Port, "identity_configured", accounts != nil, "payments_configured", paymentAPI != nil, "live_configured", liveAPI != nil)
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("HTTP listener failed")
			return fmt.Errorf("serve HTTP: %w", err)
		}
		return nil
	case <-ctx.Done():
		certificateRuntime.Deactivate()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return fmt.Errorf("shutdown HTTP: %w", err)
		}
		err := <-done
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		log.Info("public API stopped")
		return nil
	}
}
