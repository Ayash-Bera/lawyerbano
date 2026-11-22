package db_test

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestDisposableAttachmentUploadReservationAndCurrentAuthority(t *testing.T) {
	f := exportFixture(t)
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	store := db.NewAttachmentStore(f.pool, course)
	material, err := course.CreateMaterial(f.ctx, f.session, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Draft before upload"})
	if err != nil {
		t.Fatal(err)
	}
	input := attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: 3}
	limits := attachments.UploadLimits{TTL: time.Hour, WorkTimeout: 20 * time.Second, AccountBytes: 6, BatchBytes: 6}
	key := uuid.NewString()
	upload, err := store.CreateUpload(f.ctx, f.session, material.MaterialID, key, input, limits)
	if err != nil || upload.ID != key || upload.Binding.MaterialID != material.MaterialID || upload.Binding.BatchID != f.request.BatchID || upload.Binding.OwnerID != f.session.Account.ID || upload.State != "initiated" {
		t.Fatal("draft-bound upload", upload, err)
	}
	again, err := store.CreateUpload(f.ctx, f.session, material.MaterialID, key, input, limits)
	if err != nil || again.ID != upload.ID || !again.ExpiresAt.Equal(upload.ExpiresAt) {
		t.Fatal("upload retry", again, err)
	}
	changed := input
	changed.Bytes = 4
	if _, err = store.CreateUpload(f.ctx, f.session, material.MaterialID, key, changed, limits); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("changed intent reused operation", err)
	}
	if _, err = store.CreateUpload(f.ctx, f.session, uuid.NewString(), uuid.NewString(), input, limits); !errors.Is(err, coursework.ErrNotFound) {
		t.Fatal("missing material upload", err)
	}
	if _, err = store.CreateUpload(f.ctx, f.session, material.MaterialID, uuid.NewString(), changed, limits); !errors.Is(err, attachments.ErrValidation) {
		t.Fatal("reserved byte budget exceeded", err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, `SELECT count(*) FROM app.attachment_work w JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=w.message_id WHERE w.upload_id=$1 AND q.message=jsonb_build_object('kind','attachment_finalize','operation_key',w.id::text)`, key).Scan(&count); err != nil || count != 1 {
		t.Fatal("operation and enqueue binding", count, err)
	}
	status, err := store.Upload(f.ctx, f.session, key)
	if err != nil || status.State != "initiated" || status.Receipt != nil || status.MultipartID != "" {
		t.Fatal("pending status fabricated completion", status, err)
	}
	foreign := f.actor(t, "super_admin")
	if _, err = store.Upload(f.ctx, foreign, key); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatal("foreign owner read private upload", err)
	}
	page, err := store.Uploads(f.ctx, f.session, material.MaterialID, "", 20)
	if err != nil || len(page.Uploads) != 1 || page.Uploads[0].ID != key || page.Uploads[0].State != "initiated" || page.Uploads[0].Receipt != nil {
		t.Fatal("owner upload listing lost pending operation", page, err)
	}
	page, err = store.Uploads(f.ctx, foreign, material.MaterialID, "", 20)
	if err != nil || len(page.Uploads) != 0 {
		t.Fatal("foreign upload listing disclosed private status", page, err)
	}
	outcomes := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := store.CreateUpload(f.ctx, f.session, material.MaterialID, uuid.NewString(), input, limits)
			outcomes <- err
		}()
	}
	created, limited := 0, 0
	for range 2 {
		err := <-outcomes
		switch {
		case err == nil:
			created++
		case errors.Is(err, attachments.ErrValidation):
			limited++
		default:
			t.Fatal("concurrent reservation", err)
		}
	}
	if created != 1 || limited != 1 {
		t.Fatal("concurrent uploads overspent reservation", created, limited)
	}
	var message int64
	if err = f.owner.QueryRow(f.ctx, "SELECT message_id FROM app.attachment_work WHERE id=$1", key).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	job := jobs.Message{ID: message, ReadCount: 1, Kind: "attachment_finalize", OperationKey: key}
	workCtx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	work, err := store.ClaimWork(workCtx, job)
	if err != nil || work.Upload.ID != key || work.Phase != "initiate" || work.LeaseGeneration != 1 {
		t.Fatal("authorized work claim", work, err)
	}
	wrong := work
	wrong.Message.ReadCount++
	if err = store.CheckWork(workCtx, wrong); !errors.Is(err, attachments.ErrLeaseLost) {
		t.Fatal("delivery identity replaced", err)
	}
	if err = store.CheckWork(workCtx, work); err != nil {
		t.Fatal("current work refused", err)
	}
	if err = store.FinishInitiation(workCtx, work, "unprepared-call"); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("unrecorded provider call accepted", err)
	}
	if err = store.MarkCall(workCtx, work); err != nil {
		t.Fatal("persist original call intent", err)
	}
	if err = store.MarkCall(workCtx, work); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("uncertain call blindly retried", err)
	}
	if err = store.FinishInitiation(workCtx, work, "original-multipart"); err != nil {
		t.Fatal("record provider initiation", err)
	}
	if err = store.FinishInitiation(workCtx, work, "replacement-multipart"); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("original multipart retargeted", err)
	}
	status, err = store.Upload(f.ctx, f.session, key)
	if err != nil || status.State != attachments.Uploading || status.MultipartID != "original-multipart" || status.Revision != 2 || status.Receipt != nil {
		t.Fatal("initiated upload status", status, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateUpload(f.ctx, f.session, material.MaterialID, key, input, limits); err == nil {
		t.Fatal("revoked account replayed upload")
	}
	if _, err = store.Upload(f.ctx, f.session, key); err == nil {
		t.Fatal("revoked account read upload status")
	}
	if _, err = store.Uploads(f.ctx, f.session, material.MaterialID, "", 20); err == nil {
		t.Fatal("revoked account listed uploads")
	}
	if err = store.CheckWork(workCtx, work); err == nil {
		t.Fatal("worker bypassed current account denial")
	}
}
