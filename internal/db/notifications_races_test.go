package db_test

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
)

func notificationQueued(t *testing.T, f financeFixture) (*db.NotificationStore, jobs.Message) {
	t.Helper()
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if err := s.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	m, err := s.Next(f.ctx)
	if err != nil || m == nil {
		t.Fatal("queue", m, err)
	}
	return s, *m
}
func TestDisposableNotificationsMalformedSourceIdentity(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	var op, order string
	if err := f.owner.QueryRow(f.ctx, "SELECT operation_id,order_id FROM app.purchase_outbox WHERE kind='purchase_notification'").Scan(&op, &order); err != nil {
		t.Fatal(err)
	}
	_, err := f.pool.Exec(f.ctx, `INSERT INTO app.notification_sources(id,kind,event_id,operation_id,revision,binding_hash,category,resource_id,source_at) VALUES($1,'purchase_effect',$2,$3,1,$4,'operational',$5,clock_timestamp())`, uuid.NewString(), uuid.NewString(), op, make([]byte, 32), order)
	if err == nil {
		t.Fatal("purchase source without typed source FK admitted")
	}
}
func TestDisposableNotificationsLeaseAndExactDelivery(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	for _, bad := range []jobs.Message{{ID: m.ID + 1, ReadCount: m.ReadCount, Kind: m.Kind, OperationKey: m.OperationKey}, {ID: m.ID, ReadCount: m.ReadCount + 1, Kind: m.Kind, OperationKey: m.OperationKey}, {ID: m.ID, ReadCount: m.ReadCount, Kind: m.Kind, OperationKey: uuid.NewString()}} {
		if err := s.Project(f.ctx, bad); err == nil {
			t.Fatal("forged delivery admitted")
		}
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Project(f.ctx, m); err == nil {
		t.Fatal("expired delivery committed")
	}
	if err := s.Fail(f.ctx, m, "handler_failed", true); err == nil {
		t.Fatal("expired delivery archived")
	}
	next, err := s.Next(f.ctx)
	if err != nil || next == nil || next.ID != m.ID || next.ReadCount != m.ReadCount+1 {
		t.Fatal("reclaimed identity", next, err)
	}
	if err = s.Project(f.ctx, *next); err != nil {
		t.Fatal("reclaimed delivery", err)
	}
	if err = s.Archive(f.ctx, m); err == nil {
		t.Fatal("old delivery acknowledged")
	}
	if err = s.Archive(f.ctx, *next); err != nil {
		t.Fatal(err)
	}
}
func TestDisposableNotificationsConcurrentProjectionAndRead(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.Project(f.ctx, m) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.List(f.ctx, f.session, notifications.Query{Limit: 20})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	items := make(chan notifications.Item, 6)
	errs = make(chan error, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, e := s.MarkRead(f.ctx, f.session, page.Items[0].ID, uuid.NewString())
			items <- v
			errs <- e
		}()
	}
	wg.Wait()
	close(items)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	var first notifications.Item
	for v := range items {
		if v.ReadAt == nil {
			t.Fatal("missing marker")
		}
		if first.ReadAt != nil && !first.ReadAt.Equal(*v.ReadAt) {
			t.Fatal("marker moved")
		}
		first = v
	}
}
func TestDisposableNotificationsCommitFailureRollsBackInbox(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, `CREATE FUNCTION app.notification_test_abort() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test commit abort'; END $$; CREATE TRIGGER notification_test_abort BEFORE INSERT ON app.notification_attempts FOR EACH ROW EXECUTE FUNCTION app.notification_test_abort()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.owner.Exec(f.ctx, "DROP TRIGGER notification_test_abort ON app.notification_attempts; DROP FUNCTION app.notification_test_abort()"); err != nil {
			t.Error(err)
		}
	})
	if err := s.Project(f.ctx, m); err == nil {
		t.Fatal("forced attempt failure accepted")
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.notification_inbox").Scan(&count); err != nil || count != 0 {
		t.Fatal("partial inbox commit", count, err)
	}
	if err := s.Archive(f.ctx, m); err == nil {
		t.Fatal("uncommitted attempt archived")
	}
}
func TestDisposableNotificationsRecoveryDoesNotConsumeQueue(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	if next, err := s.Next(f.ctx); err == nil || next != nil {
		t.Fatal("held queue polled", next, err)
	}
	if err := s.Project(f.ctx, m); err == nil {
		t.Fatal("held projection")
	}
	if err := s.Fail(f.ctx, m, "handler_failed", true); err == nil {
		t.Fatal("held delivery changed")
	}
	if _, err := s.List(f.ctx, f.session, notifications.Query{Limit: 20}); err == nil {
		t.Fatal("recovery returned empty success")
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.q_lawyerbano_notifications WHERE msg_id=$1", m.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("hold consumed delivery", count, err)
	}
}
func TestDisposableNotificationsCorruptOriginalIsHeld(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, `UPDATE app.purchase_outbox SET payload=convert_to('{}','UTF8') WHERE kind='purchase_notification'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Project(f.ctx, m); err != nil {
		t.Fatal("hold recording", err)
	}
	var state, reason string
	if err := f.pool.QueryRow(f.ctx, "SELECT state,reason FROM app.notification_work WHERE id=$1", m.OperationKey).Scan(&state, &reason); err != nil || state != "held" || reason != "source_unavailable" {
		t.Fatal(state, reason, err)
	}
	if _, err := s.Get(f.ctx, f.session, m.OperationKey); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("held source visible", err)
	}
}

func TestDisposableNotificationsCommitBeforeArchiveReplay(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if err := s.Project(f.ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
		t.Fatal(err)
	}
	next, err := s.Next(f.ctx)
	if err != nil || next == nil || next.ID != m.ID || next.OperationKey != m.OperationKey || next.ReadCount != m.ReadCount+1 {
		t.Fatal(next, err)
	}
	if err = s.Project(f.ctx, *next); err != nil {
		t.Fatal(err)
	}
	if err = s.Archive(f.ctx, *next); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.notification_inbox WHERE id=$1", m.OperationKey).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestDisposableNotificationsFiniteHoldHorizon(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.purchase_outbox SET payload=convert_to('{}','UTF8') WHERE kind='purchase_notification'"); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 24; attempt++ {
		if err := s.Project(f.ctx, m); err != nil {
			t.Fatal(attempt, err)
		}
		if err := s.Project(f.ctx, m); err != nil {
			t.Fatal("same attempt replay", attempt, err)
		}
		if err := s.Archive(f.ctx, m); err != nil {
			t.Fatal(attempt, err)
		}
		var state string
		var holds int
		if err := f.pool.QueryRow(f.ctx, "SELECT state,holds FROM app.notification_work WHERE id=$1", m.OperationKey).Scan(&state, &holds); err != nil {
			t.Fatal(err)
		}
		if holds != attempt {
			t.Fatal("hold replay spent budget", holds, attempt)
		}
		if attempt == 24 {
			if state != "failed_unresolved" {
				t.Fatal("unbounded source holds", state)
			}
			if err := s.Sync(f.ctx, 100); err != nil {
				t.Fatal(err)
			}
			if next, err := s.Next(f.ctx); err != nil || next != nil {
				t.Fatal("terminal replaced", next, err)
			}
			break
		}
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.notification_work SET next_at=clock_timestamp() WHERE id=$1", m.OperationKey); err != nil {
			t.Fatal(err)
		}
		if err := s.Sync(f.ctx, 100); err != nil {
			t.Fatal(err)
		}
		next, err := s.Next(f.ctx)
		if err != nil || next == nil || next.OperationKey != m.OperationKey || next.ID == m.ID {
			t.Fatal(next, err)
		}
		m = *next
	}
}

func TestDisposableNotificationsCumulativeTechnicalFailures(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	for attempt := 1; attempt <= 5; attempt++ {
		if err := s.Fail(f.ctx, m, "handler_failed", false); err != nil {
			t.Fatal(attempt, err)
		}
		var state string
		var failures int
		if err := f.pool.QueryRow(f.ctx, "SELECT state,failures FROM app.notification_work WHERE id=$1", m.OperationKey).Scan(&state, &failures); err != nil || failures != attempt {
			t.Fatal(state, failures, err)
		}
		if attempt == 5 {
			if state != "failed_unresolved" {
				t.Fatal(state)
			}
			if err := s.Sync(f.ctx, 100); err != nil {
				t.Fatal(err)
			}
			if next, err := s.Next(f.ctx); err != nil || next != nil {
				t.Fatal("terminal replaced", next, err)
			}
			break
		}
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.notification_work SET next_at=clock_timestamp() WHERE id=$1", m.OperationKey); err != nil {
			t.Fatal(err)
		}
		if err := s.Sync(f.ctx, 100); err != nil {
			t.Fatal(err)
		}
		next, err := s.Next(f.ctx)
		if err != nil || next == nil || next.OperationKey != m.OperationKey || next.ID == m.ID {
			t.Fatal(next, err)
		}
		m = *next
	}
}

func TestDisposableNotificationsEnqueueRollback(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if _, err := f.owner.Exec(f.ctx, `CREATE FUNCTION app.notification_test_enqueue_abort() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test enqueue abort'; END $$; CREATE TRIGGER notification_test_enqueue_abort BEFORE INSERT ON app.notification_schedules FOR EACH ROW EXECUTE FUNCTION app.notification_test_enqueue_abort()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.owner.Exec(f.ctx, "DROP TRIGGER notification_test_enqueue_abort ON app.notification_schedules; DROP FUNCTION app.notification_test_enqueue_abort()"); err != nil {
			t.Error(err)
		}
	})
	if err := s.Sync(f.ctx, 100); err == nil {
		t.Fatal("enqueue failure accepted")
	}
	for _, table := range []string{"app.notification_sources", "app.notification_work", "app.notification_schedules", "pgmq.q_lawyerbano_notifications"} {
		var n int
		if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != 0 {
			t.Fatal("partial enqueue", table, n, err)
		}
	}
}
func TestDisposableNotificationsMalformedQueueBounded(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, `UPDATE pgmq.q_lawyerbano_notifications SET message='{"kind":"notification_project","operation_key":"invalid"}',vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if next, err := s.Next(f.ctx); !errors.Is(err, jobs.ErrInvalidContract) || next != nil {
		t.Fatal("malformed queue accepted", next, err)
	}
	var n int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_notifications WHERE msg_id=$1", m.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("poison message remains live", n, err)
	}
	if err := s.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	next, err := s.Next(f.ctx)
	if err != nil || next == nil || next.OperationKey != m.OperationKey || next.ID == m.ID {
		t.Fatal("original work not rescheduled", next, err)
	}
}

func notificationStoredAnnouncement(t *testing.T, f financeFixture) (*db.NotificationStore, jobs.Message) {
	t.Helper()
	f.captured(t)
	event := notificationPublish(t, f, "operational")
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if err := s.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	id, _ := notifications.Identity(notifications.AnnouncementPublication, event, f.session.Account.ID)
	var original *jobs.Message
	for range 2 {
		m, err := s.Next(f.ctx)
		if err != nil || m == nil {
			t.Fatal(m, err)
		}
		if err = s.Project(f.ctx, *m); err != nil {
			t.Fatal(err)
		}
		if m.OperationKey == id {
			original = m
		} else if err = s.Archive(f.ctx, *m); err != nil {
			t.Fatal(err)
		}
	}
	if original == nil {
		t.Fatal("missing original work")
	}
	return s, *original
}

func TestDisposableNotificationsStoredReplayAfterAccessRevocation(t *testing.T) {
	for _, mode := range []string{"archive", "project", "exhausted", "blocked_archive", "blocked_project", "blocked_exhausted"} {
		t.Run(mode, func(t *testing.T) {
			f := newNotificationFixture(t)
			s, original := notificationStoredAnnouncement(t, f)
			id := original.OperationKey
			blocked := strings.HasPrefix(mode, "blocked_")
			action := strings.TrimPrefix(mode, "blocked_")
			if blocked {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
					t.Fatal(err)
				}
			}
			for _, bad := range []jobs.Message{
				{ID: original.ID + 1, ReadCount: original.ReadCount, Kind: original.Kind, OperationKey: original.OperationKey},
				{ID: original.ID, ReadCount: original.ReadCount + 1, Kind: original.Kind, OperationKey: original.OperationKey},
				{ID: original.ID, ReadCount: original.ReadCount, Kind: original.Kind, OperationKey: uuid.NewString()},
			} {
				if err := s.Project(f.ctx, bad); err == nil {
					t.Fatal("forged completed projection")
				}
				if err := s.Archive(f.ctx, bad); err == nil {
					t.Fatal("forged completed archive")
				}
				if err := s.Fail(f.ctx, bad, "retry_exhausted", true); err == nil {
					t.Fatal("forged completed failure")
				}
			}
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
				t.Fatal(err)
			}
			if action == "archive" {
				if err := s.Archive(f.ctx, original); err != nil {
					t.Fatal("stored original cannot archive", err)
				}
			} else {
				reads := original.ReadCount
				if action == "exhausted" {
					reads = jobs.MaxDeliveries
				}
				if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET read_ct=$2,vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", original.ID, reads); err != nil {
					t.Fatal(err)
				}
				next, err := s.Next(f.ctx)
				if err != nil || next == nil || next.ID != original.ID || next.ReadCount != reads+1 {
					t.Fatal(next, err)
				}
				if action == "project" {
					if err = s.Project(f.ctx, *next); err != nil {
						t.Fatal("stored replay cannot resolve", err)
					}
					err = s.Archive(f.ctx, *next)
				} else {
					err = s.Fail(f.ctx, *next, "retry_exhausted", true)
				}
				if err != nil {
					t.Fatal("stored replay cannot archive", err)
				}
			}
			if _, err := s.Get(f.ctx, f.session, id); err == nil || !blocked && !errors.Is(err, notifications.ErrNotFound) {
				t.Fatal("revoked inbox visible", err)
			}
			if _, err := s.MarkRead(f.ctx, f.session, id, uuid.NewString()); err == nil {
				t.Fatal("revoked receipt marked read")
			}
			page, err := s.List(f.ctx, f.session, notifications.Query{Limit: 20})
			if blocked && err == nil {
				t.Fatal("blocked inbox list accepted")
			}
			for _, v := range page.Items {
				if v.ID == id {
					t.Fatal("revoked item listed")
				}
			}
			var state string
			var failures, holds int
			var generation int64
			if err := f.pool.QueryRow(f.ctx, "SELECT state,failures,holds,generation FROM app.notification_work WHERE id=$1", id).Scan(&state, &failures, &holds, &generation); err != nil || state != "in_app_stored" || failures != 0 || holds != 0 || generation != 1 {
				t.Fatal("historical work identity changed", state, failures, holds, generation, err)
			}
			var n int
			if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.notification_inbox WHERE id=$1", id).Scan(&n); err != nil || n != 1 {
				t.Fatal("stored receipt rewritten", n, err)
			}
			if next, err := s.Next(f.ctx); err != nil || next != nil {
				t.Fatal("resolved work redelivered", next, err)
			}
		})
	}
}

func TestDisposableNotificationsCompletedRequiresCurrentProof(t *testing.T) {
	for _, corruption := range []string{"source", "security"} {
		t.Run(corruption, func(t *testing.T) {
			f := newNotificationFixture(t)
			s, m := notificationQueued(t, f)
			if err := s.Project(f.ctx, m); err != nil {
				t.Fatal(err)
			}
			if corruption == "source" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.purchase_outbox SET payload=convert_to('{}','UTF8') WHERE kind='purchase_notification'"); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '6 minutes' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Project(f.ctx, m); err == nil {
				t.Fatal("completed replay accepted missing current proof")
			}
			if err := s.Archive(f.ctx, m); err == nil {
				t.Fatal("completed archive accepted missing current proof")
			}
			if err := s.Fail(f.ctx, m, "retry_exhausted", true); err == nil {
				t.Fatal("completed failure accepted missing current proof")
			}
			var n int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_notifications WHERE msg_id=$1", m.ID).Scan(&n); err != nil || n != 1 {
				t.Fatal("unresolved delivery removed", n, err)
			}
		})
	}
}
