package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type noRuntimeJournal struct{}

func (noRuntimeJournal) Record(context.Context, recovery.Evidence) error {
	panic("unexpected runtime construction I/O")
}
func (noRuntimeJournal) Verify(context.Context, int64, []recovery.Evidence) error {
	panic("unexpected runtime construction I/O")
}

func TestLiveRuntimeRouting(t *testing.T) {
	for _, kind := range []string{"live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording", "live_media_prepare"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			h := routeLiveJobs(liveJobHandler{}, func(context.Context, jobs.Message) error { calls++; return nil })
			err := h(context.Background(), jobs.Message{ID: 1, ReadCount: 1, Kind: kind, OperationKey: uuid.NewString()})
			if !errors.Is(err, live.ErrUnavailable) || calls != 0 {
				t.Fatal("closed live task reached fallback", calls, err)
			}
		})
	}
	for _, kind := range []string{"payment_reconcile", "payment_event", "finance_report", "document_render", "export_csv", "prune_rate_windows"} {
		calls := 0
		want := errors.New("existing task result")
		h := routeLiveJobs(liveJobHandler{}, func(_ context.Context, m jobs.Message) error {
			calls++
			if m.Kind != kind {
				t.Fatal("changed task")
			}
			return want
		})
		if err := h(context.Background(), jobs.Message{Kind: kind}); err != want || calls != 1 {
			t.Fatal("existing task changed", kind, calls, err)
		}
	}
}

func TestLiveRuntimeConstruction(t *testing.T) {
	if v, err := newWorkerLiveRuntime(config.Live{}, nil, nil, nil, nil); err != nil || v.store != nil || v.handler.intake {
		t.Fatal("default runtime", err)
	}
	pool := &pgxpool.Pool{}
	j := noRuntimeJournal{}
	accounts := db.NewIdentityStore(pool, j)
	payments := db.NewPaymentStore(pool, accounts, j, db.PaymentOptions{})
	c := config.Live{Configured: true, Provider: live.ZoomConfig{AccountID: "synthetic-account", ClientID: "synthetic-client", ClientSecret: "synthetic-secret"}, InboxEncryptionKey: make([]byte, 32)}
	for mask := 0; mask < 8; mask++ {
		c.Webhooks, c.Scheduling, c.Joining = mask&1 != 0, mask&2 != 0, mask&4 != 0
		v, err := newWorkerLiveRuntime(c, pool, accounts, payments, j)
		if err != nil || v.store == nil || v.handler.store != v.store {
			t.Fatal("configured runtime missing", mask, err)
		}
		intake, scheduling, joining := c.Webhooks, c.Webhooks && c.Scheduling, c.Webhooks && c.Scheduling && c.Joining
		if v.handler.intake != intake || v.handler.scheduling != scheduling || v.handler.joining != joining || (v.handler.event != nil) != intake || (v.handler.recording != nil) != intake || (v.handler.host != nil) != scheduling || (v.handler.schedule != nil) != scheduling || (v.handler.registration != nil) != joining {
			t.Fatal("runtime release mapping", mask)
		}
		if scheduling {
			if err := v.handler.schedule(context.Background(), "invalid-operation"); !errors.Is(err, live.ErrValidation) {
				t.Errorf("schedule callback rejected its dependencies: mask %d: %v", mask, err)
			}
		}
		if joining {
			if err := v.handler.registration(context.Background(), "invalid-operation"); !errors.Is(err, live.ErrValidation) {
				t.Errorf("registration callback rejected its dependencies: mask %d: %v", mask, err)
			}
		}
	}
	for _, missing := range []string{"pool", "identity", "payments", "journal", "cipher"} {
		p, a, f := pool, accounts, payments
		var evidence recovery.EvidenceJournal = j
		bad := c
		switch missing {
		case "pool":
			p = nil
		case "identity":
			a = nil
		case "payments":
			f = nil
		case "journal":
			evidence = nil
		case "cipher":
			bad.InboxEncryptionKey = nil
		}
		v, err := newWorkerLiveRuntime(bad, p, a, f, evidence)
		if err == nil || v.store != nil {
			t.Fatal("missing runtime dependency accepted", missing)
		}
	}
}

func TestDiscoveryRuntimeComposition(t *testing.T) {
	pool := &pgxpool.Pool{}
	j := noRuntimeJournal{}
	accounts := db.NewIdentityStore(pool, j)
	payments := db.NewPaymentStore(pool, accounts, j, db.PaymentOptions{})
	c := config.Live{Configured: true, Webhooks: true, Provider: live.ZoomConfig{AccountID: "fixture-account"}, InboxEncryptionKey: make([]byte, 32)}
	r, err := newWorkerLiveRuntime(c, pool, accounts, payments, j)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.configureDiscovery(config.Media{}); err != nil || r.media != nil || r.handler.discovery {
		t.Fatal("default discovery enabled", err)
	}
	if err = r.configureDiscovery(config.Media{DiscoveryPlanning: true, Environment: "test", StreamAccountID: "fixture-stream"}); err != nil {
		t.Fatal(err)
	}
	if r.media == nil || r.handler.prepareDiscovery == nil || !r.handler.discovery || r.handler.host != nil || r.handler.schedule != nil || r.handler.registration != nil {
		t.Fatal("planning constructed provider effects")
	}
	if err = r.handler.prepareDiscovery(context.Background(), "invalid"); !errors.Is(err, live.ErrValidation) {
		t.Fatal("production factory callback missing", err)
	}
}

func TestLiveRuntimeCycle(t *testing.T) {
	for _, outcome := range []string{"current", "canceled", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			failure := errors.New("receipt unavailable")
			err := cycleLive(ctx, func(c context.Context) error {
				limit, ok := c.Deadline()
				if !ok || time.Until(limit) > 20*time.Second {
					t.Error("unbounded maintenance")
				}
				if outcome == "canceled" {
					cancel()
				}
				if outcome == "failed" {
					return failure
				}
				return nil
			}, func(c context.Context) error { calls++; return c.Err() })
			if outcome == "current" && (err != nil || calls != 1) || outcome == "canceled" && (!errors.Is(err, context.Canceled) || calls != 0) || outcome == "failed" && (err != failure || calls != 0) {
				t.Fatal("maintenance advanced", outcome, calls, err)
			}
		})
	}
}
