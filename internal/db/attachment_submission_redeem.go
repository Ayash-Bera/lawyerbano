package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AttachmentStore) isSubmissionDownload(ctx context.Context, hash [32]byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return submissionDownloadPurpose(s.pool.QueryRow(ctx, `SELECT CASE
 WHEN material_id IS NOT NULL AND material_revision>0
 AND submission_id IS NULL AND submission_revision IS NULL AND assignment_id IS NULL AND assignment_revision IS NULL
 AND submission_owner_id IS NULL AND submission_session_generation IS NULL AND submission_session_hash IS NULL AND submission_password_reset IS NULL THEN 'material'
 WHEN material_id IS NULL AND material_revision IS NULL AND submission_id IS NOT NULL AND submission_revision>0
 AND assignment_id IS NOT NULL AND assignment_revision>0 AND submission_owner_id IS NOT NULL AND submission_session_generation>0
 AND octet_length(submission_session_hash)=32 AND submission_password_reset IS NOT NULL THEN 'submission'
 ELSE '' END FROM app.attachment_download_grants WHERE token_hash=$1`, hash[:]))
}

func submissionDownloadPurpose(row pgx.Row) (bool, error) {
	var purpose string
	err := row.Scan(&purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, attachments.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	switch purpose {
	case "material":
		return false, nil
	case "submission":
		return true, nil
	default:
		return false, attachments.ErrIntegrity
	}
}

func (s *AttachmentStore) redeemSubmissionDownload(ctx context.Context, hash [32]byte) (attachments.DownloadSource, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p, err := s.coursework.securityProof(ctx)
	if err != nil {
		return attachments.DownloadSource{}, err
	}
	lp, le := s.coursework.learning.learningProof(ctx)
	return withSubmissionAuthority(ctx, s.pool, true, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (attachments.DownloadSource, error) {
		zero := attachments.DownloadSource{}
		if err := s.coursework.securityAt(ctx, tx, p); err != nil {
			return zero, err
		}
		g, err := scanSubmissionGrant(tx.QueryRow(ctx, submissionGrantSelect+" WHERE token_hash=$1 AND submission_id IS NOT NULL AND consumed_at IS NULL AND expires_at>clock_timestamp()", hash[:]))
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, attachments.ErrNotFound
		}
		if err != nil {
			return zero, err
		}
		session, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", g.session))
		if err != nil || pending || !g.matchesSession(session) {
			return zero, identity.ErrSessionStale
		}
		source, err := s.submissionDownloadAt(ctx, tx, session, g.outcome.SubmissionID, g.outcome.ReceiptID, g.outcome.SubmissionRevision, p, lp, le, interval)
		if err != nil {
			return zero, err
		}
		if !submissionGrantSource(g, source) {
			return zero, attachments.ErrIntegrity
		}
		g, err = scanSubmissionGrant(tx.QueryRow(ctx, submissionGrantSelect+" WHERE token_hash=$1 FOR UPDATE", hash[:]))
		if err != nil {
			return zero, err
		}
		if g.consumed != nil {
			return zero, attachments.ErrNotFound
		}
		if err = s.coursework.submissionAuthorityAt(ctx, tx, session, g.batch, g.owner, p, lp, le, false, interval); err != nil {
			return zero, err
		}
		err = tx.QueryRow(ctx, `UPDATE app.attachment_download_grants SET consumed_at=clock_timestamp() WHERE token_hash=$1 AND consumed_at IS NULL AND expires_at>clock_timestamp() RETURNING consumed_at`, hash[:]).Scan(&source.Redemption.ConsumedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, attachments.ErrNotFound
		}
		if err != nil {
			return zero, err
		}
		if err = s.coursework.submissionAuthorityAt(ctx, tx, session, g.batch, g.owner, p, lp, le, false, interval); err != nil {
			return zero, err
		}
		source.Redemption.Hash = hash
		source.AuthorityUntil = submissionTransferUntil(interval)
		return source, nil
	})
}

func submissionGrantSource(g submissionGrantRecord, source attachments.DownloadSource) bool {
	b := source.Receipt.Binding
	return g.outcome.SubmissionID == source.SubmissionID && g.outcome.SubmissionRevision == source.SubmissionRevision && g.outcome.ReceiptID == source.Receipt.ID &&
		g.batch == b.BatchID && g.owner == b.OwnerID && g.assignment == b.AssignmentID && g.assignmentRevision == b.AssignmentRevision && b.Purpose == attachments.Submission
}

func (s *AttachmentStore) revalidateSubmissionDownload(ctx context.Context, original attachments.DownloadSource) error {
	if !canonicalID(original.SubmissionID) || original.SubmissionRevision == 0 || original.SubmissionRevision >= 1<<53 || original.AuthorityUntil.IsZero() || !time.Now().Before(original.AuthorityUntil) {
		return attachments.ErrNotFound
	}
	ctx, cancel := context.WithDeadline(ctx, original.AuthorityUntil)
	defer cancel()
	p, err := s.coursework.securityProof(ctx)
	if err != nil {
		return err
	}
	lp, le := s.coursework.learning.learningProof(ctx)
	_, err = withSubmissionAuthority(ctx, s.pool, false, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (struct{}, error) {
		zero := struct{}{}
		if err := s.coursework.securityAt(ctx, tx, p); err != nil {
			return zero, err
		}
		g, err := scanSubmissionGrant(tx.QueryRow(ctx, submissionGrantSelect+" WHERE token_hash=$1 AND consumed_at=$2 AND submission_id IS NOT NULL", original.Redemption.Hash[:], original.Redemption.ConsumedAt))
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, attachments.ErrNotFound
		}
		if err != nil {
			return zero, err
		}
		if !submissionGrantSource(g, original) {
			return zero, attachments.ErrIntegrity
		}
		session, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", g.session))
		if err != nil || pending || !g.matchesSession(session) {
			return zero, identity.ErrSessionStale
		}
		current, err := s.submissionDownloadAt(ctx, tx, session, g.outcome.SubmissionID, g.outcome.ReceiptID, g.outcome.SubmissionRevision, p, lp, le, interval)
		if err != nil {
			return zero, err
		}
		a, b := original.Receipt, current.Receipt
		if a.ID != b.ID || a.UploadID != b.UploadID || a.Binding != b.Binding || a.Object != b.Object || !a.ReceivedAt.Equal(b.ReceivedAt) || original.Filename != current.Filename {
			return zero, attachments.ErrIntegrity
		}
		var consumed time.Time
		if err = tx.QueryRow(ctx, "SELECT consumed_at FROM app.attachment_download_grants WHERE token_hash=$1 FOR SHARE", original.Redemption.Hash[:]).Scan(&consumed); err != nil {
			return zero, err
		}
		if !consumed.Equal(original.Redemption.ConsumedAt) {
			return zero, attachments.ErrNotFound
		}
		if err = s.coursework.submissionAuthorityAt(ctx, tx, session, g.batch, g.owner, p, lp, le, false, interval); err != nil {
			return zero, err
		}
		if !time.Now().Before(original.AuthorityUntil) {
			return zero, attachments.ErrNotFound
		}
		return zero, nil
	})
	if err == nil && !time.Now().Before(original.AuthorityUntil) {
		return attachments.ErrNotFound
	}
	return err
}
