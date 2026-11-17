package main

import (
	"fmt"
	"reflect"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5/pgxpool"
)

type serverLiveRuntime struct {
	store       *db.LiveStore
	repository  *db.LiveRepository
	credentials *live.JoinService
	scheduling  *api.SchedulingOptions
	webhooks    *api.LiveWebhookOptions
	joining     bool
}

func newServerLiveRuntime(c config.Live, pool *pgxpool.Pool, accounts *db.IdentityStore, payments *db.PaymentStore, journal recovery.EvidenceJournal) (serverLiveRuntime, error) {
	if !c.Configured {
		return serverLiveRuntime{}, nil
	}
	if pool == nil || accounts == nil || payments == nil || journal == nil {
		return serverLiveRuntime{}, live.ErrUnavailable
	}
	v := reflect.ValueOf(journal)
	if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil() {
		return serverLiveRuntime{}, live.ErrUnavailable
	}
	cipher, err := identity.NewTokenCipher(c.InboxEncryptionKey)
	if err != nil {
		return serverLiveRuntime{}, fmt.Errorf("initialize live inbox protection: %w", err)
	}
	verifier, err := live.NewWebhookVerifier(c.WebhookSecret, c.Provider.AccountID)
	if err != nil {
		return serverLiveRuntime{}, fmt.Errorf("initialize live webhook verifier: %w", err)
	}
	store := db.NewLiveStore(pool, accounts, payments, journal, db.LiveOptions{ProviderAccountID: c.Provider.AccountID})
	repository := db.NewLiveRepository(store)
	runtime := serverLiveRuntime{
		store: store, repository: repository,
		scheduling: &api.SchedulingOptions{Enabled: c.Webhooks && c.Scheduling, Repository: repository},
		webhooks:   &api.LiveWebhookOptions{Enabled: c.Webhooks, Verifier: verifier, Repository: db.NewLiveInbox(pool, cipher, c.Provider.AccountID)},
		joining:    c.Webhooks && c.Scheduling && c.Joining,
	}
	if runtime.joining {
		provider, err := live.NewZoom(c.Provider, nil)
		if err != nil {
			return serverLiveRuntime{}, fmt.Errorf("initialize live credential provider: %w", err)
		}
		signer, err := live.NewSDKSigner(c.SDKKey, c.SDKSecret)
		if err != nil {
			return serverLiveRuntime{}, fmt.Errorf("initialize live SDK signer: %w", err)
		}
		runtime.credentials = live.NewJoinService(store, provider, signer, func() time.Time { return time.Now().UTC() })
	}
	return runtime, nil
}
