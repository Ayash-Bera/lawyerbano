package db

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type attachmentWorkProof struct {
	operation, upload, session string
	binding                    attachments.Binding
	security                   securityHistory
	learning                   learningProof
	original                   identity.Session
	interval                   *submissionAuthorityInterval
}

func withAttachmentAuthority[T any](ctx context.Context, pool *pgxpool.Pool, proof *attachmentWorkProof, mutation bool, fn func(context.Context, pgx.Tx) (T, error)) (T, error) {
	if proof.binding.Purpose == attachments.Material {
		return withTx(ctx, pool, fn)
	}
	ctx, cancel := submissionRequestContext(ctx, proof.original)
	defer cancel()
	return withSubmissionAuthority(ctx, pool, mutation, func(ctx context.Context, tx pgx.Tx, interval *submissionAuthorityInterval) (T, error) {
		proof.interval = interval
		return fn(ctx, tx)
	})
}

func withAttachmentAuthorityErr(ctx context.Context, pool *pgxpool.Pool, proof *attachmentWorkProof, mutation bool, fn func(context.Context, pgx.Tx) error) error {
	_, err := withAttachmentAuthority(ctx, pool, proof, mutation, func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		return struct{}{}, fn(ctx, tx)
	})
	return err
}

func (s *AttachmentStore) uploadProof(ctx context.Context, id string) (attachmentWorkProof, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var p attachmentWorkProof
	if s == nil || s.pool == nil || s.coursework == nil {
		return p, attachments.ErrUnavailable
	}
	if !canonicalID(id) {
		return p, attachments.ErrValidation
	}
	p.upload = id
	err := s.pool.QueryRow(ctx, `SELECT session_id,owner_id,batch_id,coalesce(material_id::text,''),coalesce(assignment_id::text,''),purpose,coalesce(assignment_revision,0) FROM app.attachment_uploads WHERE id=$1`, id).Scan(&p.session, &p.binding.OwnerID, &p.binding.BatchID, &p.binding.MaterialID, &p.binding.AssignmentID, &p.binding.Purpose, &p.binding.AssignmentRevision)
	if err != nil {
		return p, courseworkError(err)
	}
	if err = p.binding.Validate(); err != nil {
		return p, err
	}
	if p.binding.Purpose == attachments.Submission {
		var pending bool
		p.original, pending, err = scanSession(s.pool.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", p.session))
		if err != nil || pending || p.original.Account.ID != p.binding.OwnerID {
			return p, identity.ErrSessionStale
		}
		var stop context.CancelFunc
		ctx, stop = submissionRequestContext(ctx, p.original)
		defer stop()
	}
	p.security, err = s.coursework.securityProof(ctx)
	if err != nil {
		return p, err
	}
	if p.binding.Purpose == attachments.Submission {
		p.learning, err = s.coursework.learning.learningProof(ctx)
	}
	return p, err
}

func (s *AttachmentStore) workProof(ctx context.Context, id string) (attachmentWorkProof, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var p attachmentWorkProof
	if s == nil || s.pool == nil || s.coursework == nil {
		return p, attachments.ErrUnavailable
	}
	if !canonicalID(id) {
		return p, attachments.ErrValidation
	}
	var upload string
	if err := s.pool.QueryRow(ctx, "SELECT upload_id FROM app.attachment_work WHERE id=$1", id).Scan(&upload); err != nil {
		return p, courseworkError(err)
	}
	p, err := s.uploadProof(ctx, upload)
	p.operation = id
	return p, err
}

func (s *AttachmentStore) uploadAuthorityAt(ctx context.Context, tx pgx.Tx, session identity.Session, b attachments.Binding, p attachmentWorkProof, transfer bool) error {
	if b != p.binding || b.OwnerID != session.Account.ID {
		return attachments.ErrNotFound
	}
	if err := s.coursework.securityAt(ctx, tx, p.security); err != nil {
		return err
	}
	if b.Purpose == attachments.Material {
		if _, err := s.coursework.staffAt(ctx, tx, session, b.BatchID, authorization.UploadMaterial, p.security); err != nil {
			return err
		}
		if _, err := readMaterial(ctx, tx, b.MaterialID, false); err != nil {
			return err
		}
		_, err := s.coursework.staffAt(ctx, tx, session, b.BatchID, authorization.UploadMaterial, p.security)
		return err
	}
	if b.Purpose != attachments.Submission {
		return attachments.ErrUnavailable
	}
	if session.ID != p.session || p.interval == nil {
		return identity.ErrSessionStale
	}
	if err := s.coursework.submissionStudentAt(ctx, tx, session, b.BatchID, p.security, p.learning); err != nil {
		return err
	}
	if err := s.coursework.submissionAuthorityAt(ctx, tx, session, b.BatchID, b.OwnerID, p.security, p.learning, nil, false, p.interval); err != nil {
		return err
	}
	a, err := readAssignment(ctx, tx, b.AssignmentID, false)
	if err != nil {
		return err
	}
	if a.BatchID != b.BatchID || (transfer && a.Revision != b.AssignmentRevision) {
		return coursework.ErrConflict
	}
	if err := s.coursework.submissionAuthorityAt(ctx, tx, session, b.BatchID, b.OwnerID, p.security, p.learning, nil, false, p.interval); err != nil {
		return err
	}
	if transfer {
		return submissionWindowAt(ctx, tx, a)
	}
	return nil
}

func (s *AttachmentStore) workPurposeAuthorityAt(ctx context.Context, tx pgx.Tx, id string, p attachmentWorkProof) error {
	return s.workAuthorityForTransferAt(ctx, tx, id, p, false)
}

func (s *AttachmentStore) workAuthorityForTransferAt(ctx context.Context, tx pgx.Tx, id string, p attachmentWorkProof, requireTransfer bool) error {
	if id != p.operation {
		return attachments.ErrLeaseLost
	}
	if err := s.coursework.securityAt(ctx, tx, p.security); err != nil {
		return err
	}
	var upload, sessionID, phase, state string
	var b attachments.Binding
	err := tx.QueryRow(ctx, `SELECT u.id,u.session_id,u.owner_id,u.batch_id,coalesce(u.material_id::text,''),coalesce(u.assignment_id::text,''),u.purpose,coalesce(u.assignment_revision,0),w.phase,w.state FROM app.attachment_work w JOIN app.attachment_uploads u ON u.id=w.upload_id WHERE w.id=$1`, id).Scan(&upload, &sessionID, &b.OwnerID, &b.BatchID, &b.MaterialID, &b.AssignmentID, &b.Purpose, &b.AssignmentRevision, &phase, &state)
	if err != nil {
		return courseworkError(err)
	}
	if upload != p.upload || sessionID != p.session || b != p.binding {
		return attachments.ErrIntegrity
	}
	session, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", sessionID))
	if err != nil || pending || session.Account.ID != b.OwnerID {
		return identity.ErrSessionStale
	}
	if b.Purpose == attachments.Submission {
		session = p.original
	}
	return s.uploadAuthorityAt(ctx, tx, session, b, p, requireTransfer || (phase != "scan" && state != "complete"))
}

func (s *AttachmentStore) workAuthorityAt(ctx context.Context, tx pgx.Tx, id string, proof securityHistory) error {
	if err := s.coursework.securityAt(ctx, tx, proof); err != nil {
		return err
	}
	var owner, sessionID, batch, material, purpose string
	if err := tx.QueryRow(ctx, `SELECT u.owner_id,u.session_id,u.batch_id,coalesce(u.material_id::text,''),u.purpose FROM app.attachment_work w JOIN app.attachment_uploads u ON u.id=w.upload_id WHERE w.id=$1`, id).Scan(&owner, &sessionID, &batch, &material, &purpose); err != nil {
		return courseworkError(err)
	}
	if purpose != "material" {
		return attachments.ErrUnavailable
	}
	session, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", sessionID))
	if err != nil || pending || session.Account.ID != owner {
		return identity.ErrSessionStale
	}
	if _, err = s.coursework.staffAt(ctx, tx, session, batch, authorization.UploadMaterial, proof); err != nil {
		return err
	}
	_, err = readMaterial(ctx, tx, material, false)
	return err
}
