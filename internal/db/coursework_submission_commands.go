package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *CourseworkStore) submissionStudentAt(ctx context.Context, tx pgx.Tx, session identity.Session, batch string, p securityHistory, lp learningProof) error {
	if err := s.securityAt(ctx, tx, p); err != nil {
		return err
	}
	if _, _, err := s.learning.browserActor(ctx, tx, session, "student"); err != nil {
		return err
	}
	_, err := s.learning.learningAt(ctx, tx, session, batch, true, lp)
	return err
}

func (s *CourseworkStore) submissionAccessAt(ctx context.Context, tx pgx.Tx, session identity.Session, batch, owner string, p securityHistory, lp learningProof, le error) error {
	if err := s.securityAt(ctx, tx, p); err != nil {
		return err
	}
	actor, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return err
	}
	if actor.Role == "student" {
		if owner != actor.ID {
			return coursework.ErrNotFound
		}
		if le != nil {
			return le
		}
		return s.submissionStudentAt(ctx, tx, session, batch, p, lp)
	}
	_, err = s.staffAt(ctx, tx, session, batch, authorization.GradeSubmission, p)
	return err
}

func (s *CourseworkStore) CommitSubmission(ctx context.Context, session identity.Session, assignment, key string, input coursework.SubmissionInput) (coursework.SubmissionOperation, error) {
	var out coursework.SubmissionOperation
	if !canonicalID(assignment) || !canonicalID(key) || !input.Valid() {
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
	return withSubmissionAuthority(ctx, s.pool, true, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (coursework.SubmissionOperation, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_assignments WHERE id=$1", assignment).Scan(&batch); err != nil {
			return out, courseworkError(err)
		}
		authorize := func() error {
			if err := s.submissionStudentAt(ctx, tx, session, batch, p, lp); err != nil {
				return err
			}
			return s.submissionAuthorityAt(ctx, tx, session, batch, session.Account.ID, p, lp, nil, false, interval)
		}
		if err := authorize(); err != nil {
			return out, err
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,280028))", "submission:"+assignment+":"+session.Account.ID); err != nil {
			return out, err
		}
		digest, err := courseworkHash("submission_commit", assignment, input)
		if err != nil {
			return out, err
		}
		prior, found, err := submissionReplay(ctx, tx, session, key, digest)
		if err != nil {
			return out, err
		}
		if found {
			h, err := readSubmissionHead(ctx, tx, prior.SubmissionID, true)
			if err != nil {
				return out, err
			}
			if h.AssignmentID != assignment || h.OwnerID != session.Account.ID || h.BatchID != batch || prior.ID != key {
				return out, coursework.ErrConflict
			}
			if err = submissionOriginalOperationAt(ctx, tx, prior.SubmissionID, prior.Revision, key); err != nil {
				return out, err
			}
			if _, err = readSubmissionRevision(ctx, tx, h, prior.Revision); err != nil {
				return out, err
			}
			return prior, authorize()
		}
		a, err := readAssignment(ctx, tx, assignment, false)
		if err != nil {
			return out, err
		}
		if !a.Published || a.Revision != input.AssignmentRevision {
			return out, coursework.ErrConflict
		}
		id := key
		var revision uint64
		err = tx.QueryRow(ctx, "SELECT id,revision FROM app.coursework_submissions WHERE assignment_id=$1 AND owner_id=$2 FOR UPDATE", assignment, session.Account.ID).Scan(&id, &revision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		if revision != input.ExpectedRevision {
			return out, coursework.ErrConflict
		}
		ids := slices.Clone(input.Receipts)
		slices.Sort(ids)
		var total int64
		for n, r := range ids {
			var upload string
			if err := tx.QueryRow(ctx, "SELECT upload_id FROM app.attachment_receipts WHERE id=$1 AND assignment_id=$2 AND batch_id=$3 AND owner_id=$4 AND assignment_revision=$5 AND purpose='submission'", r, assignment, batch, session.Account.ID, input.AssignmentRevision).Scan(&upload); err != nil {
				return out, courseworkError(err)
			}
			if _, err := readAttachmentUpload(ctx, tx, upload, true); err != nil {
				return out, err
			}
			var size int64
			var received time.Time
			if err := tx.QueryRow(ctx, "SELECT byte_length,received_at FROM app.attachment_receipts WHERE id=$1", r).Scan(&size, &received); err != nil {
				return out, err
			}
			if received.Before(a.OpensAt) || !received.Before(a.DueAt) {
				return out, coursework.ErrConflict
			}
			if err := attachments.CheckQuota(attachments.Submission, n, total, size); err != nil {
				return out, coursework.ErrValidation
			}
			total += size
		}
		if err := authorize(); err != nil {
			return out, err
		}
		if err := submissionWindowAt(ctx, tx, a); err != nil {
			return out, err
		}
		if revision == 0 {
			if _, err := tx.Exec(ctx, "INSERT INTO app.coursework_submissions(id,assignment_id,batch_id,owner_id,revision) VALUES($1,$2,$3,$4,1)", id, assignment, batch, session.Account.ID); err != nil {
				return out, err
			}
		}
		out = coursework.SubmissionOperation{ID: key, Status: "confirmed", SubmissionID: id, AssignmentID: assignment, BatchID: batch, Revision: revision + 1, AssignmentRevision: input.AssignmentRevision}
		body, err := json.Marshal(out)
		if err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.coursework_operations(id,actor_id,session_id,kind,batch_id,assignment_id,request_hash,result_body) VALUES($1,$2,$3,'submission_commit',$4,$5,$6,$7)`, key, session.Account.ID, session.ID, batch, assignment, digest, string(body)); err != nil {
			return out, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.coursework_submission_revisions(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision,operation_id,file_count,byte_length) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, out.Revision, assignment, batch, session.Account.ID, input.AssignmentRevision, key, len(ids), total); err != nil {
			return out, err
		}
		for position, r := range input.Receipts {
			if _, err = tx.Exec(ctx, `INSERT INTO app.coursework_submission_files(submission_id,revision,assignment_id,batch_id,owner_id,assignment_revision,position,receipt_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, id, out.Revision, assignment, batch, session.Account.ID, input.AssignmentRevision, position+1, r); err != nil {
				return out, err
			}
		}
		if revision > 0 {
			tag, err := tx.Exec(ctx, "UPDATE app.coursework_submissions SET revision=$3 WHERE id=$1 AND revision=$2", id, revision, out.Revision)
			if err != nil {
				return out, err
			}
			if tag.RowsAffected() != 1 {
				return out, coursework.ErrConflict
			}
		}
		if _, err := tx.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE"); err != nil {
			return out, err
		}
		if err := authorize(); err != nil {
			return out, err
		}
		return out, submissionWindowAt(ctx, tx, a)
	})
}

func submissionWindowAt(ctx context.Context, tx pgx.Tx, a coursework.Assignment) error {
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if !a.Published || now.Before(a.OpensAt) || !now.Before(a.DueAt) {
		return coursework.ErrConflict
	}
	return nil
}

func submissionReplay(ctx context.Context, tx pgx.Tx, session identity.Session, key string, digest []byte) (coursework.SubmissionOperation, bool, error) {
	var out coursework.SubmissionOperation
	var actor, kind, originalSession string
	var stored, body []byte
	err := tx.QueryRow(ctx, "SELECT actor_id,kind,request_hash,result_body,session_id FROM app.coursework_operations WHERE id=$1", key).Scan(&actor, &kind, &stored, &body, &originalSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if actor != session.Account.ID || originalSession != session.ID || kind != "submission_commit" || !bytes.Equal(stored, digest) {
		return out, true, coursework.ErrConflict
	}
	err = json.Unmarshal(body, &out)
	return out, true, err
}
