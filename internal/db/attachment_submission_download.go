package db

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

type submissionGrantRecord struct {
	outcome                                           attachments.SubmissionGrantOutcome
	account, session, batch, assignment, owner, reset string
	generation, assignmentRevision                    uint64
	hash, sessionHash                                 []byte
	consumed                                          *time.Time
}

const submissionGrantSelect = `SELECT operation_id,account_id,session_id,receipt_id,coalesce(submission_id::text,''),coalesce(submission_revision,0),issued_at,expires_at,consumed_at,
 batch_id,coalesce(assignment_id::text,''),coalesce(assignment_revision,0),coalesce(submission_owner_id::text,''),coalesce(submission_session_generation,0),submission_session_hash,coalesce(submission_password_reset,''),token_hash FROM app.attachment_download_grants`

func scanSubmissionGrant(row pgx.Row) (submissionGrantRecord, error) {
	var g submissionGrantRecord
	err := row.Scan(&g.outcome.OperationID, &g.account, &g.session, &g.outcome.ReceiptID, &g.outcome.SubmissionID, &g.outcome.SubmissionRevision, &g.outcome.IssuedAt, &g.outcome.ExpiresAt, &g.consumed,
		&g.batch, &g.assignment, &g.assignmentRevision, &g.owner, &g.generation, &g.sessionHash, &g.reset, &g.hash)
	return g, err
}

func (g submissionGrantRecord) matchesSession(session identity.Session) bool {
	return g.session == session.ID && g.account == session.Account.ID && g.generation == session.Generation && len(g.sessionHash) == len(session.AccessHash) && subtle.ConstantTimeCompare(g.sessionHash, session.AccessHash[:]) == 1 && g.reset == session.PasswordResetBaseline
}

func (g submissionGrantRecord) outcomeAt(at time.Time) attachments.SubmissionGrantOutcome {
	out := g.outcome
	out.State = "issued"
	if g.consumed != nil {
		out.State = "consumed"
	} else if !at.Before(out.ExpiresAt) {
		out.State = "expired"
	}
	return out
}

func (s *AttachmentStore) IssueSubmissionDownload(ctx context.Context, session identity.Session, submission, receipt, operation string, revision uint64, hash [32]byte, ttl time.Duration) (attachments.SubmissionGrantOutcome, error) {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.SubmissionGrantOutcome{}, attachments.ErrUnavailable
	}
	if !canonicalID(submission) || !canonicalID(receipt) || !canonicalID(operation) || revision == 0 || revision >= 1<<53 || hash == [32]byte{} || ttl < time.Millisecond || ttl > time.Minute {
		return attachments.SubmissionGrantOutcome{}, attachments.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.coursework.securityProof(ctx)
	if err != nil {
		return attachments.SubmissionGrantOutcome{}, err
	}
	lp, le := s.coursework.learning.learningProof(ctx)
	return withSubmissionAuthority(ctx, s.pool, true, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (attachments.SubmissionGrantOutcome, error) {
		zero := attachments.SubmissionGrantOutcome{}
		source, err := s.submissionDownloadAt(ctx, tx, session, submission, receipt, revision, p, lp, le, interval)
		if err != nil {
			return zero, err
		}
		actor, err := s.coursework.accounts.currentActor(ctx, tx, session, false)
		if err != nil {
			return zero, err
		}
		if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,270027))", "attachment-grant:"+actor.ID+":"+operation); err != nil {
			return zero, err
		}
		g, err := scanSubmissionGrant(tx.QueryRow(ctx, submissionGrantSelect+" WHERE account_id=$1 AND operation_id=$2 FOR UPDATE", actor.ID, operation))
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return zero, err
		}
		found := err == nil
		if found && (!g.matchesSession(session) || !submissionGrantSource(g, source) || subtle.ConstantTimeCompare(g.hash, hash[:]) != 1) {
			return zero, attachments.ErrConflict
		}
		if err = s.coursework.submissionAuthorityAt(ctx, tx, session, source.Receipt.Binding.BatchID, source.Receipt.Binding.OwnerID, p, lp, le, false, interval); err != nil {
			return zero, err
		}
		if found {
			var at time.Time
			if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
				return zero, err
			}
			out := g.outcomeAt(at)
			if out.State != "issued" {
				return zero, attachments.ErrConflict
			}
			return out, nil
		}
		b := source.Receipt.Binding
		out := attachments.SubmissionGrantOutcome{OperationID: operation, SubmissionID: submission, SubmissionRevision: revision, ReceiptID: receipt, State: "issued"}
		err = tx.QueryRow(ctx, `INSERT INTO app.attachment_download_grants(token_hash,operation_id,account_id,session_id,receipt_id,batch_id,authorization_revision,issued_at,expires_at,
 submission_id,submission_revision,assignment_id,assignment_revision,submission_owner_id,submission_session_generation,submission_session_hash,submission_password_reset)
 SELECT $1,$2,$3,$4,$5,$6,$7,at,at+$8*interval '1 millisecond',$9,$10,$11,$12,$13,$14,$15,$16 FROM (SELECT clock_timestamp() AS at) clock RETURNING issued_at,expires_at`,
			hash[:], operation, actor.ID, session.ID, receipt, b.BatchID, actor.Revision, ttl.Milliseconds(), submission, revision, b.AssignmentID, b.AssignmentRevision, b.OwnerID, session.Generation, session.AccessHash[:], session.PasswordResetBaseline).Scan(&out.IssuedAt, &out.ExpiresAt)
		if err != nil {
			return zero, err
		}
		if err = s.coursework.submissionAuthorityAt(ctx, tx, session, b.BatchID, b.OwnerID, p, lp, le, false, interval); err != nil {
			return zero, err
		}
		return out, nil
	})
}

func (s *AttachmentStore) SubmissionDownloadOperation(ctx context.Context, session identity.Session, submission, operation string) (attachments.SubmissionGrantOutcome, error) {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.SubmissionGrantOutcome{}, attachments.ErrUnavailable
	}
	if !canonicalID(submission) || !canonicalID(operation) {
		return attachments.SubmissionGrantOutcome{}, attachments.ErrValidation
	}
	ctx, cancel := submissionRequestContext(ctx, session)
	defer cancel()
	p, err := s.coursework.securityProof(ctx)
	if err != nil {
		return attachments.SubmissionGrantOutcome{}, err
	}
	lp, le := s.coursework.learning.learningProof(ctx)
	return withSubmissionAuthority(ctx, s.pool, false, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (attachments.SubmissionGrantOutcome, error) {
		zero := attachments.SubmissionGrantOutcome{}
		if err := s.coursework.securityAt(ctx, tx, p); err != nil {
			return zero, err
		}
		g, err := scanSubmissionGrant(tx.QueryRow(ctx, submissionGrantSelect+" WHERE account_id=$1 AND operation_id=$2 AND submission_id=$3", session.Account.ID, operation, submission))
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, attachments.ErrNotFound
		}
		if err != nil {
			return zero, err
		}
		if !g.matchesSession(session) {
			return zero, identity.ErrSessionStale
		}
		source, err := s.submissionDownloadAt(ctx, tx, session, submission, g.outcome.ReceiptID, g.outcome.SubmissionRevision, p, lp, le, interval)
		if err != nil {
			return zero, err
		}
		if !submissionGrantSource(g, source) {
			return zero, attachments.ErrIntegrity
		}
		g, err = scanSubmissionGrant(tx.QueryRow(ctx, submissionGrantSelect+" WHERE token_hash=$1 FOR SHARE", g.hash))
		if err != nil {
			return zero, err
		}
		if err = s.coursework.submissionAuthorityAt(ctx, tx, session, g.batch, g.owner, p, lp, le, false, interval); err != nil {
			return zero, err
		}
		var at time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
			return zero, err
		}
		return g.outcomeAt(at), nil
	})
}

func (s *AttachmentStore) submissionDownloadAt(ctx context.Context, tx pgx.Tx, session identity.Session, submission, receipt string, revision uint64, p securityHistory, lp learningProof, le error, interval *submissionAuthorityInterval) (attachments.DownloadSource, error) {
	var source attachments.DownloadSource
	if err := s.coursework.securityAt(ctx, tx, p); err != nil {
		return source, err
	}
	h, err := readSubmissionHead(ctx, tx, submission, false)
	if err != nil {
		return source, err
	}
	if err = s.coursework.submissionAuthorityAt(ctx, tx, session, h.BatchID, h.OwnerID, p, lp, le, false, interval); err != nil {
		return source, err
	}
	h, err = readSubmissionHead(ctx, tx, submission, true)
	if err != nil {
		return source, err
	}
	if h.Revision != revision {
		return source, attachments.ErrNotFound
	}
	manifest, err := readSubmissionRevision(ctx, tx, h, revision)
	if err != nil {
		return source, err
	}
	r := &source.Receipt
	r.ID = receipt
	err = tx.QueryRow(ctx, `SELECT r.upload_id,r.owner_id,r.batch_id,r.assignment_id,r.assignment_revision,r.purpose,r.object_key,r.object_version,r.object_etag,encode(r.sha256,'hex'),r.byte_length,r.received_at,u.filename
 FROM app.coursework_submission_files f JOIN app.attachment_receipts r ON (r.id,r.assignment_id,r.batch_id,r.owner_id,r.assignment_revision)=(f.receipt_id,f.assignment_id,f.batch_id,f.owner_id,f.assignment_revision)
 JOIN app.attachment_uploads u ON u.id=r.upload_id JOIN app.attachment_scan_heads h ON h.receipt_id=r.id
 WHERE f.submission_id=$1 AND f.revision=$2 AND f.receipt_id=$3 AND r.purpose='submission' AND h.state='released' AND u.state='released' FOR SHARE OF h,u`, submission, revision, receipt).Scan(
		&r.UploadID, &r.Binding.OwnerID, &r.Binding.BatchID, &r.Binding.AssignmentID, &r.Binding.AssignmentRevision, &r.Binding.Purpose, &r.Object.Key, &r.Object.Version, &r.Object.ETag, &r.Object.SHA256, &r.Object.Bytes, &r.ReceivedAt, &source.Filename)
	if errors.Is(err, pgx.ErrNoRows) {
		return source, attachments.ErrNotFound
	}
	if err != nil {
		return source, err
	}
	if err = r.ValidateFor(r.Binding); err != nil {
		return source, err
	}
	if r.Binding.AssignmentRevision == 0 || r.Binding.AssignmentRevision != manifest.AssignmentRevision || r.Binding.OwnerID != h.OwnerID || r.Binding.BatchID != h.BatchID || r.Binding.AssignmentID != h.AssignmentID {
		return source, attachments.ErrIntegrity
	}
	source.SubmissionID, source.SubmissionRevision = submission, revision
	return source, nil
}

func submissionTransferUntil(interval *submissionAuthorityInterval) time.Time {
	end := interval.session
	for _, bound := range []time.Time{interval.security, interval.scope} {
		if !bound.IsZero() && bound.Before(end) {
			end = bound
		}
	}
	return end
}
