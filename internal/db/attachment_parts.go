package db

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
)

func (s *AttachmentStore) AuthorizePart(ctx context.Context, session identity.Session, id, key string, input attachments.PartInput) (attachments.Upload, attachments.Part, error) {
	if input.ExpectedRevision == 0 || input.Number < 1 || input.Number > 50 {
		return attachments.Upload{}, attachments.Part{}, attachments.ErrValidation
	}
	var part attachments.Part
	u, err := s.uploadChange(ctx, session, id, key, "upload_parts", input, func(ctx context.Context, tx pgx.Tx, u attachments.Upload, hash []byte, found bool) error {
		if err := attachmentUploading(ctx, tx, u, input.ExpectedRevision); err != nil {
			return err
		}
		offset := int64(input.Number-1) * (8 << 20)
		if offset >= u.ExpectedBytes {
			return attachments.ErrValidation
		}
		part = attachments.Part{Number: input.Number, Bytes: min(8<<20, u.ExpectedBytes-offset)}
		if found {
			return nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.attachment_parts(upload_id,part_number,byte_length) VALUES($1,$2,$3) ON CONFLICT(upload_id,part_number) DO NOTHING`, u.ID, part.Number, part.Bytes); err != nil {
			return err
		}
		return recordUploadOperation(ctx, tx, session, key, "upload_parts", hash, u, "confirmed")
	})
	return u, part, err
}
func (s *AttachmentStore) CompleteUpload(ctx context.Context, session identity.Session, id, key string, input attachments.CompleteInput, budget time.Duration) (attachments.Upload, error) {
	if input.ExpectedRevision == 0 || len(input.Parts) == 0 || len(input.Parts) > 50 || budget < time.Millisecond || budget > 20*time.Second {
		return attachments.Upload{}, attachments.ErrValidation
	}
	return s.uploadChange(ctx, session, id, key, "upload_complete", input, func(ctx context.Context, tx pgx.Tx, u attachments.Upload, hash []byte, found bool) error {
		if found {
			return nil
		}
		if err := attachmentUploading(ctx, tx, u, input.ExpectedRevision); err != nil {
			return err
		}
		if len(input.Parts) != int((u.ExpectedBytes+(8<<20)-1)/(8<<20)) {
			return attachments.ErrValidation
		}
		for i, p := range input.Parts {
			if p.Number != i+1 || p.Bytes != min(8<<20, u.ExpectedBytes-int64(i)*(8<<20)) || p.ETag == "" || len(p.ETag) > 256 || strings.ContainsAny(p.ETag, "\r\n\x00") {
				return attachments.ErrValidation
			}
			tag, err := tx.Exec(ctx, `UPDATE app.attachment_parts SET etag=$3 WHERE upload_id=$1 AND part_number=$2 AND byte_length=$4 AND etag IS NULL`, u.ID, p.Number, p.ETag, p.Bytes)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return attachments.ErrConflict
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE app.attachment_uploads SET state='finalizing',revision=revision+1 WHERE id=$1 AND revision=$2`, u.ID, u.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return attachments.ErrConflict
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,operation_generation,expected_revision,budget_ms) VALUES($1,$2,'attachment_finalize','complete',2,$3,$4)`, key, u.ID, u.Revision+1, budget.Milliseconds()); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "SELECT app.enqueue_attachment_work($1)", key); err != nil {
			return err
		}
		u.Revision++
		return recordUploadOperation(ctx, tx, session, key, "upload_complete", hash, u, "pending")
	})
}

func (s *AttachmentStore) uploadChange(ctx context.Context, session identity.Session, id, key, kind string, input any, apply func(context.Context, pgx.Tx, attachments.Upload, []byte, bool) error) (attachments.Upload, error) {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.Upload{}, attachments.ErrUnavailable
	}
	if !canonicalID(id) || !canonicalID(key) {
		return attachments.Upload{}, attachments.ErrValidation
	}
	proof, err := s.uploadProof(ctx, id)
	if err != nil {
		return attachments.Upload{}, err
	}
	return withAttachmentAuthority(ctx, s.pool, &proof, true, func(ctx context.Context, tx pgx.Tx) (attachments.Upload, error) {
		if err := s.coursework.securityAt(ctx, tx, proof.security); err != nil {
			return attachments.Upload{}, err
		}
		u, err := readAttachmentUpload(ctx, tx, id, false)
		if err != nil {
			return attachments.Upload{}, err
		}
		if u.Binding.OwnerID != session.Account.ID {
			return attachments.Upload{}, attachments.ErrNotFound
		}
		if err = s.uploadAuthorityAt(ctx, tx, session, u.Binding, proof, false); err != nil {
			return attachments.Upload{}, err
		}
		u, err = readAttachmentUpload(ctx, tx, id, true)
		if err != nil {
			return attachments.Upload{}, err
		}
		hash, err := courseworkHash(kind, id, input)
		if err != nil {
			return attachments.Upload{}, err
		}
		_, found, err := courseworkReplay(ctx, tx, session, key, kind, hash)
		if err != nil {
			return attachments.Upload{}, err
		}
		if err = s.uploadAuthorityAt(ctx, tx, session, u.Binding, proof, !found || kind == "upload_parts"); err != nil {
			return attachments.Upload{}, err
		}
		if err = apply(ctx, tx, u, hash, found); err != nil {
			return attachments.Upload{}, err
		}
		if err = s.uploadAuthorityAt(ctx, tx, session, u.Binding, proof, !found || kind == "upload_parts"); err != nil {
			return attachments.Upload{}, err
		}
		return readAttachmentUpload(ctx, tx, id, false)
	})
}
func attachmentUploading(ctx context.Context, tx pgx.Tx, u attachments.Upload, revision uint64) error {
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if u.State != attachments.Uploading || u.Revision != revision || u.MultipartID == "" || !now.Before(u.ExpiresAt) {
		return attachments.ErrConflict
	}
	return nil
}
func recordUploadOperation(ctx context.Context, tx pgx.Tx, session identity.Session, key, kind string, hash []byte, u attachments.Upload, status string) error {
	if u.Binding.Purpose == attachments.Submission {
		return recordSubmissionUploadOperation(ctx, tx, session, key, kind, hash, u, status)
	}
	return courseworkRecord(ctx, tx, session, kind, hash, coursework.Operation{ID: key, Status: status, BatchID: u.Binding.BatchID, MaterialID: u.Binding.MaterialID, UploadID: u.ID, Revision: u.Revision})
}
