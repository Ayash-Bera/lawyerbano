package db

import "testing"

func TestDisposablePGMQJobsRecreation(t *testing.T) {
	f := newLiveTestFixture(t)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "DROP SCHEMA app CASCADE; SELECT lawyerbano_bootstrap.drop_queue('lawyerbano_jobs')"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"migrations/000001_foundation.up.sql",
		"migrations/000002_catalog_callbacks.up.sql",
		"migrations/000003_jobs.up.sql",
		"migrations/000003_jobs.down.sql",
		"migrations/000003_jobs.up.sql",
	} {
		raw, err := migrations.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(raw)); err != nil {
			t.Fatal(path, err)
		}
	}
	var compatible, held bool
	if err = tx.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute
 WHERE attrelid='pgmq.q_lawyerbano_jobs'::regclass AND attname='last_read_at'
 AND atttypid='timestamptz'::regtype AND NOT attnotnull AND NOT attisdropped),
 (SELECT held FROM app.recovery_barrier)`).Scan(&compatible, &held); err != nil || !compatible || !held {
		t.Fatal("recreated queue metadata or recovery hold", compatible, held, err)
	}
}
