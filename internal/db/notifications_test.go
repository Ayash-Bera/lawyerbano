package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func newNotificationFixture(t *testing.T) financeFixture {
	t.Helper()
	f := newFinanceFixture(t)
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_notifications,pgmq.a_lawyerbano_notifications"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.owner.Exec(ctx, "TRUNCATE pgmq.q_lawyerbano_notifications,pgmq.a_lawyerbano_notifications"); err != nil {
			t.Error(err)
		}
	})
	return f
}

func notificationArchiveTrigger(t *testing.T, f financeFixture, name string) {
	t.Helper()
	address, err := url.Parse(os.Getenv("TEST_MIGRATION_DATABASE_URL"))
	if err != nil || address.Hostname() != "127.0.0.1" || address.Path != "/lawyerbano_test" || address.User.Username() != "lawyerbano_owner" {
		t.Fatal("requires isolated disposable database")
	}
	address.User = url.UserPassword("postgres", "local-admin-only")
	admin, err := pgx.Connect(f.ctx, address.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := admin.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	trigger := pgx.Identifier{name}.Sanitize()
	function := pgx.Identifier{"app", name}.Sanitize()
	if _, err := admin.Exec(f.ctx, "CREATE TRIGGER "+trigger+" BEFORE INSERT ON pgmq.a_lawyerbano_notifications FOR EACH ROW EXECUTE FUNCTION "+function+"()"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP TRIGGER "+trigger+" ON pgmq.a_lawyerbano_notifications"); err != nil {
			t.Error(err)
		}
	})
}

func TestDisposableNotificationsPurchaseProjectionAndReplay(t *testing.T) {
	f := newNotificationFixture(t)
	o := f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if err := s.Sync(f.ctx, 100); err != nil {
		t.Fatal("sync", err)
	}
	m, err := s.Next(f.ctx)
	if err != nil || m == nil {
		t.Fatal("queue", m, err)
	}
	if err = s.Project(f.ctx, *m); err != nil {
		t.Fatal("project", err)
	}
	if err = s.Project(f.ctx, *m); err != nil {
		t.Fatal("same delivery replay", err)
	}
	page, err := s.List(f.ctx, f.session, notifications.Query{Limit: 20})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("inbox", page, err)
	}
	item := page.Items[0]
	if item.Title != "Purchase confirmed" || item.Resource.ID != o.Order.ID || item.Resource.Kind != "order" || item.ReadAt != nil {
		t.Fatal("unsafe projection", item)
	}
	foreign := f.actor(t, "student")
	if _, err = s.Get(f.ctx, foreign, item.ID); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("foreign detail", err)
	}
	if _, err = s.List(f.ctx, foreign, notifications.Query{Limit: 20, After: item.ID}); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("foreign cursor", err)
	}
	key := uuid.NewString()
	read, err := s.MarkRead(f.ctx, f.session, item.ID, key)
	if err != nil || read.ReadAt == nil {
		t.Fatal("read", read, err)
	}
	again, err := s.MarkRead(f.ctx, f.session, item.ID, key)
	if err != nil || !again.ReadAt.Equal(*read.ReadAt) {
		t.Fatal("read moved", again, err)
	}
	if err = s.Archive(f.ctx, *m); err != nil {
		t.Fatal("archive", err)
	}
	if err = s.Sync(f.ctx, 100); err != nil {
		t.Fatal("repeat sync", err)
	}
	if next, err := s.Next(f.ctx); err != nil || next != nil {
		t.Fatal("duplicate work", next, err)
	}
}

func TestDisposableNotificationsPreferencesCASAndReplay(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	p, err := s.Preferences(f.ctx, f.session)
	if err != nil || p.Revision != 1 || p.PromotionsInApp || p.PushAvailable {
		t.Fatal("defaults", p, err)
	}
	c := notifications.PreferenceChange{Key: uuid.NewString(), ExpectedRevision: 1, PromotionsInApp: true}
	p, err = s.ChangePreferences(f.ctx, f.session, c)
	if err != nil || p.Revision != 2 || !p.PromotionsInApp {
		t.Fatal("optin", p, err)
	}
	if p2, err := s.ChangePreferences(f.ctx, f.session, c); err != nil || p2 != p {
		t.Fatal("exact replay", p2, err)
	}
	c.PromotionsInApp = false
	if _, err = s.ChangePreferences(f.ctx, f.session, c); !errors.Is(err, notifications.ErrConflict) {
		t.Fatal("changed key body", err)
	}
	c.Key = uuid.NewString()
	if _, err = s.ChangePreferences(f.ctx, f.session, c); !errors.Is(err, notifications.ErrConflict) {
		t.Fatal("stale revision", err)
	}
	c.ExpectedRevision = 2
	if p, err = s.ChangePreferences(f.ctx, f.session, c); err != nil || p.PromotionsInApp {
		t.Fatal("optout", p, err)
	}
}

func TestDisposableNotificationsOwnRateLimit(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	key := sha256.Sum256([]byte("notifications:v1:" + f.session.Account.ID))
	if _, err := f.pool.Exec(f.ctx, "INSERT INTO app.rate_windows(key_hash,window_start,hits) VALUES($1,date_trunc('minute',clock_timestamp()),120)", key[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(f.ctx, f.session, notifications.Query{Limit: 20}); err == nil {
		t.Fatal("rate limit bypassed")
	}
	if _, err := s.Preferences(f.ctx, f.session); err == nil {
		t.Fatal("preferences rate limit bypassed")
	}
}
