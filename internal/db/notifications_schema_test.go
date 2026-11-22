package db_test

import (
	"github.com/google/uuid"
	"testing"
)

func TestDisposableNotificationsSchema(t *testing.T) {
	f := newNotificationFixture(t)
	for _, name := range []string{"notification_sources", "notification_work", "notification_preferences", "notification_inbox", "notification_reads", "notification_commands", "notification_schedules", "notification_attempts", "notification_queue_rejections"} {
		var enabled, forced bool
		if err := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+name).Scan(&enabled, &forced); err != nil || !enabled || !forced {
			t.Fatalf("%s must enable and force RLS: %v %v %v", name, enabled, forced, err)
		}
		var count int
		if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+name).Scan(&count); err != nil {
			t.Fatal("runtime read", name, err)
		}
		if _, err := f.pool.Exec(f.ctx, "DELETE FROM app."+name); err == nil {
			t.Fatal("runtime deletion", name)
		}
	}
	for _, name := range []string{"notification_sources", "notification_inbox", "notification_reads", "notification_commands", "notification_schedules", "notification_attempts", "notification_queue_rejections"} {
		if _, err := f.pool.Exec(f.ctx, "UPDATE app."+name+" SET created_at=clock_timestamp()"); err == nil {
			t.Fatal("runtime immutable update", name)
		}
	}
}

func TestDisposableNotificationsSQLWorkIdentity(t *testing.T) {
	f := newNotificationFixture(t)
	_, m := notificationQueued(t, f)
	other := f.actor(t, "student")
	_, err := f.pool.Exec(f.ctx, `INSERT INTO app.notification_work(id,source_id,account_id,consent_epoch,preference_revision,opted_in)
 SELECT $1,source_id,$2,consent_epoch,preference_revision,opted_in FROM app.notification_work WHERE id=$3`, uuid.NewString(), other.Account.ID, m.OperationKey)
	if err == nil {
		t.Fatal("foreign purchase work admitted")
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.notification_preferences SET promotions_in_app=true WHERE account_id=$1", f.session.Account.ID); err == nil {
		t.Fatal("preference update without CAS")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.notification_sources SET binding_hash=binding_hash"); err == nil {
		t.Fatal("owner changed immutable source")
	}
}
