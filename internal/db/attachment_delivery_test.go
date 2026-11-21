package db_test

import (
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestDisposableAttachmentDeliveryFencesAndCompletion(t *testing.T) {
	f := exportFixture(t)
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	m, err := store.CreateMaterial(f.ctx, f.session, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Delivery fixture"})
	if err != nil {
		t.Fatal(err)
	}
	upload, work := uuid.NewString(), uuid.NewString()
	if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,material_id,purpose,filename,expected_bytes,expires_at) VALUES($1,$2,$3,$4,$5,'material','notes.txt',3,clock_timestamp()+interval '1 hour')`, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, m.MaterialID); err != nil {
		t.Fatal(err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_finalize','initiate',1,20000)`, work, upload); err != nil {
		t.Fatal(err)
	}
	var message int64
	if err = tx.QueryRow(f.ctx, "SELECT app.enqueue_attachment_work($1)", work).Scan(&message); err != nil {
		_ = tx.Rollback(f.ctx)
		t.Fatal(err)
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", message).Scan(&count); err != nil || count != 0 {
		t.Fatal("enqueue escaped rollback", count, err)
	}
	if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_finalize','initiate',1,20000)`, work, upload); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT app.enqueue_attachment_work($1)", work).Scan(&message); err != nil {
		t.Fatal(err)
	}
	var again int64
	if err = f.pool.QueryRow(f.ctx, "SELECT app.enqueue_attachment_work($1)", work).Scan(&again); err != nil || again != message {
		t.Fatal("enqueue not idempotent", again, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	var generation int64
	if err = f.pool.QueryRow(f.ctx, "SELECT lease_generation FROM app.claim_attachment_delivery($1,1,'attachment_finalize',$2)", message, work).Scan(&generation); err != nil || generation != 1 {
		t.Fatal("lease claim", generation, err)
	}
	var original, repeated time.Time
	if err = f.pool.QueryRow(f.ctx, "SELECT lease_until FROM app.attachment_work WHERE id=$1", work).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT lease_until FROM app.claim_attachment_delivery($1,1,'attachment_finalize',$2)", message, work).Scan(&repeated); err != nil || !original.Equal(repeated) {
		t.Fatal("repeated claim extended attempt", original, repeated, err)
	}
	var valid bool
	if err = f.pool.QueryRow(f.ctx, "SELECT app.check_attachment_delivery($1,1,$2,$3)", message, work, generation+1).Scan(&valid); err != nil || valid {
		t.Fatal("wrong generation accepted", valid, err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT app.finish_attachment_delivery($1,1,$2,$3)", message, work, generation).Scan(&valid); err != nil || valid {
		t.Fatal("delivery mistaken for side effect", valid, err)
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.attachment_uploads SET state='uploading',multipart_id='original-upload',revision=2 WHERE id=$1", upload); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, "UPDATE app.attachment_work SET state='complete' WHERE id=$1", work); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT app.finish_attachment_delivery($1,1,$2,NULL)", message, work).Scan(&valid); err != nil || valid {
		t.Fatal("missing generation accepted", valid, err)
	}
	for _, query := range []string{"SELECT app.check_attachment_delivery($1,1,$2,NULL)", "SELECT app.check_attachment_delivery($1,NULL,$2,1)", "SELECT app.finish_attachment_delivery($1,NULL,$2,1)", "SELECT app.attachment_delivery_completed($1,1,NULL,$2::text)"} {
		if err = f.pool.QueryRow(f.ctx, query, message, work).Scan(&valid); err != nil || valid {
			t.Fatal("null fence accepted", query, valid, err)
		}
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT app.finish_attachment_delivery($1,1,$2,$3)", message, work, generation).Scan(&valid); err != nil || !valid {
		t.Fatal("recorded initiation refused", valid, err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,1,'attachment_finalize',$2)", message, work).Scan(&valid); err != nil || !valid {
		t.Fatal("completion guard", valid, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.attachment_work SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1", work); err != nil {
		t.Fatal(err)
	}
	var renewed *string
	if err = f.pool.QueryRow(f.ctx, "SELECT app.renew_attachment_delivery($1,1,$2,$3)::text", message, work, generation).Scan(&renewed); err != nil || renewed != nil {
		t.Fatal("expired lease resurrected", renewed, err)
	}
	var deadline time.Time
	if err = f.pool.QueryRow(f.ctx, "SELECT deadline_at FROM app.attachment_work WHERE id=$1", work).Scan(&deadline); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=2,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT lease_generation FROM app.claim_attachment_delivery($1,2,'attachment_finalize',$2)", message, work).Scan(&generation); err != nil || generation != 2 {
		t.Fatal("original work reclaim", generation, err)
	}
	var nextDeadline time.Time
	if err = f.pool.QueryRow(f.ctx, "SELECT deadline_at FROM app.attachment_work WHERE id=$1", work).Scan(&nextDeadline); err != nil || !deadline.Equal(nextDeadline) {
		t.Fatal("redelivery reset original deadline", deadline, nextDeadline, err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT app.check_attachment_delivery($1,1,$2,1)", message, work).Scan(&valid); err != nil || valid {
		t.Fatal("old delivery remained current", valid, err)
	}
	short := uuid.NewString()
	if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_cleanup','cleanup',2,25)`, short, upload); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT app.enqueue_attachment_work($1)", short).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT lease_generation FROM app.claim_attachment_delivery($1,1,'attachment_cleanup',$2)", message, short).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=2,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.claim_attachment_delivery($1,2,'attachment_cleanup',$2)", message, short).Scan(&count); err != nil || count != 0 {
		t.Fatal("elapsed original deadline reset", count, err)
	}
}
