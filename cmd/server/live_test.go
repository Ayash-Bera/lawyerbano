package main

import (
	"context"
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5/pgxpool"
)

type serverNoJournal struct{}

func (serverNoJournal) Record(context.Context, recovery.Evidence) error {
	panic("unexpected construction I/O")
}
func (serverNoJournal) Verify(context.Context, int64, []recovery.Evidence) error {
	panic("unexpected construction I/O")
}

func TestServerLiveComposition(t *testing.T) {
	if v, err := newServerLiveRuntime(config.Live{}, nil, nil, nil, nil); err != nil || v.store != nil || v.repository != nil || v.scheduling != nil || v.webhooks != nil || v.credentials != nil || v.joining {
		t.Fatal("default live configuration", err)
	}
	pool := &pgxpool.Pool{}
	journal := serverNoJournal{}
	accounts := db.NewIdentityStore(pool, journal)
	payments := db.NewPaymentStore(pool, accounts, journal, db.PaymentOptions{})
	c := config.Live{Configured: true, Provider: live.ZoomConfig{AccountID: "synthetic-account", ClientID: "synthetic-client", ClientSecret: "synthetic-secret"}, SDKKey: "synthetic-key", SDKSecret: "synthetic-secret", WebhookSecret: "synthetic-hook", InboxEncryptionKey: make([]byte, 32)}
	for mask := 0; mask < 8; mask++ {
		c.Webhooks, c.Scheduling, c.Joining = mask&1 != 0, mask&2 != 0, mask&4 != 0
		v, err := newServerLiveRuntime(c, pool, accounts, payments, journal)
		if err != nil || v.store == nil || v.repository == nil || v.repository.LiveStore != v.store || v.scheduling == nil || v.scheduling.Repository != v.repository || v.webhooks == nil || v.webhooks.Repository == nil || v.webhooks.Verifier == nil {
			t.Fatal("configured metadata/intake missing", mask, err)
		}
		if v.webhooks.Enabled != c.Webhooks || v.scheduling.Enabled != (c.Webhooks && c.Scheduling) || v.joining != (c.Webhooks && c.Scheduling && c.Joining) || (v.credentials != nil) != v.joining {
			t.Fatal("release boundary", mask)
		}
		if v.joining {
			if _, err := v.credentials.Redeem(context.Background(), identity.Session{}, "invalid-permit"); !errors.Is(err, live.ErrValidation) {
				t.Fatal("credential service rejected its dependencies", err)
			}
		}
	}
	for _, missing := range []string{"pool", "identity", "payments", "journal", "typed-nil-journal", "inbox", "webhook", "signer", "provider"} {
		p, a, f := pool, accounts, payments
		var j recovery.EvidenceJournal = journal
		bad := c
		switch missing {
		case "pool":
			p = nil
		case "identity":
			a = nil
		case "payments":
			f = nil
		case "journal":
			j = nil
		case "typed-nil-journal":
			j = (*serverNoJournal)(nil)
		case "inbox":
			bad.InboxEncryptionKey = nil
		case "webhook":
			bad.WebhookSecret = ""
		case "signer":
			bad.SDKSecret = ""
		case "provider":
			bad.Provider.ClientSecret = ""
		}
		v, err := newServerLiveRuntime(bad, p, a, f, j)
		if err == nil || v.store != nil || v.repository != nil || v.credentials != nil {
			t.Fatal("incomplete configuration accepted", missing)
		}
	}
}
