package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
)

func notificationWait(t *testing.T, f financeFixture, lock, change string, args []any, call func(context.Context) error) error {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, lock, args...); err != nil {
		t.Fatal(err)
	}
	var xid string
	if err = tx.QueryRow(f.ctx, "SELECT pg_current_xact_id()::text").Scan(&xid); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	done := make(chan error, 1)
	joined := false
	defer func() {
		cancel()
		_ = tx.Rollback(f.ctx)
		if !joined {
			<-done
		}
	}()
	go func() { done <- call(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		var waiting bool
		if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='transactionid' AND NOT granted AND transactionid::text=$1)", xid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("operation did not reach lock wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if change != "" {
		if _, err = tx.Exec(f.ctx, change, args...); err != nil {
			t.Fatal(err)
		}
	} else {
		time.Sleep(1200 * time.Millisecond)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	err = <-done
	joined = true
	return err
}
func TestDisposableNotificationsFinalLeaseAfterResourceWait(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET vt=clock_timestamp()+interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
		t.Fatal(err)
	}
	err := notificationWait(t, f, "SELECT id FROM app.checkout_orders FOR UPDATE", "", nil, func(ctx context.Context) error { return s.Project(ctx, m) })
	if err == nil {
		t.Fatal("expired final lease committed")
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.notification_inbox").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
func TestDisposableNotificationsRevocationAfterAnchorWait(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	err := notificationWait(t, f, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE", "UPDATE app.accounts SET blocked=true WHERE id=$1", []any{f.session.Account.ID}, func(ctx context.Context) error { return s.Project(ctx, m) })
	if err != nil {
		t.Fatal("durable recipient hold", err)
	}
	var state, reason string
	if err = f.pool.QueryRow(f.ctx, "SELECT state,reason FROM app.notification_work WHERE id=$1", m.OperationKey).Scan(&state, &reason); err != nil || state != "held" || reason != "recipient_unavailable" {
		t.Fatal(state, reason, err)
	}
}
func TestDisposableNotificationsOptOutAfterPreferenceWait(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if _, err := s.ChangePreferences(f.ctx, f.session, notifications.PreferenceChange{Key: uuid.NewString(), ExpectedRevision: 1, PromotionsInApp: true}); err != nil {
		t.Fatal(err)
	}
	event := notificationPublish(t, f, "promotional")
	if err := s.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	id, _ := notifications.Identity(notifications.AnnouncementPublication, event, f.session.Account.ID)
	for range 2 {
		m, err := s.Next(f.ctx)
		if err != nil || m == nil {
			t.Fatal(m, err)
		}
		if m.OperationKey != id {
			if err = s.Project(f.ctx, *m); err != nil {
				t.Fatal(err)
			}
			if err = s.Archive(f.ctx, *m); err != nil {
				t.Fatal(err)
			}
			continue
		}
		err = notificationWait(t, f, "SELECT account_id FROM app.notification_preferences WHERE account_id=$1 FOR UPDATE", "UPDATE app.notification_preferences SET revision=revision+1,promotions_in_app=false WHERE account_id=$1", []any{f.session.Account.ID}, func(ctx context.Context) error { return s.Project(ctx, *m) })
		if err != nil {
			t.Fatal(err)
		}
	}
	var state string
	if err := f.pool.QueryRow(f.ctx, "SELECT state FROM app.notification_work WHERE id=$1", id).Scan(&state); err != nil || state != "suppressed" {
		t.Fatal(state, err)
	}
}
func TestDisposableNotificationsReadAfterSessionExpiryWait(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if err := s.Project(f.ctx, m); err != nil {
		t.Fatal(err)
	}
	err := notificationWait(t, f, "SELECT account_id FROM app.notification_preferences WHERE account_id=$1 FOR UPDATE", "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE account_id=$1", []any{f.session.Account.ID}, func(ctx context.Context) error {
		_, err := s.MarkRead(ctx, f.session, m.OperationKey, uuid.NewString())
		return err
	})
	if err == nil {
		t.Fatal("expired session marked read")
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.notification_reads").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestDisposableNotificationsAuthorityExpiresDuringAttemptWrite(t *testing.T) {
	f := newNotificationFixture(t)
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '299 seconds' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, `CREATE FUNCTION app.notification_test_attempt_wait() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(1.2); RETURN NEW; END $$; CREATE TRIGGER notification_test_attempt_wait BEFORE INSERT ON app.notification_attempts FOR EACH ROW EXECUTE FUNCTION app.notification_test_attempt_wait()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.owner.Exec(f.ctx, "DROP TRIGGER notification_test_attempt_wait ON app.notification_attempts; DROP FUNCTION app.notification_test_attempt_wait()"); err != nil {
			t.Error(err)
		}
	})
	if err := s.Project(f.ctx, m); err == nil {
		t.Fatal("stale final authority committed")
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.notification_inbox").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestDisposableNotificationsCompletedArchiveFinalFence(t *testing.T) {
	for _, mode := range []string{"lease", "security", "source"} {
		t.Run(mode, func(t *testing.T) {
			f := newNotificationFixture(t)
			s, m := notificationQueued(t, f)
			if err := s.Project(f.ctx, m); err != nil {
				t.Fatal(err)
			}
			effect := "PERFORM pg_sleep(1.2);"
			if mode == "lease" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET vt=clock_timestamp()+interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
					t.Fatal(err)
				}
			} else if mode == "security" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '299 seconds' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject); err != nil {
					t.Fatal(err)
				}
			} else {
				effect = "UPDATE app.purchase_outbox SET payload=convert_to('{}','UTF8') WHERE kind='purchase_notification';"
			}
			if _, err := f.owner.Exec(f.ctx, "CREATE FUNCTION app.notification_test_archive_wait() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "+effect+" RETURN NEW; END $$; CREATE TRIGGER notification_test_archive_wait BEFORE INSERT ON pgmq.a_lawyerbano_notifications FOR EACH ROW EXECUTE FUNCTION app.notification_test_archive_wait()"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := f.owner.Exec(f.ctx, "DROP TRIGGER notification_test_archive_wait ON pgmq.a_lawyerbano_notifications; DROP FUNCTION app.notification_test_archive_wait()"); err != nil {
					t.Error(err)
				}
			})
			if err := s.Archive(f.ctx, m); err == nil {
				t.Fatal("invalid final proof archived after write wait")
			}
			var n int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_notifications WHERE msg_id=$1", m.ID).Scan(&n); err != nil || n != 1 {
				t.Fatal("unresolved delivery removed", n, err)
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.a_lawyerbano_notifications WHERE msg_id=$1", m.ID).Scan(&n); err != nil || n != 0 {
				t.Fatal("invalid delivery archived", n, err)
			}
		})
	}
}
