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

func TestDisposableAttachmentPartsAndCompletionIntent(t *testing.T) {
	f := exportFixture(t)
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	store := db.NewAttachmentStore(f.pool, course)
	material, err := course.CreateMaterial(f.ctx, f.session, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Multipart notes"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := store.CreateUpload(f.ctx, f.session, material.MaterialID, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: 3}, attachments.UploadLimits{TTL: time.Hour, WorkTimeout: 20 * time.Second, AccountBytes: 100, BatchBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	var message int64
	if err = f.owner.QueryRow(f.ctx, "SELECT message_id FROM app.attachment_work WHERE id=$1", u.ID).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	w, err := store.ClaimWork(ctx, jobs.Message{ID: message, ReadCount: 1, Kind: "attachment_finalize", OperationKey: u.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.MarkCall(ctx, w); err != nil {
		t.Fatal(err)
	}
	if err = store.FinishInitiation(ctx, w, "original-multipart"); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	input := attachments.PartInput{ExpectedRevision: 2, Number: 1}
	u, p, err := store.AuthorizePart(f.ctx, f.session, u.ID, key, input)
	if err != nil || p.Number != 1 || p.Bytes != 3 || p.ETag != "" || u.MultipartID != "original-multipart" {
		t.Fatal("bounded part authorization", u, p, err)
	}
	if _, _, err = store.AuthorizePart(f.ctx, f.session, u.ID, key, input); err != nil {
		t.Fatal("part intent replay", err)
	}
	wrong := input
	wrong.Number = 2
	if _, _, err = store.AuthorizePart(f.ctx, f.session, u.ID, uuid.NewString(), wrong); !errors.Is(err, attachments.ErrValidation) {
		t.Fatal("part outside reservation", err)
	}
	foreign := f.actor(t, "super_admin")
	if _, _, err = store.AuthorizePart(f.ctx, foreign, u.ID, uuid.NewString(), input); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatal("foreign part authority", err)
	}
	complete := attachments.CompleteInput{ExpectedRevision: 2, Parts: []attachments.Part{{Number: 1, Bytes: 3, ETag: "original-etag"}}}
	completion := uuid.NewString()
	u, err = store.CompleteUpload(f.ctx, f.session, u.ID, completion, complete, 20*time.Second)
	if err != nil || u.State != attachments.Finalizing || u.Revision != 3 || u.Receipt != nil {
		t.Fatal("completion must stay pending", u, err)
	}
	if _, err = store.CompleteUpload(f.ctx, f.session, u.ID, completion, complete, 20*time.Second); err != nil {
		t.Fatal("same completion replay", err)
	}
	changed := complete
	changed.Parts = append([]attachments.Part(nil), complete.Parts...)
	changed.Parts[0].ETag = "replacement"
	if _, err = store.CompleteUpload(f.ctx, f.session, u.ID, completion, changed, 20*time.Second); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("changed completion intent", err)
	}
	if _, err = store.CompleteUpload(f.ctx, f.session, u.ID, uuid.NewString(), complete, 20*time.Second); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("second completion generation", err)
	}
	if _, _, err = store.AuthorizePart(f.ctx, f.session, u.ID, key, input); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("new upload credential after completion", err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, `SELECT count(*) FROM app.attachment_work w JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=w.message_id WHERE w.id=$1 AND w.upload_id=$2 AND w.phase='complete' AND w.operation_generation=2 AND w.expected_revision=3 AND q.message=jsonb_build_object('kind','attachment_finalize','operation_key',w.id::text)`, completion, u.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("atomic finalization intent", count, err)
	}
	if err = store.FinishInitiation(ctx, w, "original-multipart"); err != nil {
		t.Error("later upload progress invalidated original completed work", err)
	}
	for _, query := range []string{`UPDATE app.attachment_uploads SET multipart_id='replacement-multipart' WHERE id=$1`, `UPDATE app.attachment_parts SET etag='replacement-etag' WHERE upload_id=$1`} {
		tx, err := f.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, mutationErr := tx.Exec(f.ctx, query, u.ID)
		if err = tx.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
		if mutationErr == nil {
			t.Error("original transfer binding mutable", query)
		}
	}
	if err = f.owner.QueryRow(f.ctx, "SELECT message_id FROM app.attachment_work WHERE id=$1", completion).Scan(&message); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	w, err = store.ClaimWork(ctx, jobs.Message{ID: message, ReadCount: 1, Kind: "attachment_finalize", OperationKey: completion})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.MarkCall(ctx, w); err != nil {
		t.Fatal(err)
	}
	ref := attachments.ObjectRef{Key: "staging/" + u.ID, ETag: "selected-source", Version: "original-version", Bytes: 3}
	w, err = store.BindSource(ctx, w, ref)
	if err != nil || w.Source != ref || w.Phase != "freeze" || len(w.Parts) != 1 {
		t.Fatal("persist exact source generation", w, err)
	}
	plan := w.FreezePlan()
	plan.SHA256 = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if err = store.PrepareFreeze(ctx, w, plan); err != nil {
		t.Fatal("prepare exact freeze", err)
	}
	if err = store.PrepareFreeze(ctx, w, plan); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("prepared write blindly repeated", err)
	}
	object := attachments.FrozenObject{Key: plan.TargetKey, ETag: "frozen-etag", Version: "frozen-version", SHA256: plan.SHA256, Bytes: 3}
	wrongObject := object
	wrongObject.Key = "frozen/" + u.ID + "/" + uuid.NewString()
	if err = store.CommitReceipt(ctx, w, wrongObject); !errors.Is(err, attachments.ErrIntegrity) {
		t.Fatal("receipt adopted different generation", err)
	}
	if err = store.CommitReceipt(ctx, w, object); err != nil {
		t.Fatal("commit verified receipt", err)
	}
	if err = store.CommitReceipt(ctx, w, object); err != nil {
		t.Fatal("receipt replay", err)
	}
	status, err := store.Upload(f.ctx, f.session, u.ID)
	if err != nil || status.State != attachments.Quarantined || status.Receipt == nil || status.Receipt.Object != object || status.Receipt.ID != completion || status.Receipt.ReceivedAt.IsZero() {
		t.Fatal("immutable received receipt", status, err)
	}
	var scanID string
	if err = f.owner.QueryRow(f.ctx, "SELECT id,message_id FROM app.attachment_work WHERE upload_id=$1 AND kind='attachment_scan'", u.ID).Scan(&scanID, &message); err != nil {
		t.Fatal("scan enqueue", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
		t.Fatal(err)
	}
	scan, err := store.ClaimWork(ctx, jobs.Message{ID: message, ReadCount: 1, Kind: "attachment_scan", OperationKey: scanID})
	if err != nil || scan.Upload.Receipt == nil || scan.Upload.Receipt.Object != object {
		t.Fatal("scan exact immutable receipt", scan, err)
	}
	now := time.Now().UTC()
	evidence := attachments.ScanEvidence{SHA256: object.SHA256, Bytes: object.Bytes, Malware: "clean", Coverage: "complete", Format: "text/plain", EngineVersion: "protocol-only", SignatureVersion: "local", SignatureUpdatedAt: now.Add(-time.Hour), ParserPolicyVersion: "text-prose-v3", FinishedAt: now, Reason: "runtime_configuration_unverified"}
	policy := attachments.ScanPolicy{ConfigVersion: "desired-only", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}
	if err = store.CommitScan(ctx, scan, evidence, policy); err != nil {
		t.Fatal("record held inspection", err)
	}
	status, err = store.Upload(f.ctx, f.session, u.ID)
	if err != nil || status.State != attachments.InspectionRequired || status.Receipt.Object != object {
		t.Fatal("unproved configuration released", status, err)
	}
	var releasedAt *time.Time
	if err = f.owner.QueryRow(f.ctx, "SELECT released_at FROM app.attachment_scan_attempts WHERE id=$1", scanID).Scan(&releasedAt); err != nil || releasedAt != nil {
		t.Fatal("held scan acquired release time", releasedAt, err)
	}
	if _, err = course.PublishMaterial(f.ctx, f.session, material.MaterialID, uuid.NewString(), coursework.PublishInput{ExpectedRevision: 1, ReceiptIDs: []string{completion}}); !errors.Is(err, coursework.ErrHeld) {
		t.Fatal("held receipt published", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.CompleteUpload(f.ctx, f.session, u.ID, completion, complete, 20*time.Second); err == nil {
		t.Fatal("revoked completion replay")
	}
}
