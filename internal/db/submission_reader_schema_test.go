package db_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const submissionSchemaPath = "migrations/000048_submission_reader_contract."

func submissionSchemaSQL(t *testing.T, direction string) string {
	t.Helper()
	body, err := os.ReadFile(submissionSchemaPath + direction + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// This fixture checks the closed source contract, not PostgreSQL execution.
func submissionSchemaContract(up, down string) error {
	tables := regexp.MustCompile(`CREATE TABLE app\.([a-z_]+)`).FindAllStringSubmatch(up, -1)
	var names []string
	for _, table := range tables {
		names = append(names, table[1])
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"coursework_submission_files", "coursework_submission_revisions", "coursework_submissions"}) {
		return fmt.Errorf("table scope: %v", names)
	}
	additions := regexp.MustCompile(`ADD COLUMN ([a-z_]+) ([a-z0-9]+)`).FindAllStringSubmatch(up, -1)
	var columns []string
	for _, column := range additions {
		columns = append(columns, column[1]+" "+column[2])
	}
	slices.Sort(columns)
	expected := []string{"assignment_id uuid", "assignment_revision bigint", "assignment_revision bigint", "assignment_revision bigint", "submission_id uuid", "submission_owner_id uuid", "submission_password_reset text", "submission_revision bigint", "submission_session_generation bigint", "submission_session_hash bytea"}
	if !slices.Equal(columns, expected) {
		return fmt.Errorf("column scope: %v", columns)
	}
	compact := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	u, d := compact(up), compact(down)
	for _, required := range []string{
		"LOCK TABLE app.attachment_uploads,app.attachment_receipts,app.attachment_download_grants,app.coursework_operations IN ACCESS EXCLUSIVE MODE",
		"WHERE purpose='submission'", "original assignment revision is unbound", "unsupported grant without complete material identity",
		"FOREIGN KEY(operation_id,assignment_id,batch_id,owner_id,operation_kind) REFERENCES app.coursework_operations(id,assignment_id,batch_id,actor_id,kind) DEFERRABLE INITIALLY DEFERRED",
		"FOREIGN KEY(upload_id,assignment_id,batch_id,owner_id,assignment_revision) REFERENCES app.attachment_uploads(id,assignment_id,batch_id,owner_id,assignment_revision)",
		"FOREIGN KEY(receipt_id,assignment_id,batch_id,owner_id,assignment_revision) REFERENCES app.attachment_receipts(id,assignment_id,batch_id,owner_id,assignment_revision)",
		"FOREIGN KEY(submission_id,submission_revision,receipt_id,assignment_id,batch_id,submission_owner_id,assignment_revision) REFERENCES app.coursework_submission_files(submission_id,revision,receipt_id,assignment_id,batch_id,owner_id,assignment_revision)",
		"UNIQUE(assignment_id,owner_id)", "UNIQUE(submission_id,revision,position)", "CHECK(file_count BETWEEN 1 AND 20)", "CHECK(byte_length BETWEEN 1 AND 524288000)",
		"NEW.assignment_revision IS DISTINCT FROM OLD.assignment_revision", "NEW.revision<>OLD.revision+1", "NEW.revision<>1",
		"material_id IS NULL AND material_revision IS NULL", "material_id IS NOT NULL AND material_revision IS NOT NULL", "octet_length(submission_session_hash)=32",
		"GRANT UPDATE(revision) ON app.coursework_submissions TO lawyerbano_runtime",
		"clock_timestamp()>=due", "FOR SHARE OF h,s",
	} {
		if !strings.Contains(u, required) {
			return fmt.Errorf("missing protection: %s", required)
		}
	}
	for _, table := range names {
		for _, protection := range []string{"ENABLE ROW LEVEL SECURITY", "FORCE ROW LEVEL SECURITY"} {
			if !strings.Contains(u, "ALTER TABLE app."+table+" "+protection) {
				return fmt.Errorf("missing %s on %s", protection, table)
			}
		}
		if !strings.Contains(d, "EXISTS(SELECT 1 FROM app."+table+")") || !strings.Contains(d, "DROP TABLE app."+table) {
			return fmt.Errorf("rollback protection: %s", table)
		}
	}
	historical := regexp.MustCompile(`(?s)CREATE FUNCTION app\.valid_submission_manifest\(.*?AS \$\$(.*?)\$\$;`).FindStringSubmatch(up)
	if len(historical) != 2 || strings.Contains(historical[1], "clock_timestamp") || strings.Contains(historical[1], "now()") || !strings.Contains(historical[1], "o.created_at<a.due_at") {
		return errors.New("historical evidence depends on current clock or omits original operation")
	}
	for _, trigger := range []string{"coursework_submission_manifest_complete", "coursework_submission_file_complete", "coursework_submission_manifest_admission", "coursework_submission_file_admission"} {
		if !regexp.MustCompile(`CREATE CONSTRAINT TRIGGER ` + trigger + `[^;]+DEFERRABLE INITIALLY DEFERRED`).MatchString(up) {
			return fmt.Errorf("missing deferred trigger: %s", trigger)
		}
	}
	for _, kind := range []string{"material_create", "material_edit", "material_publish", "material_remove", "upload_create", "upload_parts", "upload_complete", "upload_cancel", "download_issue", "assignment_create", "assignment_edit", "assignment_publish", "assignment_reopen"} {
		if !strings.Contains(u, "'"+kind+"'") || !strings.Contains(d, "'"+kind+"'") {
			return fmt.Errorf("lost operation kind: %s", kind)
		}
	}
	for _, forbidden := range []string{"DISABLE TRIGGER", "SECURITY DEFINER", "session_replication_role", "ADD COLUMN submission_id uuid DEFAULT", "UPDATE app.attachment_receipts", "UPDATE app.attachment_uploads", "CREATE OR REPLACE", "CASCADE"} {
		if strings.Contains(up+down, forbidden) {
			return fmt.Errorf("forbidden migration operation: %s", forbidden)
		}
	}
	if strings.Index(u, "preflight refused") > strings.Index(u, "ADD COLUMN") || strings.Index(d, "rollback refused") > strings.Index(d, "DROP COLUMN") {
		return errors.New("refusal occurs after mutation")
	}
	return nil
}

func TestSubmissionReaderSchemaContract(t *testing.T) {
	up, down := submissionSchemaSQL(t, "up"), submissionSchemaSQL(t, "down")
	if err := submissionSchemaContract(up, down); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ name, old, replacement string }{
		{"foreign owner", "REFERENCES app.attachment_receipts(id,assignment_id,batch_id,owner_id,assignment_revision)", "REFERENCES app.attachment_receipts(id,assignment_id,batch_id,assignment_revision)"},
		{"early operation FK", "REFERENCES app.coursework_operations(id,assignment_id,batch_id,actor_id,kind) DEFERRABLE INITIALLY DEFERRED", "REFERENCES app.coursework_operations(id,assignment_id,batch_id,actor_id,kind)"},
		{"historical clock", "o.created_at<a.due_at", "clock_timestamp()<a.due_at"},
		{"missing RLS", "coursework_submission_files FORCE ROW LEVEL SECURITY", "coursework_submission_files NO FORCE ROW LEVEL SECURITY"},
		{"open discriminator", "material_id IS NULL AND material_revision IS NULL", "material_id IS NULL"},
		{"extra column", "ADD COLUMN submission_id uuid,", "ADD COLUMN submission_id uuid, ADD COLUMN extra_id uuid,"},
		{"revision rewrite", "NEW.assignment_revision IS DISTINCT FROM OLD.assignment_revision", "false"},
		{"missing original window", "o.created_at<a.due_at", "true"},
	} {
		t.Run(change.name, func(t *testing.T) {
			mutated := strings.Replace(up, change.old, change.replacement, 1)
			if mutated == up || submissionSchemaContract(mutated, down) == nil {
				t.Fatal("negative fixture escaped contract validation")
			}
		})
	}
}

func submissionSchemaExec(t *testing.T, ctx context.Context, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func submissionSchemaReject(t *testing.T, ctx context.Context, tx pgx.Tx, code, sql string, args ...any) {
	t.Helper()
	submissionSchemaExec(t, ctx, tx, "SAVEPOINT rejection")
	_, err := tx.Exec(ctx, sql, args...)
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != code {
		t.Fatalf("expected SQLSTATE %s, got %v", code, err)
	}
	submissionSchemaExec(t, ctx, tx, "ROLLBACK TO SAVEPOINT rejection")
	submissionSchemaExec(t, ctx, tx, "RELEASE SAVEPOINT rejection")
}

func TestDisposableSubmissionReaderSchema(t *testing.T) {
	f := newFinanceFixture(t)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	exec := func(sql string, args ...any) { submissionSchemaExec(t, f.ctx, tx, sql, args...) }
	reject := func(code, sql string, args ...any) { submissionSchemaReject(t, f.ctx, tx, code, sql, args...) }
	up, down := submissionSchemaSQL(t, "up"), submissionSchemaSQL(t, "down")
	exec(down)
	exec(up)
	for _, table := range []string{"coursework_submissions", "coursework_submission_revisions", "coursework_submission_files"} {
		var rls, forced, canDelete, broadUpdate bool
		if err := tx.QueryRow(f.ctx, `SELECT relrowsecurity,relforcerowsecurity,has_table_privilege('lawyerbano_runtime',oid,'DELETE'),has_table_privilege('lawyerbano_runtime',oid,'UPDATE') FROM pg_class WHERE oid=$1::regclass`, "app."+table).Scan(&rls, &forced, &canDelete, &broadUpdate); err != nil || !rls || !forced || canDelete || broadUpdate {
			t.Fatal("schema privileges", table, rls, forced, canDelete, broadUpdate, err)
		}
	}
	var canConsume, canRewrite bool
	if err := tx.QueryRow(f.ctx, `SELECT has_column_privilege('lawyerbano_runtime','app.attachment_download_grants','consumed_at','UPDATE'),has_column_privilege('lawyerbano_runtime','app.attachment_download_grants','submission_session_hash','UPDATE')`).Scan(&canConsume, &canRewrite); err != nil || !canConsume || canRewrite {
		t.Fatal("grant column privileges", canConsume, canRewrite, err)
	}
	assignment, upload, receipt, submission, operation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO app.coursework_assignments(id,course_id,batch_id,created_by,revision) SELECT $1,course_id,id,$2,1 FROM app.batches WHERE id=$3`, assignment, f.session.Account.ID, f.request.BatchID)
	exec(`INSERT INTO app.coursework_assignment_revisions(assignment_id,batch_id,revision,title,instructions,opens_at,due_at,maximum_marks,published,created_by) VALUES($1,$2,1,'Schema fixture','Original window',clock_timestamp()-interval '1 hour',clock_timestamp()+interval '1 hour',10,true,$3)`, assignment, f.request.BatchID, f.session.Account.ID)
	exec("SET CONSTRAINTS ALL IMMEDIATE")
	exec("SET CONSTRAINTS ALL DEFERRED")
	uploadSQL := `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,assignment_id,purpose,filename,expected_bytes,expires_at,assignment_revision) VALUES($1,$2,$3,$4,$5,'submission','fixture.txt',3,clock_timestamp()+interval '1 hour',$6)`
	reject("23514", uploadSQL, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, assignment, nil)
	reject("23514", uploadSQL, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, assignment, 0)
	exec(uploadSQL, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, assignment, 1)
	reject("23514", `UPDATE app.attachment_uploads SET assignment_revision=2 WHERE id=$1`, upload)
	exec(`INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,assignment_id,purpose,object_key,object_etag,sha256,byte_length,assignment_revision) VALUES($1,$2,$3,$4,$5,'submission',$6,'original',decode(repeat('ab',32),'hex'),3,1)`, receipt, upload, f.session.Account.ID, f.request.BatchID, assignment, "frozen/"+upload+"/"+uuid.NewString())
	reject("55000", `UPDATE app.attachment_receipts SET assignment_revision=2 WHERE id=$1`, receipt)
	reject("23514", `INSERT INTO app.coursework_submissions(id,assignment_id,batch_id,owner_id,revision) VALUES($1,$2,$3,$4,2)`, submission, assignment, f.request.BatchID, f.session.Account.ID)
	exec(`INSERT INTO app.coursework_submissions(id,assignment_id,batch_id,owner_id,revision) VALUES($1,$2,$3,$4,1)`, submission, assignment, f.request.BatchID, f.session.Account.ID)
	exec(`INSERT INTO app.coursework_submission_revisions(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision,operation_id,file_count,byte_length) VALUES($1,1,$2,$3,$4,1,$5,1,3)`, submission, assignment, f.request.BatchID, f.session.Account.ID, operation)
	exec(`INSERT INTO app.coursework_submission_files(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision,position,receipt_id) VALUES($1,1,$2,$3,$4,1,1,$5)`, submission, assignment, f.request.BatchID, f.session.Account.ID, receipt)
	reject("23514", "SET CONSTRAINTS app.coursework_submission_manifest_complete IMMEDIATE")
	exec(`INSERT INTO app.coursework_operations(id,actor_id,session_id,kind,batch_id,assignment_id,request_hash,result_body) VALUES($1,$2,$3,'submission_commit',$4,$5,decode(repeat('cd',32),'hex'),'{}')`, operation, f.session.Account.ID, f.session.ID, f.request.BatchID, assignment)
	exec("SET CONSTRAINTS ALL IMMEDIATE")
	var valid bool
	if err := tx.QueryRow(f.ctx, `SELECT app.valid_submission_manifest($1,1)`, submission).Scan(&valid); err != nil || !valid {
		t.Fatal("original manifest", valid, err)
	}
	reject("23514", `UPDATE app.coursework_submissions SET revision=3 WHERE id=$1`, submission)
	reject("55000", `UPDATE app.coursework_submission_revisions SET received_at=clock_timestamp() WHERE submission_id=$1`, submission)
	reject("55000", `DELETE FROM app.coursework_submission_files WHERE submission_id=$1`, submission)
	reject("23505", `INSERT INTO app.coursework_submissions(id,assignment_id,batch_id,owner_id,revision) VALUES($1,$2,$3,$4,1)`, uuid.NewString(), assignment, f.request.BatchID, f.session.Account.ID)
	grantSQL := `INSERT INTO app.attachment_download_grants(token_hash,operation_id,account_id,session_id,receipt_id,batch_id,authorization_revision,issued_at,expires_at,submission_id,submission_revision,assignment_id,assignment_revision,submission_owner_id,submission_session_generation,submission_session_hash,submission_password_reset) VALUES($1,$2,$3,$4,$5,$6,1,clock_timestamp(),clock_timestamp()+interval '30 seconds',$7,1,$8,1,$3,1,decode(repeat('ef',32),'hex'),'original-reset')`
	token, grantOperation := []byte(strings.Repeat("g", 32)), uuid.NewString()
	exec(grantSQL, token, grantOperation, f.session.Account.ID, f.session.ID, receipt, f.request.BatchID, submission, assignment)
	reject("23505", grantSQL, []byte(strings.Repeat("h", 32)), grantOperation, f.session.Account.ID, f.session.ID, receipt, f.request.BatchID, submission, assignment)
	reject("23514", `UPDATE app.attachment_download_grants SET submission_session_hash=decode(repeat('aa',32),'hex'),consumed_at=clock_timestamp() WHERE token_hash=$1`, token)
	exec(`UPDATE app.attachment_download_grants SET consumed_at=clock_timestamp() WHERE token_hash=$1`, token)
	reject("23514", `UPDATE app.attachment_download_grants SET consumed_at=clock_timestamp() WHERE token_hash=$1`, token)
	reject("23514", `UPDATE app.attachment_download_grants SET consumed_at=NULL WHERE token_hash=$1`, token)
	reject("23514", `INSERT INTO app.attachment_download_grants(token_hash,operation_id,account_id,session_id,receipt_id,batch_id,authorization_revision,expires_at) VALUES($1,$2,$3,$4,$5,$6,1,clock_timestamp()+interval '30 seconds')`, []byte(strings.Repeat("i", 32)), uuid.NewString(), f.session.Account.ID, f.session.ID, receipt, f.request.BatchID)
	reject("23514", down)
}

func TestDisposableSubmissionReaderHistoricalWindow(t *testing.T) {
	f := newFinanceFixture(t)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	exec := func(sql string, args ...any) { submissionSchemaExec(t, f.ctx, tx, sql, args...) }
	assignment, upload, receipt, submission, operation := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	var now time.Time
	if err := tx.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO app.coursework_assignments(id,course_id,batch_id,created_by,revision) SELECT $1,course_id,id,$2,1 FROM app.batches WHERE id=$3`, assignment, f.session.Account.ID, f.request.BatchID)
	exec(`INSERT INTO app.coursework_assignment_revisions(assignment_id,batch_id,revision,title,instructions,opens_at,due_at,maximum_marks,published,created_by) VALUES($1,$2,1,'Historical fixture','Original window',$3,$4,10,true,$5)`, assignment, f.request.BatchID, now.Add(-2*time.Hour), now.Add(-time.Hour), f.session.Account.ID)
	exec(`INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,assignment_id,purpose,filename,expected_bytes,created_at,expires_at,assignment_revision) VALUES($1,$2,$3,$4,$5,'submission','historical.txt',3,$6,$7,1)`, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, assignment, now.Add(-2*time.Hour), now.Add(-time.Hour))
	exec(`INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,assignment_id,purpose,object_key,object_etag,sha256,byte_length,assignment_revision,received_at) VALUES($1,$2,$3,$4,$5,'submission',$6,'original',decode(repeat('ab',32),'hex'),3,1,$7)`, receipt, upload, f.session.Account.ID, f.request.BatchID, assignment, "frozen/"+upload+"/"+uuid.NewString(), now.Add(-90*time.Minute))
	exec(`INSERT INTO app.coursework_submissions(id,assignment_id,batch_id,owner_id,revision) VALUES($1,$2,$3,$4,1)`, submission, assignment, f.request.BatchID, f.session.Account.ID)
	exec(`INSERT INTO app.coursework_submission_revisions(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision,operation_id,file_count,byte_length,received_at) VALUES($1,1,$2,$3,$4,1,$5,1,3,$6)`, submission, assignment, f.request.BatchID, f.session.Account.ID, operation, now.Add(-80*time.Minute))
	exec(`INSERT INTO app.coursework_submission_files(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision,position,receipt_id) VALUES($1,1,$2,$3,$4,1,1,$5)`, submission, assignment, f.request.BatchID, f.session.Account.ID, receipt)
	exec(`INSERT INTO app.coursework_operations(id,actor_id,session_id,kind,batch_id,assignment_id,request_hash,result_body,created_at) VALUES($1,$2,$3,'submission_commit',$4,$5,decode(repeat('cd',32),'hex'),'{}',$6)`, operation, f.session.Account.ID, f.session.ID, f.request.BatchID, assignment, now.Add(-80*time.Minute))
	var valid bool
	if err := tx.QueryRow(f.ctx, "SELECT app.valid_submission_manifest($1,1)", submission).Scan(&valid); err != nil || !valid {
		t.Fatal("retained original evidence was evaluated against current clock", valid, err)
	}
	submissionSchemaReject(t, f.ctx, tx, "23514", "SET CONSTRAINTS ALL IMMEDIATE")
}

func TestDisposableSubmissionReaderPreflightAndMaterial(t *testing.T) {
	for _, legacy := range []string{"material", "unbound upload", "unbound receipt", "unbound grant"} {
		t.Run(legacy, func(t *testing.T) {
			f := newFinanceFixture(t)
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			exec := func(sql string, args ...any) { submissionSchemaExec(t, f.ctx, tx, sql, args...) }
			up, down := submissionSchemaSQL(t, "up"), submissionSchemaSQL(t, "down")
			exec(down)
			material, assignment, upload, receipt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			purpose, parentColumn, parentID := "material", "material_id", material
			if legacy == "unbound upload" || legacy == "unbound receipt" {
				purpose, parentColumn, parentID = "submission", "assignment_id", assignment
				exec(`INSERT INTO app.coursework_assignments(id,course_id,batch_id,created_by,revision) SELECT $1,course_id,id,$2,1 FROM app.batches WHERE id=$3`, assignment, f.session.Account.ID, f.request.BatchID)
				exec(`INSERT INTO app.coursework_assignment_revisions(assignment_id,batch_id,revision,title,instructions,opens_at,due_at,maximum_marks,published,created_by) VALUES($1,$2,1,'Legacy fixture','Revision must not be inferred',clock_timestamp()-interval '1 hour',clock_timestamp()+interval '1 hour',10,true,$3)`, assignment, f.request.BatchID, f.session.Account.ID)
			} else {
				exec(`INSERT INTO app.coursework_materials(id,course_id,batch_id,created_by,revision) SELECT $1,course_id,id,$2,1 FROM app.batches WHERE id=$3`, material, f.session.Account.ID, f.request.BatchID)
				exec(`INSERT INTO app.coursework_material_revisions(material_id,batch_id,revision,title,description,published,created_by) VALUES($1,$2,1,'Material fixture','Retain existing grant behavior',true,$3)`, material, f.request.BatchID, f.session.Account.ID)
			}
			exec(`INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,`+parentColumn+`,purpose,filename,expected_bytes,expires_at) VALUES($1,$2,$3,$4,$5,$6,'legacy.txt',3,clock_timestamp()+interval '1 hour')`, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, parentID, purpose)
			if legacy != "unbound upload" {
				exec(`INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,`+parentColumn+`,purpose,object_key,object_etag,sha256,byte_length) VALUES($1,$2,$3,$4,$5,$6,$7,'original',decode(repeat('ab',32),'hex'),3)`, receipt, upload, f.session.Account.ID, f.request.BatchID, parentID, purpose, "frozen/"+upload+"/"+uuid.NewString())
			}
			token := []byte(strings.Repeat("m", 32))
			if purpose == "material" {
				var materialID, materialRevision any = material, 1
				if legacy == "unbound grant" {
					materialID, materialRevision = nil, nil
				}
				exec(`INSERT INTO app.attachment_download_grants(token_hash,operation_id,account_id,session_id,receipt_id,batch_id,material_id,material_revision,authorization_revision,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,clock_timestamp()+interval '30 seconds')`, token, uuid.NewString(), f.session.Account.ID, f.session.ID, receipt, f.request.BatchID, materialID, materialRevision)
			}
			exec("SET CONSTRAINTS ALL IMMEDIATE")
			if legacy != "material" {
				exec("SAVEPOINT preflight")
				_, err := tx.Exec(f.ctx, up)
				var pgerr *pgconn.PgError
				if !errors.As(err, &pgerr) || pgerr.Code != "23514" || !strings.Contains(pgerr.Message, "preflight refused") {
					t.Fatal("legacy population did not refuse explicitly", err)
				}
				exec("ROLLBACK TO SAVEPOINT preflight")
				var added bool
				if err := tx.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='app' AND table_name='attachment_uploads' AND column_name='assignment_revision')`).Scan(&added); err != nil || added {
					t.Fatal("preflight left schema residue", added, err)
				}
				return
			}
			var before, after string
			if err := tx.QueryRow(f.ctx, `SELECT row_to_json(r)::text FROM app.attachment_receipts r WHERE id=$1`, receipt).Scan(&before); err != nil {
				t.Fatal(err)
			}
			exec(up)
			if err := tx.QueryRow(f.ctx, `SELECT (to_jsonb(r)-'assignment_revision')::text FROM app.attachment_receipts r WHERE id=$1`, receipt).Scan(&after); err != nil {
				t.Fatal(err)
			}
			var unchanged bool
			if err := tx.QueryRow(f.ctx, "SELECT $1::jsonb=$2::jsonb", before, after).Scan(&unchanged); err != nil || !unchanged {
				t.Fatal("migration changed original receipt", unchanged, err)
			}
			submissionSchemaReject(t, f.ctx, tx, "42501", "SET LOCAL ROLE lawyerbano_runtime")
			if err := tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			runtimeTx, err := f.pool.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer runtimeTx.Rollback(context.Background())
			submissionSchemaExec(t, f.ctx, runtimeTx, "SET LOCAL ROLE lawyerbano_runtime")
			consumed, err := runtimeTx.Exec(f.ctx, `UPDATE app.attachment_download_grants SET consumed_at=clock_timestamp() WHERE token_hash=$1`, token)
			if err != nil || consumed.RowsAffected() != 1 {
				t.Fatal("runtime grant consumption", consumed.RowsAffected(), err)
			}
			submissionSchemaReject(t, f.ctx, runtimeTx, "23514", `UPDATE app.attachment_download_grants SET consumed_at=clock_timestamp() WHERE token_hash=$1`, token)
			submissionSchemaReject(t, f.ctx, runtimeTx, "42501", `UPDATE app.attachment_download_grants SET submission_revision=1 WHERE token_hash=$1`, token)
			if err := runtimeTx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			rollback, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rollback.Rollback(context.Background())
			submissionSchemaExec(t, f.ctx, rollback, down)
			if err := rollback.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
