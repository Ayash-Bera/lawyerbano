package main

import (
	"context"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5/pgxpool"
)

type liveWorkerRuntime struct {
	store   *db.LiveStore
	media   *db.MediaStore
	handler liveJobHandler
}

func (r *liveWorkerRuntime) configureDiscovery(c config.Media) error {
	if !c.DiscoveryPlanning {
		return nil
	}
	if r.store == nil || !r.handler.intake || c.StreamAccountID == "" || (c.Environment != "development" && c.Environment != "test" && c.Environment != "production") {
		return media.ErrUnavailable
	}
	r.media = db.NewMediaStore(r.store, db.MediaOptions{Environment: c.Environment, StreamAccountID: c.StreamAccountID, DiscoveryPlanning: true})
	r.handler.discovery = true
	r.handler.prepareDiscovery = r.media.PrepareRecordingDiscovery
	return nil
}

func (r liveWorkerRuntime) enqueue(ctx context.Context) error {
	if r.media != nil && r.handler.discovery {
		if err := r.media.EnqueueRecordingDiscovery(ctx, 100); err != nil {
			return err
		}
	}
	return r.store.EnqueueLiveTasks(ctx, r.handler.intake, r.handler.scheduling, r.handler.joining, 100)
}

func newWorkerLiveRuntime(c config.Live, pool *pgxpool.Pool, accounts *db.IdentityStore, payments *db.PaymentStore, journal recovery.EvidenceJournal) (liveWorkerRuntime, error) {
	if !c.Configured {
		return liveWorkerRuntime{}, nil
	}
	if pool == nil || accounts == nil || payments == nil || liveJobMissing(journal) {
		return liveWorkerRuntime{}, live.ErrUnavailable
	}
	cipher, err := identity.NewTokenCipher(c.InboxEncryptionKey)
	if err != nil {
		return liveWorkerRuntime{}, fmt.Errorf("initialize live inbox protection: %w", err)
	}
	store := db.NewLiveStore(pool, accounts, payments, journal, db.LiveOptions{ProviderAccountID: c.Provider.AccountID})
	h := liveJobHandler{store: store, intake: c.Webhooks, scheduling: c.Webhooks && c.Scheduling, joining: c.Webhooks && c.Scheduling && c.Joining}
	if h.intake {
		inbox := db.NewLiveInbox(pool, cipher, c.Provider.AccountID)
		h.event, h.recording = db.NewLiveEventService(store, inbox).Process, store.CheckRecording
	}
	if h.scheduling {
		now := func() time.Time { return time.Now().UTC() }
		provider, err := live.NewZoom(c.Provider, nil)
		if err != nil {
			return liveWorkerRuntime{}, fmt.Errorf("initialize live worker provider: %w", err)
		}
		h.host = scheduling.NewHostService(store, provider).Process
		h.schedule = scheduling.NewService(store, provider, now).Process
		if h.joining {
			h.registration = live.NewRegistrationService(store, provider, now).Process
		}
	}
	return liveWorkerRuntime{store: store, handler: h}, nil
}

func routeLiveJobs(h liveJobHandler, other func(context.Context, jobs.Message) error) func(context.Context, jobs.Message) error {
	return func(ctx context.Context, message jobs.Message) error {
		switch message.Kind {
		case "live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording", "live_media_prepare":
			return h.Handle(ctx, message)
		default:
			return other(ctx, message)
		}
	}
}

func cycleLive(parent context.Context, reconcile, enqueue func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := reconcile(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return enqueue(ctx)
}
