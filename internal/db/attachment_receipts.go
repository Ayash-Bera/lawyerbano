package db

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
)

func (s *AttachmentStore) BindSource(ctx context.Context, w attachments.Work, ref attachments.ObjectRef) (attachments.Work, error) {
	var result attachments.Work
	err := s.workChange(ctx, w, func(ctx context.Context, tx pgx.Tx, current attachments.Work) error {
		if current.Phase != "complete" || current.State != "uncertain" || current.Upload.State != attachments.Finalizing || current.Upload.Revision != current.ExpectedRevision {
			return attachments.ErrConflict
		}
		if ref.Key != "staging/"+current.Upload.ID || ref.Bytes != current.Upload.ExpectedBytes || !attachmentObjectHeader(ref.ETag, 256) || len(ref.Version) > 1024 || strings.ContainsAny(ref.Version, "\r\n\x00") {
			return attachments.ErrIntegrity
		}
		if _, err := tx.Exec(ctx, `UPDATE app.attachment_work SET phase='freeze',state='running',source_etag=$2,source_version=$3,reason='' WHERE id=$1`, current.Message.OperationKey, ref.ETag, ref.Version); err != nil {
			return err
		}
		var err error
		result, err = readAttachmentWork(ctx, tx, current)
		return err
	})
	return result, err
}
func (s *AttachmentStore) PrepareFreeze(ctx context.Context, w attachments.Work, plan attachments.FreezePlan) error {
	return s.workChange(ctx, w, func(ctx context.Context, tx pgx.Tx, current attachments.Work) error {
		expected := current.FreezePlan()
		expected.SHA256 = plan.SHA256
		digest, err := hex.DecodeString(plan.SHA256)
		if err != nil || len(digest) != 32 || strings.ToLower(plan.SHA256) != plan.SHA256 || plan != expected {
			return attachments.ErrIntegrity
		}
		if current.Phase != "freeze" || current.State != "running" || current.PreparedHash != "" || current.Upload.State != attachments.Finalizing || current.Upload.Revision != current.ExpectedRevision {
			return attachments.ErrConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app.attachment_work SET prepared_hash=$2,state='uncertain',reason='freeze_in_progress' WHERE id=$1`, current.Message.OperationKey, digest)
		return err
	})
}
func (s *AttachmentStore) CommitReceipt(ctx context.Context, w attachments.Work, object attachments.FrozenObject) error {
	return s.workChange(ctx, w, func(ctx context.Context, tx pgx.Tx, current attachments.Work) error {
		if current.Phase != "freeze" {
			return attachments.ErrConflict
		}
		if current.State == "complete" {
			if current.Upload.Receipt == nil || current.Upload.Receipt.Object != object {
				return attachments.ErrIntegrity
			}
			return finishAttachmentWork(ctx, tx, current)
		}
		plan := current.FreezePlan()
		digest, err := hex.DecodeString(plan.SHA256)
		if err != nil || len(digest) != 32 || object.Key != plan.TargetKey || object.Bytes != current.Upload.ExpectedBytes || object.SHA256 != plan.SHA256 || !attachmentObjectHeader(object.ETag, 256) || len(object.Version) > 1024 || strings.ContainsAny(object.Version, "\r\n\x00") {
			return attachments.ErrIntegrity
		}
		if current.State != "uncertain" || current.Upload.State != attachments.Finalizing || current.Upload.Revision != current.ExpectedRevision {
			return attachments.ErrConflict
		}
		u := current.Upload
		if err = u.Binding.Validate(); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,material_id,assignment_id,assignment_revision,purpose,object_key,object_version,object_etag,sha256,byte_length) VALUES($1,$2,$3,$4,nullif($5,'')::uuid,nullif($6,'')::uuid,nullif($7::bigint,0),$8,$9,$10,$11,$12,$13)`, current.Message.OperationKey, u.ID, u.Binding.OwnerID, u.Binding.BatchID, u.Binding.MaterialID, u.Binding.AssignmentID, u.Binding.AssignmentRevision, u.Binding.Purpose, object.Key, object.Version, object.ETag, digest, object.Bytes); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.attachment_uploads SET state='quarantined',revision=revision+1 WHERE id=$1`, u.ID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.attachment_work SET state='complete',reason='' WHERE id=$1`, current.Message.OperationKey); err != nil {
			return err
		}
		scan := uuid.NewString()
		if _, err = tx.Exec(ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_scan','scan',$3,$4)`, scan, u.ID, u.Revision+1, current.Budget.Milliseconds()); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "SELECT app.enqueue_attachment_work($1)", scan); err != nil {
			return err
		}
		return finishAttachmentWork(ctx, tx, current)
	})
}
func (s *AttachmentStore) CommitScan(ctx context.Context, w attachments.Work, evidence attachments.ScanEvidence, policy attachments.ScanPolicy) error {
	retry := false
	err := s.workChange(ctx, w, func(ctx context.Context, tx pgx.Tx, current attachments.Work) error {
		if current.Phase != "scan" || current.Upload.Receipt == nil {
			return attachments.ErrConflict
		}
		if current.State == "complete" {
			return finishAttachmentWork(ctx, tx, current)
		}
		r := current.Upload.Receipt
		if evidence.SHA256 != r.Object.SHA256 || evidence.Bytes != r.Object.Bytes {
			return attachments.ErrIntegrity
		}
		var attempts, lastGeneration int64
		if err := tx.QueryRow(ctx, `SELECT count(*),coalesce(max(lease_generation),0) FROM app.attachment_scan_attempts WHERE work_id=$1`, current.Message.OperationKey).Scan(&attempts, &lastGeneration); err != nil {
			return err
		}
		if lastGeneration == current.LeaseGeneration {
			retry = true
			return nil
		}
		allowedState := current.Upload.State == attachments.Quarantined && attempts == 0 || current.Upload.State == attachments.ScanError && attempts > 0
		if current.State != "running" || !allowedState || current.Upload.Revision != current.ExpectedRevision+uint64(attempts) {
			return attachments.ErrConflict
		}
		var now, deadline time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp(),deadline_at FROM app.attachment_work WHERE id=$1", current.Message.OperationKey).Scan(&now, &deadline); err != nil {
			return err
		}
		state := attachments.EvaluateScan(r.Object, evidence, policy, now)
		body, err := json.Marshal(evidence)
		if err != nil {
			return err
		}
		digest, err := hex.DecodeString(r.Object.SHA256)
		if err != nil {
			return err
		}
		var releasedAt *time.Time
		if state == attachments.Released {
			releasedAt = &now
		}
		var retryAt *time.Time
		next := now.Add(time.Second * time.Duration(1<<uint(current.Message.ReadCount-1)))
		if state == attachments.ScanError && current.Message.ReadCount < jobs.MaxDeliveries && next.Before(deadline) {
			retryAt = &next
		}
		attemptID := current.Message.OperationKey
		if attempts > 0 {
			attemptID = uuid.NewString()
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.attachment_scan_attempts(id,work_id,upload_id,lease_generation,receipt_id,sha256,byte_length,state,evidence,finished_at,released_at,retry_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, attemptID, current.Message.OperationKey, current.Upload.ID, current.LeaseGeneration, r.ID, digest, r.Object.Bytes, state, string(body), now, releasedAt, retryAt); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.attachment_scan_heads(receipt_id,scan_id,state) VALUES($1,$2,$3) ON CONFLICT(receipt_id) DO UPDATE SET scan_id=EXCLUDED.scan_id,state=EXCLUDED.state`, r.ID, attemptID, state); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE app.attachment_uploads SET state=$2,revision=revision+1 WHERE id=$1`, current.Upload.ID, state); err != nil {
			return err
		}
		if retryAt != nil {
			if _, err = tx.Exec(ctx, `UPDATE app.attachment_work SET reason='scan_retry_pending' WHERE id=$1`, current.Message.OperationKey); err != nil {
				return err
			}
			if err = tx.QueryRow(ctx, "SELECT app.defer_attachment_scan($1,$2,$3,$4)", current.Message.ID, current.Message.ReadCount, current.Message.OperationKey, current.LeaseGeneration).Scan(&retry); err != nil {
				return err
			}
			if !retry {
				return attachments.ErrLeaseLost
			}
			return nil
		}
		if _, err = tx.Exec(ctx, `UPDATE app.attachment_work SET state='complete',reason=$2 WHERE id=$1`, current.Message.OperationKey, string(state)); err != nil {
			return err
		}
		return finishAttachmentWork(ctx, tx, current)
	})
	if err == nil && retry {
		return attachments.ErrScanRetry
	}
	return err
}

func readAttachmentReceipt(ctx context.Context, tx pgx.Tx, u attachments.Upload) (*attachments.Receipt, error) {
	r := &attachments.Receipt{UploadID: u.ID, Binding: u.Binding}
	err := tx.QueryRow(ctx, `SELECT id,object_key,object_version,object_etag,encode(sha256,'hex'),byte_length,received_at FROM app.attachment_receipts WHERE upload_id=$1`, u.ID).Scan(&r.ID, &r.Object.Key, &r.Object.Version, &r.Object.ETag, &r.Object.SHA256, &r.Object.Bytes, &r.ReceivedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return r, err
}
func attachmentObjectHeader(value string, max int) bool {
	return value != "" && len(value) <= max && !strings.ContainsAny(value, "\r\n\x00")
}
