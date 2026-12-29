package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func notificationTerminal(t *testing.T, f financeFixture, state string) (*db.NotificationStore, jobs.Message) {
	t.Helper()
	if state == "suppressed" {
		f.captured(t)
		event := notificationPublish(t, f, "promotional")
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
			t.Fatal("missing promotional work")
		}
		return s, *original
	}
	s, m := notificationQueued(t, f)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 24; attempt++ {
		if err := s.Project(f.ctx, m); err != nil {
			t.Fatal(attempt, err)
		}
		if attempt == 24 {
			return s, m
		}
		if err := s.Archive(f.ctx, m); err != nil {
			t.Fatal(err)
		}
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.notification_work SET next_at=clock_timestamp() WHERE id=$1", m.OperationKey); err != nil {
			t.Fatal(err)
		}
		if err := s.Sync(f.ctx, 100); err != nil {
			t.Fatal(err)
		}
		next, err := s.Next(f.ctx)
		if err != nil || next == nil || next.OperationKey != m.OperationKey || next.ID == m.ID {
			t.Fatal("hold changed work identity", next, err)
		}
		m = *next
	}
	t.Fatal("missing exhausted hold")
	return nil, jobs.Message{}
}

func notificationTerminalSnapshot(t *testing.T, f financeFixture, m jobs.Message, state string) string {
	t.Helper()
	var snapshot, got string
	if err := f.pool.QueryRow(f.ctx, "SELECT to_jsonb(w)::text,state FROM app.notification_work w WHERE id=$1", m.OperationKey).Scan(&snapshot, &got); err != nil || got != state {
		t.Fatal("terminal fixture", got, err)
	}
	return snapshot
}

func notificationReclaimTerminal(t *testing.T, f financeFixture, s *db.NotificationStore, m jobs.Message) jobs.Message {
	t.Helper()
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET read_ct=5,vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
		t.Fatal(err)
	}
	next, err := s.Next(f.ctx)
	if err != nil || next == nil || next.ID != m.ID || next.ReadCount != 6 || next.OperationKey != m.OperationKey {
		t.Fatal("original delivery was not reclaimed", next, err)
	}
	return *next
}

type terminalWorkerQueue struct {
	*db.NotificationStore
	cancel  context.CancelFunc
	message jobs.Message
	err     error
}

func (q *terminalWorkerQueue) Fail(ctx context.Context, m jobs.Message, reason string, terminal bool) error {
	q.message = m
	q.err = q.NotificationStore.Fail(ctx, m, reason, terminal)
	q.cancel()
	return q.err
}

func TestDisposableNotificationsTerminalReplay(t *testing.T) {
	for _, state := range []string{"suppressed", "failed_unresolved"} {
		for _, action := range []string{"archive", "project", "worker_read6"} {
			t.Run(state+"/"+action, func(t *testing.T) {
				f := newNotificationFixture(t)
				s, original := notificationTerminal(t, f, state)
				before := notificationTerminalSnapshot(t, f, original, state)
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
					t.Fatal(err)
				}
				if action == "archive" {
					if err := s.Archive(f.ctx, original); err != nil {
						t.Fatal("original terminal archive", err)
					}
				} else if action == "project" {
					m := notificationReclaimTerminal(t, f, s, original)
					if err := s.Project(f.ctx, m); err != nil {
						t.Fatal("terminal replay", err)
					}
					if err := s.Archive(f.ctx, m); err != nil {
						t.Fatal("replayed terminal archive", err)
					}
				} else {
					if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET read_ct=5,vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", original.ID); err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithCancel(f.ctx)
					defer cancel()
					queue := &terminalWorkerQueue{NotificationStore: s, cancel: cancel}
					worker := jobs.Worker{Queue: queue, PollInterval: time.Millisecond, Handle: func(context.Context, jobs.Message) error {
						t.Error("read6 unexpectedly called Project")
						cancel()
						return errors.New("unexpected projection")
					}}
					if err := worker.Run(ctx); !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
					if queue.err != nil || queue.message.ID != original.ID || queue.message.ReadCount != 6 || queue.message.OperationKey != original.OperationKey {
						t.Fatal("worker terminal acknowledgment", queue.message, queue.err)
					}
				}
				if after := notificationTerminalSnapshot(t, f, original, state); before != after {
					t.Fatal("terminal work changed during acknowledgment", before, after)
				}
				var n int
				if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.notification_inbox WHERE id=$1", original.OperationKey).Scan(&n); err != nil || n != 0 {
					t.Fatal("terminal acknowledgment invented inbox", n, err)
				}
				if _, err := s.Get(f.ctx, f.session, original.OperationKey); err == nil {
					t.Fatal("terminal item visible")
				}
				if _, err := s.MarkRead(f.ctx, f.session, original.OperationKey, uuid.NewString()); err == nil {
					t.Fatal("terminal item marked read")
				}
				if err := s.Sync(f.ctx, 100); err != nil {
					t.Fatal(err)
				}
				if next, err := s.Next(f.ctx); err != nil || next != nil {
					t.Fatal("terminal work replaced or still queued", next, err)
				}
			})
		}
	}
}

func notificationTerminalUnresolved(t *testing.T, f financeFixture, m jobs.Message) {
	t.Helper()
	var live, archived, attempts int
	if err := f.owner.QueryRow(f.ctx, `SELECT
 (SELECT count(*) FROM pgmq.q_lawyerbano_notifications WHERE msg_id=$1),
 (SELECT count(*) FROM pgmq.a_lawyerbano_notifications WHERE msg_id=$1),
 (SELECT count(*) FROM app.notification_attempts WHERE work_id=$2 AND msg_id=$1 AND read_count=6)`, m.ID, m.OperationKey).Scan(&live, &archived, &attempts); err != nil || live != 1 || archived != 0 || attempts != 0 {
		t.Fatal("invalid terminal replay partially committed", live, archived, attempts, err)
	}
}

func TestDisposableNotificationsTerminalRefusesInvalidProof(t *testing.T) {
	for _, state := range []string{"suppressed", "failed_unresolved"} {
		for _, mode := range []string{"missing_receipt", "receipt_reason", "receipt_hash", "work_reason", "source", "security", "recovery", "foreign", "message", "stale_read", "generation", "expired"} {
			t.Run(state+"/"+mode, func(t *testing.T) {
				f := newNotificationFixture(t)
				s, original := notificationTerminal(t, f, state)
				m := notificationReclaimTerminal(t, f, s, original)
				var statement string
				args := []any{m.OperationKey}
				switch mode {
				case "missing_receipt", "receipt_reason", "receipt_hash":
					statement = "DELETE FROM app.notification_attempts WHERE work_id=$1 AND state IN ('suppressed','failed_unresolved')"
					if mode == "receipt_reason" {
						statement = "UPDATE app.notification_attempts SET reason='invalid_contract' WHERE work_id=$1 AND state IN ('suppressed','failed_unresolved')"
					} else if mode == "receipt_hash" {
						statement = "UPDATE app.notification_attempts SET source_hash=decode(repeat('00',32),'hex') WHERE work_id=$1 AND state IN ('suppressed','failed_unresolved')"
					}
					statement = "ALTER TABLE app.notification_attempts DISABLE TRIGGER USER; " + statement + "; ALTER TABLE app.notification_attempts ENABLE TRIGGER USER"
				case "work_reason":
					statement = "UPDATE app.notification_work SET reason='frequency_cap' WHERE id=$1"
				case "source":
					args = nil
					statement = "UPDATE app.purchase_outbox SET payload=convert_to('{}','UTF8') WHERE kind='purchase_notification'"
					if state == "suppressed" {
						statement = "CREATE POLICY notification_test_corrupt ON app.announcement_publications TO lawyerbano_owner USING(true) WITH CHECK(true); ALTER TABLE app.announcement_publications DISABLE TRIGGER USER; UPDATE app.announcement_publications SET category='operational'; ALTER TABLE app.announcement_publications ENABLE TRIGGER USER; DROP POLICY notification_test_corrupt ON app.announcement_publications"
					}
				case "security":
					statement = "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '6 minutes' WHERE issuer=$1 AND subject=$2"
					args = []any{f.session.Key.Issuer, f.session.Key.Subject}
				case "recovery":
					statement, args = "UPDATE app.recovery_barrier SET held=true", nil
				case "foreign":
					other := f
					other.session = f.actor(t, "student")
					quote, err := other.quotes.CreateQuote(f.ctx, other.session, uuid.NewString(), f.request)
					if err != nil {
						t.Fatal(err)
					}
					order, _, err := other.store.PrepareOrder(f.ctx, other.session, uuid.NewString(), checkout.CreateRequest{QuoteID: quote.ID, AcceptTerms: true})
					if err != nil {
						t.Fatal(err)
					}
					observation := capturedObservation(order)
					observation.Order.ID, observation.Payment.ID, observation.Payment.OrderID = "order_foreign", "pay_foreign", "order_foreign"
					if ok, err := other.store.ClaimDispatch(f.ctx, other.session, order.Order.ID); err != nil || !ok {
						t.Fatal(ok, err)
					}
					if err = other.store.Associate(f.ctx, order.Order.ID, observation.Order); err != nil {
						t.Fatal(err)
					}
					if err = other.store.Observe(f.ctx, order.Order.ID, observation); err != nil {
						t.Fatal(err)
					}
					if err := s.Sync(f.ctx, 100); err != nil {
						t.Fatal(err)
					}
					if err := f.pool.QueryRow(f.ctx, "SELECT id FROM app.notification_work WHERE account_id=$1", other.session.Account.ID).Scan(&m.OperationKey); err != nil {
						t.Fatal("missing foreign work", err)
					}
				case "message":
					m.ID++
				case "stale_read":
					m.ReadCount--
				case "generation":
					statement = "UPDATE app.notification_work SET generation=generation+1 WHERE id=$1"
				case "expired":
					statement = "UPDATE pgmq.q_lawyerbano_notifications SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1"
					args = []any{m.ID}
				}
				if statement != "" {
					if _, err := f.owner.Exec(f.ctx, statement, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...); err != nil {
						t.Fatal("invalid proof fixture", err)
					}
				}
				if mode == "source" && state == "suppressed" {
					var category string
					if err := f.pool.QueryRow(f.ctx, "SELECT category FROM app.announcement_publications").Scan(&category); err != nil || category != "operational" {
						t.Fatal("source was not corrupted", category, err)
					}
				}
				before := notificationTerminalSnapshot(t, f, original, state)
				if err := s.Project(f.ctx, m); err == nil {
					t.Error("invalid terminal projection accepted")
				}
				if err := s.Fail(f.ctx, m, "retry_exhausted", true); err == nil {
					t.Error("invalid terminal failure accepted")
				}
				if err := s.Archive(f.ctx, original); err == nil {
					t.Error("stale original archive accepted")
				}
				if after := notificationTerminalSnapshot(t, f, original, state); after != before {
					t.Error("refused replay changed work")
				}
				notificationTerminalUnresolved(t, f, original)
			})
		}
	}
}

func TestDisposableNotificationsTerminalArchiveFinalFence(t *testing.T) {
	for _, state := range []string{"suppressed", "failed_unresolved"} {
		for _, mode := range []string{"lease", "security", "source"} {
			t.Run(state+"/"+mode, func(t *testing.T) {
				f := newNotificationFixture(t)
				s, original := notificationTerminal(t, f, state)
				m := notificationReclaimTerminal(t, f, s, original)
				before := notificationTerminalSnapshot(t, f, m, state)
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
					if state == "suppressed" {
						if _, err := f.owner.Exec(f.ctx, "CREATE POLICY notification_test_corrupt ON app.announcement_publications TO lawyerbano_owner USING(true) WITH CHECK(true); ALTER TABLE app.announcement_publications DISABLE TRIGGER USER"); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							if _, err := f.owner.Exec(f.ctx, "ALTER TABLE app.announcement_publications ENABLE TRIGGER USER; DROP POLICY notification_test_corrupt ON app.announcement_publications"); err != nil {
								t.Error(err)
							}
						})
						effect = "UPDATE app.announcement_publications SET category='operational';"
					}
					effect += " IF NOT FOUND THEN RAISE EXCEPTION 'source corruption fixture missed'; END IF;"
				}
				if _, err := f.owner.Exec(f.ctx, "CREATE SEQUENCE app.notification_test_archive_seen; CREATE FUNCTION app.notification_test_terminal_archive() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM nextval('app.notification_test_archive_seen'); "+effect+" PERFORM nextval('app.notification_test_archive_seen'); RETURN NEW; END $$; CREATE TRIGGER notification_test_terminal_archive BEFORE INSERT ON pgmq.a_lawyerbano_notifications FOR EACH ROW EXECUTE FUNCTION app.notification_test_terminal_archive()"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := f.owner.Exec(f.ctx, "DROP TRIGGER notification_test_terminal_archive ON pgmq.a_lawyerbano_notifications; DROP FUNCTION app.notification_test_terminal_archive(); DROP SEQUENCE app.notification_test_archive_seen"); err != nil {
						t.Error(err)
					}
				})
				err := s.Fail(f.ctx, m, "retry_exhausted", true)
				if mode == "lease" && !errors.Is(err, notifications.ErrConflict) || mode != "lease" && !errors.Is(err, notifications.ErrUnavailable) && !errors.Is(err, identity.ErrRecoveryUnavailable) {
					t.Error("unexpected final proof result", err)
				}
				var mutations int
				if err := f.owner.QueryRow(f.ctx, "SELECT last_value FROM app.notification_test_archive_seen").Scan(&mutations); err != nil || mutations != 2 {
					t.Fatal("did not complete archive mutation", mutations, err)
				}
				notificationTerminalUnresolved(t, f, m)
				if after := notificationTerminalSnapshot(t, f, m, state); after != before {
					t.Fatal("rolled back attempt changed terminal work")
				}
			})
		}
	}
}
