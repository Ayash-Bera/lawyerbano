package db_test

import (
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"os"
	"testing"
)

func TestDisposableFollowupSchemaRolesAndReversal(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	other := f.actor(t, "super_admin")
	f.order(t)
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	e, err := s.CreateExport(f.ctx, super, uuid.NewString(), followup.ExportRequest{Query: followupQuery()})
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(f.ctx, super, followupQuery())
	if err != nil || len(events.Events) == 0 {
		t.Fatal(events, err)
	}
	event := events.Events[0]
	_, err = s.MarkRead(f.ctx, super, uuid.NewString(), followup.ReadRequest{Query: followupQuery(), EventID: event.ID, Version: event.Version, Read: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"followup_exports", "followup_export_rows", "followup_read_markers", "followup_read_history"} {
		var enabled, forced bool
		if err = f.owner.QueryRow(f.ctx, "SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&enabled, &forced); err != nil || !enabled || !forced {
			t.Fatal("forced RLS", table, err)
		}
		var count int
		if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&count); err != nil || count != 0 {
			t.Fatal("unbound runtime read", table, count, err)
		}
		if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&count); err != nil || count != 0 {
			t.Fatal("owner bypass", table, count, err)
		}
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, "SELECT set_config('app.followup_actor',$1,true)", super.Account.ID); err != nil {
			t.Fatal(err)
		}
		if err = tx.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&count); err != nil || count == 0 {
			t.Fatal("authorized runtime read", table, count, err)
		}
		if _, err = tx.Exec(f.ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime delete", table)
		}
		tx.Rollback(f.ctx)
	}
	for _, table := range []string{"followup_exports", "followup_export_rows", "followup_read_history"} {
		if _, err = f.pool.Exec(f.ctx, "UPDATE app."+table+" SET actor_id=actor_id"); err == nil {
			t.Fatal("mutable export/audit", table)
		}
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "SELECT set_config('app.followup_actor',$1,true)", other.Account.ID); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(f.ctx, `INSERT INTO app.followup_export_rows(export_id,actor_id,ordinal,source_kind,source_id,account_id) VALUES($1,$2,1,'account',$2,$2)`, e.ID, other.Account.ID)
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != "23503" {
		t.Fatal("foreign export composite FK", err)
	}
	tx.Rollback(f.ctx)
	foreign := announcementBatch(t, f, super, true)
	var foreignCourse string
	if err = f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", foreign.request.BatchID).Scan(&foreignCourse); err != nil {
		t.Fatal(err)
	}
	tx, err = f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "SELECT set_config('app.followup_actor',$1,true)", super.Account.ID); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(f.ctx, `INSERT INTO app.followup_exports(id,actor_id,request_hash,scope_kind,course_id,batch_id,query,proof,as_of,expires_at,row_count,csv,csv_hash)
 SELECT $2,actor_id,request_hash,'batch',$3,$4,query,proof,as_of,expires_at,row_count,csv,csv_hash FROM app.followup_exports WHERE id=$1`, e.ID, uuid.NewString(), foreignCourse, f.request.BatchID)
	if !errors.As(err, &pgerr) || pgerr.Code != "23503" {
		t.Fatal("export course/batch mismatch accepted", err)
	}
	tx.Rollback(f.ctx)
	for _, assignment := range []string{"actor_id=actor_id", "event_id=event_id", "revision=revision+2"} {
		tx, err = f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, "SELECT set_config('app.followup_actor',$1,true)", super.Account.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, "UPDATE app.followup_read_markers SET "+assignment); err == nil {
			t.Fatal("invalid marker transition", assignment)
		}
		tx.Rollback(f.ctx)
	}
	ownerTx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerTx.Rollback(f.ctx)
	for _, name := range []string{"000031_staff_followup.down.sql", "000031_staff_followup.up.sql"} {
		raw, e := os.ReadFile("migrations/" + name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = ownerTx.Exec(f.ctx, string(raw)); e != nil {
			t.Fatal(name, e)
		}
	}
	if err = ownerTx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Download(f.ctx, super, e.ID); err != nil {
		t.Fatal("migration rollback lost snapshot", err)
	}
}
