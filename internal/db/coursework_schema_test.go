package db_test

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableCourseworkMigrationRoundTrip(t *testing.T) {
	f := newFinanceFixture(t)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, path := range []string{
		"migrations/000048_submission_reader_contract.down.sql",
		"migrations/000028_coursework_submissions.down.sql",
		"migrations/000027_coursework_attachments.down.sql",
		"migrations/000027_coursework_attachments.up.sql",
		"migrations/000028_coursework_submissions.up.sql",
		"migrations/000048_submission_reader_contract.up.sql",
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatal(path, err)
		}
	}
	var forced bool
	if err = tx.QueryRow(f.ctx, "SELECT relforcerowsecurity FROM pg_class WHERE oid='app.attachment_work'::regclass").Scan(&forced); err != nil || !forced {
		t.Fatal("restored protections", forced, err)
	}
}

func TestDisposableCourseworkSchema(t *testing.T) {
	f := newFinanceFixture(t)
	for _, table := range []string{"coursework_materials", "coursework_material_revisions", "coursework_assignments", "coursework_assignment_revisions", "coursework_operations", "attachment_uploads", "attachment_parts", "attachment_work", "attachment_receipts", "attachment_scan_attempts", "attachment_scan_heads", "coursework_material_files", "attachment_download_grants", "coursework_assignment_reopens"} {
		var count int
		if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&count); err != nil {
			t.Fatal("missing runtime schema", table, err)
		}
		var rls, force bool
		if err := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&rls, &force); err != nil || !rls || !force {
			t.Fatal("private table", table, err)
		}
		for role, pool := range map[string]interface {
			QueryRow(context.Context, string, ...any) pgx.Row
			Begin(context.Context) (pgx.Tx, error)
		}{"owner": f.owner, "runtime": f.pool} {
			if err := pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&count); err != nil {
				t.Fatal("scoped role policy denied", role, table, err)
			}
			tx, err := pool.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, "SET LOCAL row_security=off"); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(f.ctx, "SELECT * FROM app."+table)
			_ = tx.Rollback(f.ctx)
			if err == nil {
				t.Fatal("role bypassed row security", role, table)
			}
		}
		if _, err := f.pool.Exec(f.ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime hard delete", table)
		}
	}
	material, foreign := uuid.NewString(), uuid.NewString()
	var course string
	if err := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{material, foreign} {
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, `INSERT INTO app.coursework_materials(id,course_id,batch_id,created_by,revision) VALUES($1,$2,$3,$4,1)`, id, course, f.request.BatchID, f.session.Account.ID); err == nil {
			_, err = tx.Exec(f.ctx, `INSERT INTO app.coursework_material_revisions(material_id,batch_id,revision,title,description,published,created_by) VALUES($1,$2,1,'Local material','Description',false,$3)`, id, f.request.BatchID, f.session.Account.ID)
		}
		if err != nil {
			tx.Rollback(f.ctx)
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	upload, receipt := uuid.NewString(), uuid.NewString()
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,material_id,purpose,filename,expected_bytes,expires_at) VALUES($1,$2,$3,$4,$5,'material','local.txt',3,clock_timestamp()+interval '1 hour')`, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, material); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,material_id,purpose,object_key,object_etag,sha256,byte_length) VALUES($1,$2,$3,$4,$5,'material',$6,'frozen',decode(repeat('ab',32),'hex'),3)`, receipt, upload, f.session.Account.ID, f.request.BatchID, material, "frozen/"+upload+"/"+uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO app.coursework_material_files(material_id,batch_id,revision,receipt_id) VALUES($1,$2,1,$3)`, foreign, f.request.BatchID, receipt); err == nil {
		t.Fatal("foreign material receipt accepted")
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO app.coursework_material_files(material_id,batch_id,revision,receipt_id) VALUES($1,$2,1,$3)`, material, f.request.BatchID, receipt); err != nil {
		t.Fatal("owned receipt denied", err)
	}
	for _, query := range []string{"UPDATE app.attachment_receipts SET byte_length=4 WHERE id=$1", "UPDATE app.attachment_receipts SET received_at=clock_timestamp() WHERE id=$1", "UPDATE app.attachment_receipts SET object_key='staging/changed' WHERE id=$1"} {
		if _, err := f.owner.Exec(f.ctx, query, receipt); err == nil {
			t.Fatal("immutable receipt changed", query)
		}
	}
}
