package db_test

import (
	"errors"
	"os"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
)

func notificationPublish(t *testing.T, f financeFixture, category string) string {
	t.Helper()
	author := f.actor(t, "super_admin")
	store := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := store.Change(f.ctx, author, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Private title", Body: "Private original body"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := store.Change(f.ctx, author, announcements.Change{Kind: "publish", Key: uuid.NewString(), ID: draft.ID, Scope: scope, ExpectedRevision: 1, Category: category})
	if err != nil {
		t.Fatal(err)
	}
	return result.Publication.EventID
}
func notificationDrain(t *testing.T, f financeFixture, s *db.NotificationStore) {
	t.Helper()
	if err := s.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		m, err := s.Next(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if m == nil {
			return
		}
		if err = s.Project(f.ctx, *m); err != nil {
			t.Fatal(err)
		}
		if err = s.Archive(f.ctx, *m); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("unbounded queue")
}
func TestDisposableNotificationsAnnouncementOriginalRecipient(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	event := notificationPublish(t, f, "operational")
	outsider := f.actor(t, "student")
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	notificationDrain(t, f, s)
	page, err := s.List(f.ctx, f.session, notifications.Query{Limit: 20})
	if err != nil || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	id, _ := notifications.Identity(notifications.AnnouncementPublication, event, f.session.Account.ID)
	item, err := s.Get(f.ctx, f.session, id)
	if err != nil || item.Title != "New announcement" || item.Resource.ID != event || item.Category != notifications.Operational {
		t.Fatal(item, err)
	}
	if _, err = s.Get(f.ctx, outsider, id); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("foreign recipient", err)
	}
	var state string
	if err = f.pool.QueryRow(f.ctx, "SELECT state FROM app.announcement_outbox WHERE event_id=$1", event).Scan(&state); err != nil || state != "pending_delivery" {
		t.Fatal("producer changed", state, err)
	}
}
func TestDisposableNotificationsAnnouncementConsentAndCap(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	first := notificationPublish(t, f, "promotional")
	notificationDrain(t, f, s)
	firstID, _ := notifications.Identity(notifications.AnnouncementPublication, first, f.session.Account.ID)
	if _, err := s.Get(f.ctx, f.session, firstID); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("default promotion", err)
	}
	p, err := s.Preferences(f.ctx, f.session)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangePreferences(f.ctx, f.session, notifications.PreferenceChange{Key: uuid.NewString(), ExpectedRevision: p.Revision, PromotionsInApp: true}); err != nil {
		t.Fatal(err)
	}
	second := notificationPublish(t, f, "promotional")
	third := notificationPublish(t, f, "promotional")
	notificationDrain(t, f, s)
	var stored, suppressed int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FILTER(WHERE state='in_app_stored'),count(*) FILTER(WHERE state='suppressed') FROM app.notification_work w JOIN app.notification_sources s ON s.id=w.source_id WHERE s.category='promotional'").Scan(&stored, &suppressed); err != nil || stored != 1 || suppressed != 2 {
		t.Fatal(stored, suppressed, err, second, third)
	}
	if _, err = s.Get(f.ctx, f.session, firstID); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("old optin resurrection", err)
	}
}

func TestDisposableNotificationsLegacyPublicationHeld(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	author := f.actor(t, "super_admin")
	a := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	draft, err := a.Change(f.ctx, author, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: announcements.Scope{Kind: "platform"}, Title: "Legacy", Body: "Unclassified original"})
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("migrations/000033_announcement_category.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, err := os.ReadFile("migrations/000033_announcement_category.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	restored := false
	t.Cleanup(func() {
		if !restored {
			if _, err := f.owner.Exec(f.ctx, string(up)); err != nil {
				t.Error(err)
			}
		}
	})
	event := uuid.NewString()
	if _, err = f.pool.Exec(f.ctx, "INSERT INTO app.announcement_publications(event_id,announcement_id,revision,publisher_id,recipient_count) VALUES($1,$2,1,$3,1)", event, draft.ID, author.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, "INSERT INTO app.announcement_recipients(event_id,account_id) VALUES($1,$2); INSERT INTO app.announcement_outbox(event_id,account_id) VALUES($1,$2)", event, f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(up)); err != nil {
		t.Fatal(err)
	}
	restored = true
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	notificationDrain(t, f, s)
	id, _ := notifications.Identity(notifications.AnnouncementPublication, event, f.session.Account.ID)
	var state, reason string
	if err = f.pool.QueryRow(f.ctx, "SELECT state,reason FROM app.notification_work WHERE id=$1", id).Scan(&state, &reason); err != nil || state != "held" || reason != "unclassified" {
		t.Fatal(state, reason, err)
	}
	if _, err = s.Get(f.ctx, f.session, id); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("legacy visible", err)
	}
}
func TestDisposableNotificationsConsentEpochRestore(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	// A restored preference from another epoch cannot supply current consent.
	if _, err := f.pool.Exec(f.ctx, "INSERT INTO app.notification_preferences(account_id,consent_epoch,promotions_in_app) VALUES($1,2,true)", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	event := notificationPublish(t, f, "promotional")
	notificationDrain(t, f, s)
	p, err := s.Preferences(f.ctx, f.session)
	if err != nil || p.PromotionsInApp {
		t.Fatal("restored consent", p, err)
	}
	if _, err = s.ChangePreferences(f.ctx, f.session, notifications.PreferenceChange{Key: uuid.NewString(), ExpectedRevision: 1, PromotionsInApp: true}); err != nil {
		t.Fatal(err)
	}
	notificationDrain(t, f, s)
	id, _ := notifications.Identity(notifications.AnnouncementPublication, event, f.session.Account.ID)
	if _, err = s.Get(f.ctx, f.session, id); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("renewal resurrected old work", err)
	}
}
func TestDisposableNotificationsPurchaseIgnoresLearningExpiry(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET purchase_confirmed_at=clock_timestamp()-interval '3 years',access_expires_at=clock_timestamp()-interval '1 year'; UPDATE app.batches SET published=false"); err != nil {
		t.Fatal(err)
	}
	notificationDrain(t, f, s)
	p, err := s.List(f.ctx, f.session, notifications.Query{Limit: 20})
	if err != nil || len(p.Items) != 1 || p.Items[0].Resource.Kind != "order" {
		t.Fatal(p, err)
	}
}
