package db

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AttachmentStore) CreateSubmissionUpload(ctx context.Context, session identity.Session, assignment, key string, input attachments.UploadInput, limits attachments.UploadLimits) (attachments.Upload, error) {
	var out attachments.Upload
	if s == nil || s.pool == nil || s.coursework == nil {
		return out, attachments.ErrUnavailable
	}
	if !canonicalID(assignment) || !canonicalID(key) || input.ExpectedRevision == 0 || input.ExpectedRevision >= 1<<63-1 || !attachmentFilename(input.Filename) || attachments.CheckQuota(attachments.Submission, 0, 0, input.Bytes) != nil || limits.TTL < time.Second || limits.TTL > time.Hour || limits.WorkTimeout < time.Millisecond || limits.WorkTimeout > 20*time.Second || limits.AccountBytes <= 0 || limits.BatchBytes <= 0 {
		return out, attachments.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.coursework.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, err := s.coursework.learning.learningProof(ctx)
	if err != nil {
		return out, err
	}
	return withSubmissionAuthority(ctx, s.pool, true, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (attachments.Upload, error) {
		if err := s.coursework.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_assignments WHERE id=$1", assignment).Scan(&batch); err != nil {
			return out, courseworkError(err)
		}
		authorize := func() error {
			if err := s.coursework.submissionStudentAt(ctx, tx, session, batch, p, lp); err != nil {
				return err
			}
			return s.coursework.submissionAuthorityAt(ctx, tx, session, batch, session.Account.ID, p, lp, nil, false, interval)
		}
		if err := authorize(); err != nil {
			return out, err
		}
		keys := []string{"attachment-account:" + session.Account.ID, "attachment-batch:" + batch}
		slices.Sort(keys)
		for _, key := range keys {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,270027))", key); err != nil {
				return out, err
			}
		}
		hash, err := courseworkHash("upload_create", assignment, input)
		if err != nil {
			return out, err
		}
		_, found, err := courseworkReplay(ctx, tx, session, key, "upload_create", hash)
		if err != nil {
			return out, err
		}
		if found {
			out, err = readAttachmentUpload(ctx, tx, key, true)
			if err != nil {
				return out, err
			}
			expected := attachments.Binding{Purpose: attachments.Submission, OwnerID: session.Account.ID, BatchID: batch, AssignmentID: assignment, AssignmentRevision: input.ExpectedRevision}
			if out.Binding != expected {
				return attachments.Upload{}, attachments.ErrConflict
			}
			return out, authorize()
		}
		a, err := readAssignment(ctx, tx, assignment, false)
		if err != nil {
			return out, err
		}
		if !a.Published || a.Revision != input.ExpectedRevision {
			return out, coursework.ErrConflict
		}
		var count int
		var reserved, account, batchBytes int64
		if err := tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(u.expected_bytes),0) FROM app.attachment_uploads u WHERE u.assignment_id=$1 AND u.assignment_revision=$2 AND u.owner_id=$3 AND u.state NOT IN ('expired','canceled') AND NOT EXISTS(SELECT 1 FROM app.attachment_receipts r JOIN app.coursework_submission_files f ON f.receipt_id=r.id WHERE r.upload_id=u.id)`, assignment, a.Revision, session.Account.ID).Scan(&count, &reserved); err != nil {
			return out, err
		}
		if err := attachments.CheckQuota(attachments.Submission, count, reserved, input.Bytes); err != nil {
			return out, err
		}
		if err := tx.QueryRow(ctx, "SELECT coalesce(sum(expected_bytes),0) FROM app.attachment_uploads WHERE owner_id=$1 AND state NOT IN ('expired','canceled')", session.Account.ID).Scan(&account); err != nil {
			return out, err
		}
		if err := tx.QueryRow(ctx, "SELECT coalesce(sum(expected_bytes),0) FROM app.attachment_uploads WHERE batch_id=$1 AND state NOT IN ('expired','canceled')", batch).Scan(&batchBytes); err != nil {
			return out, err
		}
		if input.Bytes > limits.AccountBytes-account || input.Bytes > limits.BatchBytes-batchBytes {
			return out, attachments.ErrValidation
		}
		if err := submissionWindowAt(ctx, tx, a); err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,assignment_id,assignment_revision,purpose,filename,expected_bytes,expires_at) VALUES($1,$2,$3,$4,$5,$6,'submission',$7,$8,least($9,clock_timestamp()+$10::bigint*interval '1 millisecond'))`, key, session.Account.ID, session.ID, batch, assignment, a.Revision, input.Filename, input.Bytes, a.DueAt, limits.TTL.Milliseconds()); err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$1,'attachment_finalize','initiate',1,$2)`, key, limits.WorkTimeout.Milliseconds()); err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, "SELECT app.enqueue_attachment_work($1)", key); err != nil {
			return out, err
		}
		out, err = readAttachmentUpload(ctx, tx, key, false)
		if err != nil {
			return out, err
		}
		if err := recordSubmissionUploadOperation(ctx, tx, session, key, "upload_create", hash, out, "pending"); err != nil {
			return out, err
		}
		if err := authorize(); err != nil {
			return out, err
		}
		return out, submissionWindowAt(ctx, tx, a)
	})
}

func recordSubmissionUploadOperation(ctx context.Context, tx pgx.Tx, session identity.Session, key, kind string, hash []byte, u attachments.Upload, status string) error {
	if u.Binding.Purpose != attachments.Submission || u.Binding.Validate() != nil {
		return attachments.ErrIntegrity
	}
	body, err := json.Marshal(struct {
		ID           string `json:"operation_id"`
		Status       string `json:"status"`
		BatchID      string `json:"batch_id"`
		AssignmentID string `json:"assignment_id"`
		UploadID     string `json:"upload_id"`
		Revision     uint64 `json:"revision"`
	}{key, status, u.Binding.BatchID, u.Binding.AssignmentID, u.ID, u.Revision})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.coursework_operations(id,actor_id,session_id,kind,batch_id,assignment_id,request_hash,result_body) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, key, session.Account.ID, session.ID, kind, u.Binding.BatchID, u.Binding.AssignmentID, hash, string(body))
	return err
}

func (s *AttachmentStore) SubmissionUploads(ctx context.Context, session identity.Session, assignment, cursor string, limit int) (attachments.UploadPage, error) {
	out := attachments.UploadPage{Uploads: []attachments.Upload{}}
	if s == nil || s.pool == nil || s.coursework == nil {
		return out, attachments.ErrUnavailable
	}
	if !canonicalID(assignment) || (cursor != "" && !canonicalID(cursor)) || limit < 1 || limit > 100 {
		return out, attachments.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.coursework.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, err := s.coursework.learning.learningProof(ctx)
	if err != nil {
		return out, err
	}
	return withSubmissionAuthority(ctx, s.pool, false, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (attachments.UploadPage, error) {
		if err := s.coursework.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_assignments WHERE id=$1", assignment).Scan(&batch); err != nil {
			return out, courseworkError(err)
		}
		authorize := func() error {
			if err := s.coursework.submissionStudentAt(ctx, tx, session, batch, p, lp); err != nil {
				return err
			}
			return s.coursework.submissionAuthorityAt(ctx, tx, session, batch, session.Account.ID, p, lp, nil, false, interval)
		}
		if err := authorize(); err != nil {
			return out, err
		}
		if _, err := readAssignment(ctx, tx, assignment, false); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM app.attachment_uploads WHERE owner_id=$1 AND assignment_id=$2 AND batch_id=$3 AND purpose='submission' AND ($4='' OR id>nullif($4,'')::uuid) ORDER BY id LIMIT $5`, session.Account.ID, assignment, batch, cursor, limit+1)
		if err != nil {
			return out, err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return out, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			out.NextCursor = &ids[len(ids)-1]
		}
		for _, id := range ids {
			u, err := readAttachmentUpload(ctx, tx, id, true)
			if err != nil {
				return out, err
			}
			u, err = readAttachmentStatus(ctx, tx, u)
			if err != nil {
				return out, err
			}
			out.Uploads = append(out.Uploads, u)
		}
		return out, authorize()
	})
}
