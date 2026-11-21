package db_test

import (
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableAttachmentWorkProvenance(t *testing.T) {
	f := exportFixture(t)
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	m, err := store.CreateMaterial(f.ctx, f.session, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Work fixture"})
	if err != nil {
		t.Fatal(err)
	}
	upload, other, work := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{upload, other} {
		if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,material_id,purpose,filename,expected_bytes,expires_at) VALUES($1,$2,$3,$4,$5,'material','notes.txt',3,clock_timestamp()+interval '1 hour')`, id, f.session.Account.ID, f.session.ID, f.request.BatchID, m.MaterialID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_finalize','complete',1,20000)`, work, upload); err != nil {
		t.Fatal(err)
	}
	deny := func(begin func() (pgx.Tx, error), change string) {
		t.Helper()
		tx, err := begin()
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(f.ctx, "UPDATE app.attachment_work SET "+change+" WHERE id=$1", work)
		_ = tx.Rollback(f.ctx)
		if err == nil {
			t.Errorf("work mutation accepted: %s", change)
		}
	}
	for _, change := range []string{"id='" + uuid.NewString() + "'", "upload_id='" + other + "'", "kind='attachment_cleanup'", "operation_generation=2", "expected_revision=2", "created_at=clock_timestamp()", "message_id=101", "read_count=1", "lease_generation=1", "lease_until=clock_timestamp()+interval '1 minute'", "completed_at=clock_timestamp()", "state='running'"} {
		deny(func() (pgx.Tx, error) { return f.pool.Begin(f.ctx) }, change)
	}
	// Owner-controlled queue claims must remain possible without allowing identity rewrites.
	if _, err = f.owner.Exec(f.ctx, `UPDATE app.attachment_work SET state='running',message_id=100,read_count=1,lease_generation=1,lease_until=clock_timestamp()+interval '30 seconds' WHERE id=$1`, work); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"id='" + uuid.NewString() + "'", "upload_id='" + other + "'", "kind='attachment_cleanup'", "operation_generation=2", "expected_revision=2", "created_at=clock_timestamp()", "message_id=101"} {
		deny(func() (pgx.Tx, error) { return f.owner.Begin(f.ctx) }, change)
	}
	tag, err := f.pool.Exec(f.ctx, `UPDATE app.attachment_work SET phase='freeze',source_etag='original',source_version='v1',prepared_hash=decode(repeat('ab',32),'hex') WHERE id=$1 AND state='running' AND lease_generation=1 AND read_count=1 AND lease_until>clock_timestamp()`, work)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("prepared original freeze refused", tag, err)
	}
	for _, change := range []string{"source_etag='changed'", "source_version='v2'", "prepared_hash=decode(repeat('cd',32),'hex')", "prepared_hash=NULL", "phase='complete'", "state='pending'"} {
		deny(func() (pgx.Tx, error) { return f.pool.Begin(f.ctx) }, change)
	}
	tag, err = f.pool.Exec(f.ctx, `UPDATE app.attachment_work SET state='uncertain',reason='response_lost' WHERE id=$1 AND state='running' AND lease_generation=1 AND read_count=1 AND lease_until>clock_timestamp()`, work)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("uncertain original operation refused", tag, err)
	}
	tag, err = f.pool.Exec(f.ctx, `UPDATE app.attachment_work SET state='complete' WHERE id=$1 AND state='uncertain' AND lease_generation=2 AND read_count=1 AND lease_until>clock_timestamp()`, work)
	if err != nil || tag.RowsAffected() != 0 {
		t.Fatal("stale CAS advanced work", tag, err)
	}
	tag, err = f.pool.Exec(f.ctx, `UPDATE app.attachment_work SET state='complete' WHERE id=$1 AND state='uncertain' AND lease_generation=1 AND read_count=1 AND lease_until>clock_timestamp()`, work)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal("reconciled original operation refused", tag, err)
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.attachment_work SET state='running' WHERE id=$1", work); err == nil {
		t.Fatal("completed work reopened")
	}
}
