package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/jackc/pgx/v5"
)

func (s *AttachmentStore) ClaimWork(ctx context.Context, msg jobs.Message) (attachments.Work, error) {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.Work{}, attachments.ErrUnavailable
	}
	if msg.ID <= 0 || msg.ReadCount < 1 || (msg.ReadCount > jobs.MaxDeliveries && msg.Kind != "attachment_scan") || !canonicalID(msg.OperationKey) || (msg.Kind != "attachment_finalize" && msg.Kind != "attachment_scan" && msg.Kind != "attachment_cleanup") {
		return attachments.Work{}, jobs.ErrInvalidContract
	}
	deadline, ok := ctx.Deadline()
	if !ok || deadline.After(time.Now().Add(20*time.Second)) {
		return attachments.Work{}, attachments.ErrLeaseLost
	}
	proof, err := s.coursework.securityProof(ctx)
	if err != nil {
		return attachments.Work{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attachments.Work, error) {
		if err := s.workAuthorityAt(ctx, tx, msg.OperationKey, proof); err != nil {
			return attachments.Work{}, err
		}
		work := attachments.Work{Message: msg}
		var exhausted bool
		if err := tx.QueryRow(ctx, "SELECT app.exhaust_attachment_scan($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&exhausted); err != nil {
			return attachments.Work{}, err
		}
		if exhausted {
			return readAttachmentWork(ctx, tx, work)
		}
		err := tx.QueryRow(ctx, "SELECT lease_generation,lease_until FROM app.claim_attachment_delivery($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&work.LeaseGeneration, &work.LeaseUntil)
		if errors.Is(err, pgx.ErrNoRows) {
			return attachments.Work{}, attachments.ErrLeaseLost
		}
		if err != nil {
			return attachments.Work{}, err
		}
		return readAttachmentWork(ctx, tx, work)
	})
}

func (s *AttachmentStore) CheckWork(ctx context.Context, work attachments.Work) error {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.ErrUnavailable
	}
	proof, err := s.coursework.securityProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error { return s.workCurrentAt(ctx, tx, work, proof) })
}

func (s *AttachmentStore) workCurrentAt(ctx context.Context, tx pgx.Tx, work attachments.Work, proof securityHistory) error {
	if !canonicalID(work.Message.OperationKey) || work.LeaseGeneration <= 0 {
		return attachments.ErrLeaseLost
	}
	if err := s.workAuthorityAt(ctx, tx, work.Message.OperationKey, proof); err != nil {
		return err
	}
	var current bool
	if err := tx.QueryRow(ctx, "SELECT app.check_attachment_delivery($1,$2,$3,$4)", work.Message.ID, work.Message.ReadCount, work.Message.OperationKey, work.LeaseGeneration).Scan(&current); err != nil {
		return err
	}
	if !current {
		return attachments.ErrLeaseLost
	}
	var kind string
	if err := tx.QueryRow(ctx, "SELECT kind FROM app.attachment_work WHERE id=$1", work.Message.OperationKey).Scan(&kind); err != nil {
		return err
	}
	if kind != work.Message.Kind {
		return attachments.ErrLeaseLost
	}
	return nil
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

func readAttachmentWork(ctx context.Context, tx pgx.Tx, work attachments.Work) (attachments.Work, error) {
	var upload string
	var budget int64
	err := tx.QueryRow(ctx, `SELECT upload_id,operation_generation,expected_revision,budget_ms,phase,state,coalesce(source_etag,''),source_version,coalesce(encode(prepared_hash,'hex'),''),completed_at IS NOT NULL FROM app.attachment_work WHERE id=$1`, work.Message.OperationKey).Scan(&upload, &work.OperationGeneration, &work.ExpectedRevision, &budget, &work.Phase, &work.State, &work.Source.ETag, &work.Source.Version, &work.PreparedHash, &work.Completed)
	if err != nil {
		return attachments.Work{}, err
	}
	work.Upload, err = readAttachmentUpload(ctx, tx, upload, true)
	if err != nil {
		return attachments.Work{}, err
	}
	work.Upload.Receipt, err = readAttachmentReceipt(ctx, tx, work.Upload)
	if err != nil {
		return attachments.Work{}, err
	}
	rows, err := tx.Query(ctx, `SELECT part_number,byte_length,coalesce(etag,'') FROM app.attachment_parts WHERE upload_id=$1 ORDER BY part_number LIMIT 50`, upload)
	if err != nil {
		return attachments.Work{}, err
	}
	defer rows.Close()
	work.Parts = nil
	for rows.Next() {
		var part attachments.Part
		if err = rows.Scan(&part.Number, &part.Bytes, &part.ETag); err != nil {
			return attachments.Work{}, err
		}
		work.Parts = append(work.Parts, part)
	}
	if err = rows.Err(); err != nil {
		return attachments.Work{}, err
	}
	work.Budget = time.Duration(budget) * time.Millisecond
	work.Source.Key = "staging/" + upload
	work.Source.Bytes = work.Upload.ExpectedBytes
	return work, err
}
