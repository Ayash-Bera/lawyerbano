package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestDisposableAttendanceSchema(t *testing.T) {
	f := newLiveTestFixture(t)
	var tables, forced int
	if err := f.owner.QueryRow(f.ctx, `SELECT count(*),count(*) FILTER(WHERE relrowsecurity AND relforcerowsecurity)
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' AND c.relname LIKE 'attendance_%' AND c.relkind='r'`).Scan(&tables, &forced); err != nil {
		t.Fatal(err)
	}
	if tables != 15 || forced != tables {
		t.Fatalf("attendance RLS tables=%d forced=%d", tables, forced)
	}
	for _, sql := range []string{
		"DELETE FROM app.attendance_evaluations",
		"UPDATE app.attendance_evaluations SET body=body",
		"UPDATE app.attendance_heads SET student_id=student_id",
		"UPDATE app.attendance_class_heads SET batch_id=batch_id",
		"UPDATE app.attendance_page_candidates SET raw_ciphertext=raw_ciphertext",
		"UPDATE app.attendance_task_state SET read_count=read_count",
		"SELECT * FROM pgmq.q_attendance_reports",
	} {
		if _, err := f.store.pool.Exec(f.ctx, sql); err == nil {
			t.Fatalf("runtime permitted forbidden statement: %s", sql)
		}
	}
	if _, err := f.store.pool.Exec(f.ctx, "SELECT * FROM app.read_attendance_job()"); err != nil {
		t.Fatal("empty dedicated queue", err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for i := len(entries) - 1; i >= 0; i-- {
		name := entries[i].Name()
		if strings.HasSuffix(name, ".down.sql") && name > "000036_zz" {
			raw, err := migrations.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, string(raw)); err != nil {
				t.Fatal("remove dependent migration in rollback transaction", name, err)
			}
		}
	}
	for _, path := range []string{"migrations/000036_attendance.down.sql", "migrations/000036_attendance.up.sql"} {
		raw, err := migrations.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(raw)); err != nil {
			t.Fatal(path, err)
		}
	}
	var timestamp bool
	if err = tx.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute
 WHERE attrelid='pgmq.q_attendance_reports'::regclass AND attname='last_read_at'
 AND atttypid='timestamptz'::regtype AND NOT attnotnull AND NOT attisdropped)`).Scan(&timestamp); err != nil || !timestamp {
		t.Fatal("recreated attendance queue timestamp", timestamp, err)
	}
	var message int64
	if err := tx.QueryRow(f.ctx, `SELECT pgmq.send('attendance_reports','{"kind":"retained_fixture"}'::jsonb)`).Scan(&message); err != nil {
		t.Fatal(err)
	}
	guard, err := tx.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := migrations.ReadFile("migrations/000036_attendance.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, err = guard.Exec(f.ctx, string(raw))
	var rejected *pgconn.PgError
	blocked := errors.As(err, &rejected) && rejected.Code == "P0001" && rejected.Message == "attendance history requires explicit retention disposition before rollback"
	if err := guard.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if !blocked {
		t.Fatal("retained attendance history did not block rollback", err)
	}
	var retained bool
	if err := tx.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pgmq.q_attendance_reports WHERE msg_id=$1)", message).Scan(&retained); err != nil || !retained {
		t.Fatal("refused rollback lost attendance queue history", retained, err)
	}
}
