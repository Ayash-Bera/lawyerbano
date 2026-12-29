package db

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDisposablePGMQBootstrapPrivileges(t *testing.T) {
	f := newLiveTestFixture(t)
	var extensionAdmin, appOwner, ownerCreate, runtimeSchema, runtimeHelper, publicHelper bool
	err := f.owner.QueryRow(f.ctx, `SELECT
 (SELECT extowner<>'lawyerbano_owner'::regrole FROM pg_extension WHERE extname='pgmq'),
 (SELECT nspowner='lawyerbano_owner'::regrole FROM pg_namespace WHERE nspname='app'),
 has_schema_privilege('lawyerbano_owner','pgmq','CREATE'),
 has_schema_privilege('lawyerbano_app','pgmq','USAGE'),
 has_function_privilege('lawyerbano_app','lawyerbano_bootstrap.create_queue(text)','EXECUTE'),
 EXISTS(SELECT 1 FROM pg_proc p CROSS JOIN LATERAL aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner))) a
  WHERE p.pronamespace='lawyerbano_bootstrap'::regnamespace AND a.grantee=0 AND a.privilege_type='EXECUTE')`).Scan(&extensionAdmin, &appOwner, &ownerCreate, &runtimeSchema, &runtimeHelper, &publicHelper)
	if err != nil || !extensionAdmin || !appOwner || ownerCreate || runtimeSchema || runtimeHelper || publicHelper {
		t.Fatal("queue bootstrap authority", extensionAdmin, appOwner, ownerCreate, runtimeSchema, runtimeHelper, publicHelper, err)
	}
	for _, queue := range []string{"lawyerbano_jobs", "lawyerbano_notifications", "live_media_ingest", "attendance_reports"} {
		var tables int
		var adminOwned, ownerTrigger, ownerSequence bool
		err := f.owner.QueryRow(f.ctx, `SELECT count(*),bool_and(c.relowner=(SELECT extowner FROM pg_extension WHERE extname='pgmq')),
 bool_or(CASE WHEN c.relkind='S' THEN false ELSE has_table_privilege('lawyerbano_owner',c.oid,'TRIGGER') END),
 bool_or(CASE WHEN c.relkind='S' THEN has_sequence_privilege('lawyerbano_owner',c.oid,'USAGE,SELECT,UPDATE') ELSE false END)
 FROM pg_class c WHERE c.relnamespace='pgmq'::regnamespace AND c.relname=ANY($1::text[])`, []string{"q_" + queue, "a_" + queue, "q_" + queue + "_msg_id_seq"}).Scan(&tables, &adminOwned, &ownerTrigger, &ownerSequence)
		if err != nil || tables != 3 || !adminOwned || ownerTrigger || ownerSequence {
			t.Fatal("queue infrastructure ownership", queue, tables, adminOwned, ownerTrigger, ownerSequence, err)
		}
	}
	for _, statement := range []string{
		"SELECT lawyerbano_bootstrap.create_queue('outside_scope')",
		"SELECT lawyerbano_bootstrap.create_queue(NULL)",
		"SELECT lawyerbano_bootstrap.drop_queue('outside_scope')",
		"SELECT pgmq.create('outside_scope')",
		"SELECT pgmq.drop_queue('lawyerbano_jobs')",
		"CREATE TABLE pgmq.forbidden(id integer)",
		"ALTER TABLE pgmq.q_lawyerbano_jobs ADD COLUMN forbidden text",
		"DELETE FROM pgmq.meta WHERE false",
		"SELECT nextval('pgmq.q_lawyerbano_jobs_msg_id_seq')",
		"SELECT last_value FROM pgmq.q_lawyerbano_jobs_msg_id_seq",
		"SELECT setval('pgmq.q_lawyerbano_jobs_msg_id_seq',1)",
		"CREATE OR REPLACE FUNCTION lawyerbano_bootstrap.create_queue(text) RETURNS void LANGUAGE sql AS 'SELECT pg_catalog.pg_sleep(0)'",
	} {
		_, err := f.owner.Exec(f.ctx, statement)
		var denied *pgconn.PgError
		if !errors.As(err, &denied) || denied.Code != "42501" {
			t.Fatalf("migration owner permitted privileged statement or wrong denial: %s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		"SELECT lawyerbano_bootstrap.create_queue('lawyerbano_jobs')",
		"SELECT lawyerbano_bootstrap.drop_queue('lawyerbano_jobs')",
		"SELECT * FROM pgmq.q_lawyerbano_jobs",
		"SELECT * FROM pgmq.q_lawyerbano_notifications",
		"SELECT * FROM pgmq.q_live_media_ingest",
		"SELECT * FROM pgmq.q_attendance_reports",
	} {
		_, err := f.store.pool.Exec(f.ctx, statement)
		var denied *pgconn.PgError
		if !errors.As(err, &denied) || denied.Code != "42501" {
			t.Fatalf("runtime permitted infrastructure access or wrong denial: %s: %v", statement, err)
		}
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(f.ctx, `CREATE TEMP TABLE pg_extension(extname text,extowner oid);
 SET LOCAL search_path=pg_temp,public;
 SELECT lawyerbano_bootstrap.create_queue('lawyerbano_jobs')`); err != nil {
		t.Fatal("caller search path affected privileged queue setup", err)
	}
}

func TestDisposablePGMQBootstrapRejectsPrivilegeDrift(t *testing.T) {
	f := newLiveTestFixture(t)
	parsed, err := url.Parse(os.Getenv("TEST_MIGRATION_DATABASE_URL"))
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/lawyerbano_test" {
		t.Fatal("requires isolated disposable database")
	}
	parsed.User = url.UserPassword("postgres", "local-admin-only")
	admin, err := pgx.Connect(f.ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	for _, mutation := range []string{
		"GRANT CREATE ON SCHEMA pgmq TO lawyerbano_owner",
		"ALTER TABLE pgmq.q_lawyerbano_jobs OWNER TO lawyerbano_owner",
	} {
		for _, function := range []string{"create_queue", "drop_queue"} {
			tx, err := admin.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, mutation+"; SET LOCAL ROLE lawyerbano_owner"); err != nil {
				tx.Rollback(context.Background())
				t.Fatal(err)
			}
			_, err = tx.Exec(f.ctx, "SELECT lawyerbano_bootstrap."+function+"('lawyerbano_jobs')")
			var denied *pgconn.PgError
			rejected := errors.As(err, &denied) && denied.Message == "queue infrastructure ownership changed"
			if err := tx.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !rejected {
				t.Fatal("privileged lifecycle accepted infrastructure drift", mutation, function, err)
			}
		}
	}
}

func TestDisposablePGMQNotificationAndIngestRecreation(t *testing.T) {
	for _, target := range []struct{ version, migration, queue string }{
		{"000034", "000034_notifications", "lawyerbano_notifications"},
		{"000035", "000035_media_ingest", "live_media_ingest"},
	} {
		t.Run(target.queue, func(t *testing.T) {
			f := newLiveTestFixture(t)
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
				if !strings.HasSuffix(name, ".down.sql") || name[:6] < target.version {
					continue
				}
				raw, err := migrations.ReadFile("migrations/" + name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(f.ctx, string(raw)); err != nil {
					t.Fatal("remove dependent migration in rollback transaction", name, err)
				}
			}
			raw, err := migrations.ReadFile("migrations/" + target.migration + ".up.sql")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(f.ctx, string(raw)); err != nil {
				t.Fatal("recreate queue migration", target.migration, err)
			}
			var owned, held bool
			err = tx.QueryRow(f.ctx, `SELECT
 (SELECT c.relowner=(SELECT extowner FROM pg_extension WHERE extname='pgmq')
  FROM pg_class c WHERE c.relnamespace='pgmq'::regnamespace AND c.relname=$1),
 (SELECT held FROM app.recovery_barrier)`, "q_"+target.queue).Scan(&owned, &held)
			if err != nil || !owned || !held {
				t.Fatal("recreated infrastructure ownership or recovery hold", owned, held, err)
			}
		})
	}
}
