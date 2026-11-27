package db

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

type submissionHead struct {
	ID, AssignmentID, BatchID, OwnerID string
	Revision                           uint64
}

func readSubmissionHead(ctx context.Context, tx pgx.Tx, id string, lock bool) (submissionHead, error) {
	var h submissionHead
	suffix := ""
	if lock {
		suffix = " FOR SHARE"
	}
	err := tx.QueryRow(ctx, "SELECT id,assignment_id,batch_id,owner_id,revision FROM app.coursework_submissions WHERE id=$1"+suffix, id).Scan(&h.ID, &h.AssignmentID, &h.BatchID, &h.OwnerID, &h.Revision)
	return h, courseworkError(err)
}

func readSubmissionRevision(ctx context.Context, tx pgx.Tx, h submissionHead, revision uint64) (coursework.Submission, error) {
	out := coursework.Submission{ID: h.ID, AssignmentID: h.AssignmentID, BatchID: h.BatchID, OwnerID: h.OwnerID, Revision: revision, Current: revision == h.Revision, Files: []coursework.SubmissionFile{}}
	var operation, originalSession string
	var count int
	var size int64
	var digest, body []byte
	err := tx.QueryRow(ctx, `SELECT r.assignment_revision,r.received_at,a.title,a.instructions,a.maximum_marks::text,a.opens_at,a.due_at,
 r.operation_id,r.file_count,r.byte_length,o.session_id,o.request_hash,o.result_body
 FROM app.coursework_submission_revisions r
 JOIN app.coursework_assignment_revisions a ON (a.assignment_id,a.batch_id,a.revision)=(r.assignment_id,r.batch_id,r.assignment_revision) AND a.published
 JOIN app.coursework_operations o ON (o.id,o.assignment_id,o.batch_id,o.actor_id,o.kind)=(r.operation_id,r.assignment_id,r.batch_id,r.owner_id,'submission_commit')
 JOIN app.identity_sessions s ON s.id=o.session_id AND s.account_id=r.owner_id
 WHERE r.submission_id=$1 AND r.revision=$2 AND r.assignment_id=$3 AND r.batch_id=$4 AND r.owner_id=$5`, h.ID, revision, h.AssignmentID, h.BatchID, h.OwnerID).Scan(&out.AssignmentRevision, &out.ReceivedAt, &out.Title, &out.Instructions, &out.MaximumMarks, &out.OpensAt, &out.DueAt, &operation, &count, &size, &originalSession, &digest, &body)
	if err != nil {
		return out, courseworkError(err)
	}
	rows, err := tx.Query(ctx, `SELECT u.id FROM app.coursework_submission_files f JOIN app.attachment_receipts r ON (r.id,r.assignment_id,r.batch_id,r.owner_id,r.assignment_revision)=(f.receipt_id,f.assignment_id,f.batch_id,f.owner_id,f.assignment_revision) JOIN app.attachment_uploads u ON u.id=r.upload_id WHERE f.submission_id=$1 AND f.revision=$2 ORDER BY u.id FOR SHARE OF u`, h.ID, revision)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return out, err
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	rows, err = tx.Query(ctx, `SELECT r.id,u.filename,encode(r.sha256,'hex'),r.byte_length,r.received_at,CASE WHEN h.state='released' AND u.state<>'released' THEN 'inspection_required' ELSE coalesce(h.state,'quarantined') END,f.position
 FROM app.coursework_submission_files f
 JOIN app.attachment_receipts r ON (r.id,r.assignment_id,r.batch_id,r.owner_id,r.assignment_revision)=(f.receipt_id,f.assignment_id,f.batch_id,f.owner_id,f.assignment_revision) AND r.purpose='submission'
 JOIN app.attachment_uploads u ON (u.id,u.assignment_id,u.batch_id,u.owner_id,u.assignment_revision,u.purpose)=(r.upload_id,r.assignment_id,r.batch_id,r.owner_id,r.assignment_revision,r.purpose)
 LEFT JOIN app.attachment_scan_heads h ON h.receipt_id=r.id
 WHERE f.submission_id=$1 AND f.revision=$2 AND f.assignment_id=$3 AND f.batch_id=$4 AND f.owner_id=$5 AND f.assignment_revision=$6 ORDER BY f.position LIMIT 21`, h.ID, revision, h.AssignmentID, h.BatchID, h.OwnerID, out.AssignmentRevision)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var file coursework.SubmissionFile
		var position int
		if err = rows.Scan(&file.ReceiptID, &file.Filename, &file.SHA256, &file.Bytes, &file.ReceivedAt, &file.State, &position); err != nil {
			return out, err
		}
		if position != len(out.Files)+1 {
			return out, coursework.ErrUnavailable
		}
		out.Files = append(out.Files, file)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if !canonicalID(originalSession) || !submissionManifestMatches(out, operation, count, size, digest, body) {
		return out, coursework.ErrUnavailable
	}
	out.Status = coursework.SubmissionStatus(out.Files)
	return out, nil
}

func submissionManifestMatches(out coursework.Submission, operation string, count int, size int64, digest, body []byte) bool {
	if out.Revision == 0 || out.AssignmentRevision == 0 || len(out.Files) != count || count < 1 || count > 20 || out.ReceivedAt.Before(out.OpensAt) || !out.ReceivedAt.Before(out.DueAt) {
		return false
	}
	input := coursework.SubmissionInput{ExpectedRevision: out.Revision - 1, AssignmentRevision: out.AssignmentRevision}
	var total int64
	for _, file := range out.Files {
		if file.Bytes <= 0 || file.Bytes > 100<<20 || total > (500<<20)-file.Bytes || file.ReceivedAt.Before(out.OpensAt) || !file.ReceivedAt.Before(out.DueAt) || file.ReceivedAt.After(out.ReceivedAt) {
			return false
		}
		total += file.Bytes
		input.Receipts = append(input.Receipts, file.ReceiptID)
	}
	if !input.Valid() || total != size {
		return false
	}
	expected, err := courseworkHash("submission_commit", out.AssignmentID, input)
	if err != nil || !bytes.Equal(expected, digest) {
		return false
	}
	var result coursework.SubmissionOperation
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&result) != nil {
		return false
	}
	return result == (coursework.SubmissionOperation{ID: operation, Status: "confirmed", SubmissionID: out.ID, AssignmentID: out.AssignmentID, BatchID: out.BatchID, Revision: out.Revision, AssignmentRevision: out.AssignmentRevision})
}

func (s *CourseworkStore) Submission(ctx context.Context, session identity.Session, id string) (coursework.Submission, error) {
	return s.submission(ctx, session, id, false)
}
func (s *CourseworkStore) OwnSubmission(ctx context.Context, session identity.Session, assignment string) (coursework.Submission, error) {
	return s.submission(ctx, session, assignment, true)
}
func (s *CourseworkStore) submission(ctx context.Context, session identity.Session, id string, own bool) (coursework.Submission, error) {
	var out coursework.Submission
	if !canonicalID(id) {
		return out, coursework.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, le := s.learning.learningProof(ctx)
	return withSubmissionAuthority(ctx, s.pool, false, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (coursework.Submission, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		if own {
			if _, _, err := s.learning.browserActor(ctx, tx, session, "student"); err != nil {
				return out, err
			}
			if err := tx.QueryRow(ctx, "SELECT id FROM app.coursework_submissions WHERE assignment_id=$1 AND owner_id=$2", id, session.Account.ID).Scan(&id); err != nil {
				return out, courseworkError(err)
			}
		}
		h, err := readSubmissionHead(ctx, tx, id, false)
		if err != nil {
			return out, err
		}
		if err := s.submissionAuthorityAt(ctx, tx, session, h.BatchID, h.OwnerID, p, lp, le, false, interval); err != nil {
			return out, err
		}
		h, err = readSubmissionHead(ctx, tx, id, true)
		if err != nil {
			return out, err
		}
		out, err = readSubmissionRevision(ctx, tx, h, h.Revision)
		if err != nil {
			return out, err
		}
		return out, s.submissionAuthorityAt(ctx, tx, session, h.BatchID, h.OwnerID, p, lp, le, false, interval)
	})
}

func (s *CourseworkStore) SubmissionHistory(ctx context.Context, session identity.Session, id string, before uint64, limit int) (coursework.SubmissionHistory, error) {
	out := coursework.SubmissionHistory{Revisions: []coursework.Submission{}}
	if !canonicalID(id) || before >= 1<<63-1 || limit < 1 || limit > 100 {
		return out, coursework.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, le := s.learning.learningProof(ctx)
	return withSubmissionAuthority(ctx, s.pool, false, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (coursework.SubmissionHistory, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		h, err := readSubmissionHead(ctx, tx, id, false)
		if err != nil {
			return out, err
		}
		if err := s.submissionAuthorityAt(ctx, tx, session, h.BatchID, h.OwnerID, p, lp, le, false, interval); err != nil {
			return out, err
		}
		h, err = readSubmissionHead(ctx, tx, id, true)
		if err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, "SELECT revision FROM app.coursework_submission_revisions WHERE submission_id=$1 AND ($2::bigint=0 OR revision<$2) ORDER BY revision DESC LIMIT $3", id, before, limit+1)
		if err != nil {
			return out, err
		}
		revisions := []uint64{}
		for rows.Next() {
			var revision uint64
			if err = rows.Scan(&revision); err != nil {
				rows.Close()
				return out, err
			}
			revisions = append(revisions, revision)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(revisions) > limit {
			revisions = revisions[:limit]
			out.NextRevision = &revisions[len(revisions)-1]
		}
		for _, revision := range revisions {
			value, err := readSubmissionRevision(ctx, tx, h, revision)
			if err != nil {
				return out, err
			}
			out.Revisions = append(out.Revisions, value)
		}
		return out, s.submissionAuthorityAt(ctx, tx, session, h.BatchID, h.OwnerID, p, lp, le, false, interval)
	})
}

func (s *CourseworkStore) Submissions(ctx context.Context, session identity.Session, assignment, cursor string, limit int) (coursework.SubmissionPage, error) {
	out := coursework.SubmissionPage{Submissions: []coursework.Submission{}}
	if !canonicalID(assignment) || (cursor != "" && !canonicalID(cursor)) || limit < 1 || limit > 100 {
		return out, coursework.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.securityProof(ctx)
	if err != nil {
		return out, err
	}
	return withSubmissionAuthority(ctx, s.pool, false, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (coursework.SubmissionPage, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_assignments WHERE id=$1", assignment).Scan(&batch); err != nil {
			return out, courseworkError(err)
		}
		if err := s.submissionAuthorityAt(ctx, tx, session, batch, "", p, learningProof{}, nil, true, interval); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, "SELECT id FROM app.coursework_submissions WHERE assignment_id=$1 AND ($2='' OR id>nullif($2,'')::uuid) ORDER BY id LIMIT $3", assignment, cursor, limit+1)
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
			h, err := readSubmissionHead(ctx, tx, id, true)
			if err != nil {
				return out, err
			}
			value, err := readSubmissionRevision(ctx, tx, h, h.Revision)
			if err != nil {
				return out, err
			}
			out.Submissions = append(out.Submissions, value)
		}
		err = s.submissionAuthorityAt(ctx, tx, session, batch, "", p, learningProof{}, nil, true, interval)
		return out, err
	})
}

func (s *CourseworkStore) SubmissionOperation(ctx context.Context, session identity.Session, key string) (coursework.SubmissionOperation, error) {
	var out coursework.SubmissionOperation
	if !canonicalID(key) {
		return out, coursework.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, err := s.learning.learningProof(ctx)
	if err != nil {
		return out, err
	}
	return withSubmissionAuthority(ctx, s.pool, false, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (coursework.SubmissionOperation, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		var actor, batch, originalSession string
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT actor_id,batch_id,result_body,session_id FROM app.coursework_operations WHERE id=$1 AND kind='submission_commit'", key).Scan(&actor, &batch, &body, &originalSession); err != nil {
			return out, courseworkError(err)
		}
		if actor != session.Account.ID || originalSession != session.ID {
			return out, coursework.ErrNotFound
		}
		if err := s.submissionAuthorityAt(ctx, tx, session, batch, actor, p, lp, nil, false, interval); err != nil {
			return out, err
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return out, err
		}
		h, err := readSubmissionHead(ctx, tx, out.SubmissionID, true)
		if err != nil {
			return out, err
		}
		if h.OwnerID != actor || h.BatchID != batch || h.AssignmentID != out.AssignmentID || out.ID != key {
			return out, coursework.ErrUnavailable
		}
		if err = submissionOriginalOperationAt(ctx, tx, out.SubmissionID, out.Revision, key); err != nil {
			return out, err
		}
		if _, err = readSubmissionRevision(ctx, tx, h, out.Revision); err != nil {
			return out, err
		}
		return out, s.submissionAuthorityAt(ctx, tx, session, batch, actor, p, lp, nil, false, interval)
	})
}

func submissionOriginalOperationAt(ctx context.Context, tx pgx.Tx, submission string, revision uint64, operation string) error {
	var original string
	if err := tx.QueryRow(ctx, "SELECT operation_id FROM app.coursework_submission_revisions WHERE submission_id=$1 AND revision=$2", submission, revision).Scan(&original); err != nil {
		return courseworkError(err)
	}
	if original != operation {
		return coursework.ErrConflict
	}
	return nil
}
