package db

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AttachmentStore) IssueDownload(ctx context.Context, session identity.Session, receipt, operation string, revision uint64, hash [32]byte, ttl time.Duration) (attachments.DownloadGrant, error) {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.DownloadGrant{}, attachments.ErrUnavailable
	}
	if !canonicalID(receipt) || !canonicalID(operation) || revision == 0 || revision >= 1<<63 || hash == [32]byte{} || ttl < time.Millisecond || ttl > time.Minute {
		return attachments.DownloadGrant{}, attachments.ErrValidation
	}
	proof, err := s.coursework.securityProof(ctx)
	if err != nil {
		return attachments.DownloadGrant{}, err
	}
	lp, le := s.coursework.learning.learningProof(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attachments.DownloadGrant, error) {
		source, err := s.downloadAt(ctx, tx, session, receipt, revision, proof, lp, le)
		if err != nil {
			return attachments.DownloadGrant{}, err
		}
		actor, _, err := s.coursework.learning.browserActor(ctx, tx, session)
		if err != nil {
			return attachments.DownloadGrant{}, err
		}
		if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,270027))", "attachment-grant:"+actor.ID+":"+operation); err != nil {
			return attachments.DownloadGrant{}, err
		}
		var priorHash []byte
		var priorSession, priorReceipt string
		var priorRevision uint64
		var expires time.Time
		var active bool
		err = tx.QueryRow(ctx, `SELECT token_hash,session_id,receipt_id,coalesce(material_revision,0),expires_at,consumed_at IS NULL AND expires_at>clock_timestamp() FROM app.attachment_download_grants WHERE account_id=$1 AND operation_id=$2 FOR UPDATE`, actor.ID, operation).Scan(&priorHash, &priorSession, &priorReceipt, &priorRevision, &expires, &active)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return attachments.DownloadGrant{}, err
		}
		if _, checkErr := s.coursework.readAt(ctx, tx, session, source.Receipt.Binding.BatchID, proof, lp, le); checkErr != nil {
			return attachments.DownloadGrant{}, checkErr
		}
		if err == nil {
			if subtle.ConstantTimeCompare(priorHash, hash[:]) != 1 || priorSession != session.ID || priorReceipt != receipt || priorRevision != revision || !active {
				return attachments.DownloadGrant{}, attachments.ErrConflict
			}
			return attachments.DownloadGrant{ReceiptID: receipt, ExpiresAt: expires}, nil
		}
		err = tx.QueryRow(ctx, `INSERT INTO app.attachment_download_grants(token_hash,operation_id,account_id,session_id,receipt_id,material_id,batch_id,material_revision,authorization_revision,issued_at,expires_at) SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,at,at+$10*interval '1 millisecond' FROM (SELECT clock_timestamp() AS at) clock RETURNING expires_at`, hash[:], operation, actor.ID, session.ID, receipt, source.Receipt.Binding.MaterialID, source.Receipt.Binding.BatchID, revision, actor.Revision, ttl.Milliseconds()).Scan(&expires)
		return attachments.DownloadGrant{ReceiptID: receipt, ExpiresAt: expires}, err
	})
}

func (s *AttachmentStore) RedeemDownload(ctx context.Context, hash [32]byte) (attachments.DownloadSource, error) {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.DownloadSource{}, attachments.ErrUnavailable
	}
	if hash == [32]byte{} {
		return attachments.DownloadSource{}, attachments.ErrNotFound
	}
	submission, err := s.isSubmissionDownload(ctx, hash)
	if err != nil {
		return attachments.DownloadSource{}, err
	}
	if submission {
		return s.redeemSubmissionDownload(ctx, hash)
	}
	proof, err := s.coursework.securityProof(ctx)
	if err != nil {
		return attachments.DownloadSource{}, err
	}
	lp, le := s.coursework.learning.learningProof(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attachments.DownloadSource, error) {
		if err := s.coursework.securityAt(ctx, tx, proof); err != nil {
			return attachments.DownloadSource{}, err
		}
		var sessionID, account, receipt, material, batch string
		var revision uint64
		err := tx.QueryRow(ctx, `SELECT session_id,account_id,receipt_id,material_id,batch_id,material_revision FROM app.attachment_download_grants WHERE token_hash=$1 AND consumed_at IS NULL AND expires_at>clock_timestamp()`, hash[:]).Scan(&sessionID, &account, &receipt, &material, &batch, &revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return attachments.DownloadSource{}, attachments.ErrNotFound
		}
		if err != nil {
			return attachments.DownloadSource{}, err
		}
		session, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", sessionID))
		if err != nil || pending || session.Account.ID != account {
			return attachments.DownloadSource{}, identity.ErrSessionStale
		}
		source, err := s.downloadAt(ctx, tx, session, receipt, revision, proof, lp, le)
		if err != nil {
			return attachments.DownloadSource{}, err
		}
		if source.Receipt.Binding.MaterialID != material || source.Receipt.Binding.BatchID != batch {
			return attachments.DownloadSource{}, attachments.ErrIntegrity
		}
		var available bool
		if err = tx.QueryRow(ctx, `SELECT consumed_at IS NULL AND expires_at>clock_timestamp() FROM app.attachment_download_grants WHERE token_hash=$1 FOR UPDATE`, hash[:]).Scan(&available); err != nil {
			return attachments.DownloadSource{}, err
		}
		if !available {
			return attachments.DownloadSource{}, attachments.ErrNotFound
		}
		if _, err = s.coursework.readAt(ctx, tx, session, batch, proof, lp, le); err != nil {
			return attachments.DownloadSource{}, err
		}
		err = tx.QueryRow(ctx, `UPDATE app.attachment_download_grants SET consumed_at=clock_timestamp() WHERE token_hash=$1 AND consumed_at IS NULL AND expires_at>clock_timestamp() RETURNING consumed_at`, hash[:]).Scan(&source.Redemption.ConsumedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return attachments.DownloadSource{}, attachments.ErrNotFound
		}
		if err != nil {
			return attachments.DownloadSource{}, err
		}
		source.Redemption.Hash = hash
		return source, nil
	})
}

func (s *AttachmentStore) RevalidateDownload(ctx context.Context, original attachments.DownloadSource) error {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.ErrUnavailable
	}
	if original.Redemption.Hash == [32]byte{} || original.Redemption.ConsumedAt.IsZero() || original.Receipt.ValidateFor(original.Receipt.Binding) != nil {
		return attachments.ErrNotFound
	}
	if original.Receipt.Binding.Purpose == attachments.Submission {
		return s.revalidateSubmissionDownload(ctx, original)
	}
	proof, err := s.coursework.securityProof(ctx)
	if err != nil {
		return err
	}
	lp, le := s.coursework.learning.learningProof(ctx)
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.coursework.securityAt(ctx, tx, proof); err != nil {
			return err
		}
		var sessionID, account, receipt, material, batch string
		var revision uint64
		err := tx.QueryRow(ctx, `SELECT session_id,account_id,receipt_id,material_id,batch_id,material_revision FROM app.attachment_download_grants WHERE token_hash=$1 AND consumed_at=$2`, original.Redemption.Hash[:], original.Redemption.ConsumedAt).Scan(&sessionID, &account, &receipt, &material, &batch, &revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return attachments.ErrNotFound
		}
		if err != nil {
			return err
		}
		if receipt != original.Receipt.ID || material != original.Receipt.Binding.MaterialID || batch != original.Receipt.Binding.BatchID {
			return attachments.ErrIntegrity
		}
		session, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", sessionID))
		if err != nil || pending || session.Account.ID != account {
			return identity.ErrSessionStale
		}
		current, err := s.downloadAt(ctx, tx, session, receipt, revision, proof, lp, le)
		if err != nil {
			return err
		}
		a, b := current.Receipt, original.Receipt
		if a.ID != b.ID || a.UploadID != b.UploadID || a.Binding != b.Binding || a.Object != b.Object || !a.ReceivedAt.Equal(b.ReceivedAt) || current.Filename != original.Filename {
			return attachments.ErrIntegrity
		}
		var retained bool
		if err := tx.QueryRow(ctx, `SELECT consumed_at=$2 FROM app.attachment_download_grants WHERE token_hash=$1 FOR SHARE`, original.Redemption.Hash[:], original.Redemption.ConsumedAt).Scan(&retained); errors.Is(err, pgx.ErrNoRows) {
			return attachments.ErrNotFound
		} else if err != nil {
			return err
		}
		if !retained {
			return attachments.ErrNotFound
		}
		// Resource/grant locks can wait beyond session or assignment expiry.
		_, err = s.coursework.readAt(ctx, tx, session, batch, proof, lp, le)
		return err
	})
}

func (s *AttachmentStore) downloadAt(ctx context.Context, tx pgx.Tx, session identity.Session, receipt string, revision uint64, proof securityHistory, lp learningProof, le error) (attachments.DownloadSource, error) {
	var source attachments.DownloadSource
	var batch string
	err := tx.QueryRow(ctx, "SELECT batch_id FROM app.attachment_receipts WHERE id=$1 AND purpose='material'", receipt).Scan(&batch)
	if errors.Is(err, pgx.ErrNoRows) {
		return source, attachments.ErrNotFound
	}
	if err != nil {
		return source, err
	}
	if _, err = s.coursework.readAt(ctx, tx, session, batch, proof, lp, le); err != nil {
		return source, err
	}
	r := &source.Receipt
	r.ID = receipt
	err = tx.QueryRow(ctx, `SELECT r.upload_id,r.owner_id,r.batch_id,r.material_id,r.purpose,r.object_key,r.object_version,r.object_etag,encode(r.sha256,'hex'),r.byte_length,r.received_at,u.filename
 FROM app.attachment_receipts r JOIN app.attachment_uploads u ON u.id=r.upload_id
 JOIN app.coursework_materials m ON m.id=r.material_id AND m.batch_id=r.batch_id
 JOIN app.coursework_material_revisions v ON v.material_id=m.id AND v.batch_id=m.batch_id AND v.revision=m.revision
 JOIN app.coursework_material_files f ON f.material_id=m.id AND f.batch_id=m.batch_id AND f.revision=m.revision AND f.receipt_id=r.id
 JOIN app.attachment_scan_heads h ON h.receipt_id=r.id
 WHERE r.id=$1 AND m.revision=$2 AND v.published AND h.state='released' AND u.state='released' FOR SHARE OF m,h,u`, receipt, revision).Scan(&r.UploadID, &r.Binding.OwnerID, &r.Binding.BatchID, &r.Binding.MaterialID, &r.Binding.Purpose, &r.Object.Key, &r.Object.Version, &r.Object.ETag, &r.Object.SHA256, &r.Object.Bytes, &r.ReceivedAt, &source.Filename)
	if errors.Is(err, pgx.ErrNoRows) {
		return source, attachments.ErrNotFound
	}
	if err != nil {
		return source, err
	}
	if err = r.ValidateFor(r.Binding); err != nil {
		return source, err
	}
	_, err = s.releasedScanAt(ctx, tx, *r)
	return source, err
}

func (s *AttachmentStore) releasedScanAt(ctx context.Context, tx pgx.Tx, r attachments.Receipt) (attachments.ScanEvidence, error) {
	var evidence attachments.ScanEvidence
	var raw []byte
	var released, finished time.Time
	if err := tx.QueryRow(ctx, `SELECT a.evidence,a.released_at,a.finished_at FROM app.attachment_scan_heads h
 JOIN app.attachment_scan_attempts a ON a.id=h.scan_id AND a.receipt_id=h.receipt_id
 WHERE h.receipt_id=$1 AND h.state='released' AND a.state='released' AND a.upload_id=$2
 AND a.sha256=decode($3,'hex') AND a.byte_length=$4 AND a.released_at<=clock_timestamp()
 FOR SHARE OF h`, r.ID, r.UploadID, r.Object.SHA256, r.Object.Bytes).Scan(&raw, &released, &finished); err != nil {
		return evidence, attachments.ErrIntegrity
	}
	if len(raw) > 64<<10 || json.Unmarshal(raw, &evidence) != nil || released.Before(finished) ||
		attachments.EvaluateScan(r.Object, evidence, s.downloadPolicy, released) != attachments.Released {
		return evidence, attachments.ErrIntegrity
	}
	return evidence, nil
}
