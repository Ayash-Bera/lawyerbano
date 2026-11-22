package db

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AttachmentStore) Uploads(ctx context.Context, session identity.Session, material, cursor string, limit int) (attachments.UploadPage, error) {
	out := attachments.UploadPage{Uploads: []attachments.Upload{}}
	if s == nil || s.pool == nil || s.coursework == nil {
		return out, attachments.ErrUnavailable
	}
	if !canonicalID(material) || (cursor != "" && !canonicalID(cursor)) || limit < 1 || limit > 100 {
		return out, attachments.ErrValidation
	}
	proof, err := s.coursework.securityProof(ctx)
	if err != nil {
		return out, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attachments.UploadPage, error) {
		if err := s.coursework.securityAt(ctx, tx, proof); err != nil {
			return out, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_materials WHERE id=$1", material).Scan(&batch); err != nil {
			return out, courseworkError(err)
		}
		if _, err := s.coursework.staffAt(ctx, tx, session, batch, authorization.UploadMaterial, proof); err != nil {
			return out, err
		}
		if _, err := readMaterial(ctx, tx, material, false); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM app.attachment_uploads WHERE owner_id=$1 AND material_id=$2 AND batch_id=$3 AND ($4='' OR id>nullif($4,'')::uuid) ORDER BY id LIMIT $5`, session.Account.ID, material, batch, cursor, limit+1)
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
		if _, err := s.coursework.staffAt(ctx, tx, session, batch, authorization.UploadMaterial, proof); err != nil {
			return attachments.UploadPage{}, err
		}
		return out, nil
	})
}

func readAttachmentStatus(ctx context.Context, tx pgx.Tx, u attachments.Upload) (attachments.Upload, error) {
	var err error
	u.Receipt, err = readAttachmentReceipt(ctx, tx, u)
	if err != nil {
		return attachments.Upload{}, err
	}
	err = tx.QueryRow(ctx, `SELECT reason FROM app.attachment_work WHERE upload_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, u.ID).Scan(&u.Reason)
	if err == pgx.ErrNoRows {
		return attachments.Upload{}, attachments.ErrUnavailable
	}
	return u, err
}
