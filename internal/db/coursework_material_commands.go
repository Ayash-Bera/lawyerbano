package db

import (
	"context"
	"encoding/json"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
	"slices"
)

func (s *CourseworkStore) EditMaterial(ctx context.Context, session identity.Session, id, key string, input coursework.MaterialInput) (coursework.Operation, error) {
	if !materialText(input) || input.ExpectedRevision == 0 {
		return coursework.Operation{}, coursework.ErrValidation
	}
	return s.materialChange(ctx, session, id, key, "material_edit", input.ExpectedRevision, input, func(ctx context.Context, tx pgx.Tx, m coursework.Material) ([]string, error) {
		_, err := tx.Exec(ctx, `INSERT INTO app.coursework_material_revisions(material_id,batch_id,revision,title,description,published,created_by) VALUES($1,$2,$3,$4,$5,false,$6)`, m.ID, m.BatchID, m.Revision+1, input.Title, input.Description, session.Account.ID)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(m.Files))
		for _, f := range m.Files {
			ids = append(ids, f.ReceiptID)
		}
		return ids, nil
	})
}
func (s *CourseworkStore) PublishMaterial(ctx context.Context, session identity.Session, id, key string, input coursework.PublishInput) (coursework.Operation, error) {
	if input.ExpectedRevision == 0 || len(input.ReceiptIDs) == 0 || len(input.ReceiptIDs) > 20 {
		return coursework.Operation{}, coursework.ErrValidation
	}
	seen := map[string]bool{}
	for _, id := range input.ReceiptIDs {
		if !canonicalID(id) || seen[id] {
			return coursework.Operation{}, coursework.ErrValidation
		}
		seen[id] = true
	}
	return s.materialChange(ctx, session, id, key, "material_publish", input.ExpectedRevision, input, func(ctx context.Context, tx pgx.Tx, m coursework.Material) ([]string, error) {
		ids := slices.Clone(input.ReceiptIDs)
		slices.Sort(ids)
		var total int64
		for i, id := range ids {
			var size int64
			err := tx.QueryRow(ctx, `SELECT r.byte_length FROM app.attachment_receipts r JOIN app.attachment_scan_heads h ON h.receipt_id=r.id WHERE r.id=$1 AND r.material_id=$2 AND r.batch_id=$3 AND r.purpose='material' AND h.state='released' FOR SHARE OF h`, id, m.ID, m.BatchID).Scan(&size)
			if err == pgx.ErrNoRows {
				return nil, coursework.ErrHeld
			}
			if err != nil {
				return nil, err
			}
			if attachments.CheckQuota(attachments.Material, i, total, size) != nil {
				return nil, coursework.ErrValidation
			}
			total += size
		}
		_, err := tx.Exec(ctx, `INSERT INTO app.coursework_material_revisions(material_id,batch_id,revision,title,description,published,created_by) VALUES($1,$2,$3,$4,$5,true,$6)`, m.ID, m.BatchID, m.Revision+1, m.Title, m.Description, session.Account.ID)
		return ids, err
	})
}
func (s *CourseworkStore) materialChange(ctx context.Context, session identity.Session, id, key, kind string, revision uint64, input any, apply func(context.Context, pgx.Tx, coursework.Material) ([]string, error)) (coursework.Operation, error) {
	if !canonicalID(id) || !canonicalID(key) || revision == 0 || revision >= 1<<63-1 {
		return coursework.Operation{}, coursework.ErrValidation
	}
	proof, err := s.securityProof(ctx)
	if err != nil {
		return coursework.Operation{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.Operation, error) {
		if err := s.securityAt(ctx, tx, proof); err != nil {
			return coursework.Operation{}, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_materials WHERE id=$1", id).Scan(&batch); err != nil {
			return coursework.Operation{}, courseworkError(err)
		}
		if _, err := s.staffAt(ctx, tx, session, batch, authorization.UploadMaterial, proof); err != nil {
			return coursework.Operation{}, err
		}
		hash, err := courseworkHash(kind, id, input)
		if err != nil {
			return coursework.Operation{}, err
		}
		prior, found, err := courseworkReplay(ctx, tx, session, key, kind, hash)
		if err != nil || found {
			return prior, err
		}
		m, err := readMaterial(ctx, tx, id, true)
		if err != nil {
			return coursework.Operation{}, err
		}
		if m.Revision != revision {
			return coursework.Operation{}, coursework.ErrConflict
		}
		ids, err := apply(ctx, tx, m)
		if err != nil {
			return coursework.Operation{}, err
		}
		for _, receipt := range ids {
			if _, err = tx.Exec(ctx, `INSERT INTO app.coursework_material_files(material_id,batch_id,revision,receipt_id) VALUES($1,$2,$3,$4)`, id, batch, revision+1, receipt); err != nil {
				return coursework.Operation{}, err
			}
		}
		if _, err := s.staffAt(ctx, tx, session, batch, authorization.UploadMaterial, proof); err != nil {
			return coursework.Operation{}, err
		}
		changed, err := tx.Exec(ctx, "UPDATE app.coursework_materials SET revision=revision+1 WHERE id=$1 AND revision=$2", id, revision)
		if err != nil {
			return coursework.Operation{}, err
		}
		if changed.RowsAffected() != 1 {
			return coursework.Operation{}, coursework.ErrConflict
		}
		out := coursework.Operation{ID: key, Status: "confirmed", MaterialID: id, BatchID: batch, Revision: revision + 1}
		return out, courseworkRecord(ctx, tx, session, kind, hash, out)
	})
}
func (s *CourseworkStore) Operation(ctx context.Context, session identity.Session, key string) (coursework.Operation, error) {
	if !canonicalID(key) {
		return coursework.Operation{}, coursework.ErrValidation
	}
	proof, err := s.securityProof(ctx)
	if err != nil {
		return coursework.Operation{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.Operation, error) {
		if err := s.securityAt(ctx, tx, proof); err != nil {
			return coursework.Operation{}, err
		}
		var actor, batch string
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT actor_id,batch_id,result_body FROM app.coursework_operations WHERE id=$1", key).Scan(&actor, &batch, &body); err != nil {
			return coursework.Operation{}, courseworkError(err)
		}
		if actor != session.Account.ID {
			return coursework.Operation{}, coursework.ErrNotFound
		}
		if _, err := s.staffAt(ctx, tx, session, batch, authorization.UploadMaterial, proof); err != nil {
			return coursework.Operation{}, err
		}
		var result coursework.Operation
		err := json.Unmarshal(body, &result)
		return result, err
	})
}
