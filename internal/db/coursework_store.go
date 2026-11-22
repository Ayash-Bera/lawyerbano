package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type CourseworkStore struct {
	pool     *pgxpool.Pool
	accounts *IdentityStore
	learning *LiveStore
}

func NewCourseworkStore(pool *pgxpool.Pool, accounts *IdentityStore, purchases *PaymentStore) *CourseworkStore {
	return &CourseworkStore{pool: pool, accounts: accounts, learning: NewLiveStore(pool, accounts, purchases, nil, LiveOptions{})}
}
func (s *CourseworkStore) CreateMaterial(ctx context.Context, session identity.Session, batchID, key string, input coursework.MaterialInput) (coursework.Operation, error) {
	if !canonicalID(batchID) || !canonicalID(key) || input.ExpectedRevision != 0 || !materialText(input) {
		return coursework.Operation{}, coursework.ErrValidation
	}
	proof, err := s.securityProof(ctx)
	if err != nil {
		return coursework.Operation{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.Operation, error) {
		resource, err := s.staffAt(ctx, tx, session, batchID, authorization.UploadMaterial, proof)
		if err != nil {
			return coursework.Operation{}, err
		}
		digest, err := courseworkHash("material_create", batchID, input)
		if err != nil {
			return coursework.Operation{}, err
		}
		prior, found, err := courseworkReplay(ctx, tx, session, key, "material_create", digest)
		if err != nil || found {
			return prior, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.coursework_materials(id,course_id,batch_id,created_by,revision) VALUES($1,$2,$3,$4,1)`, key, resource.CourseID, batchID, session.Account.ID); err != nil {
			return coursework.Operation{}, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.coursework_material_revisions(material_id,batch_id,revision,title,description,published,created_by) VALUES($1,$2,1,$3,$4,false,$5)`, key, batchID, input.Title, input.Description, session.Account.ID); err != nil {
			return coursework.Operation{}, err
		}
		result := coursework.Operation{ID: key, Status: "confirmed", BatchID: batchID, MaterialID: key, Revision: 1}
		return result, courseworkRecord(ctx, tx, session, "material_create", digest, result)
	})
}

func (s *CourseworkStore) Material(ctx context.Context, session identity.Session, id string) (coursework.Material, error) {
	if !canonicalID(id) {
		return coursework.Material{}, coursework.ErrValidation
	}
	proof, err := s.securityProof(ctx)
	if err != nil {
		return coursework.Material{}, err
	}
	learning, learningErr := s.learning.learningProof(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.Material, error) {
		if err := s.securityAt(ctx, tx, proof); err != nil {
			return coursework.Material{}, err
		}
		var batchID string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_materials WHERE id=$1", id).Scan(&batchID); err != nil {
			return coursework.Material{}, courseworkError(err)
		}
		actor, err := s.accounts.currentActor(ctx, tx, session, false)
		if err != nil {
			return coursework.Material{}, err
		}
		if actor.Role == "student" {
			if learningErr != nil {
				return coursework.Material{}, learningErr
			}
			if _, err = s.learning.learningAt(ctx, tx, session, batchID, true, learning); err != nil {
				return coursework.Material{}, err
			}
		} else if _, err = s.staffAt(ctx, tx, session, batchID, authorization.ViewLearningState, proof); err != nil {
			return coursework.Material{}, err
		}
		material, err := readMaterial(ctx, tx, id, false)
		if err == nil && actor.Role == "student" && !material.Published {
			return coursework.Material{}, identity.ErrForbidden
		}
		return material, err
	})
}

func (s *CourseworkStore) securityProof(ctx context.Context) (securityHistory, error) {
	if s == nil || s.pool == nil || s.accounts == nil || s.learning == nil {
		return securityHistory{}, coursework.ErrUnavailable
	}
	return s.learning.securityProof(ctx)
}
func (s *CourseworkStore) CheckHistory(ctx context.Context) error {
	proof, err := s.securityProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error { return s.securityAt(ctx, tx, proof) })
}
func (s *CourseworkStore) securityAt(ctx context.Context, tx pgx.Tx, proof securityHistory) error {
	if err := s.accounts.lockGuard(ctx, tx); err != nil {
		return err
	}
	var epoch int64
	if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
		return err
	}
	var held bool
	if err := tx.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil {
		return err
	}
	if held || epoch != proof.Epoch {
		return identity.ErrRecoveryUnavailable
	}
	return exportSecurityCurrent(ctx, tx, proof)
}
func readMaterial(ctx context.Context, tx pgx.Tx, id string, write bool) (coursework.Material, error) {
	suffix := " FOR SHARE OF m"
	if write {
		suffix = " FOR UPDATE OF m"
	}
	var m coursework.Material
	err := tx.QueryRow(ctx, `SELECT m.id,m.course_id,m.batch_id,m.revision,r.title,r.description,r.published,m.created_at
 FROM app.coursework_materials m JOIN app.coursework_material_revisions r ON r.material_id=m.id AND r.batch_id=m.batch_id AND r.revision=m.revision WHERE m.id=$1 AND NOT r.removed`+suffix, id).Scan(&m.ID, &m.CourseID, &m.BatchID, &m.Revision, &m.Title, &m.Description, &m.Published, &m.CreatedAt)
	if err != nil {
		return m, courseworkError(err)
	}
	m.Files = []coursework.MaterialFile{}
	rows, err := tx.Query(ctx, `SELECT r.id,u.filename,r.byte_length,encode(r.sha256,'hex'),coalesce(h.state,'quarantined') FROM app.coursework_material_files f JOIN app.attachment_receipts r ON r.id=f.receipt_id JOIN app.attachment_uploads u ON u.id=r.upload_id LEFT JOIN app.attachment_scan_heads h ON h.receipt_id=r.id WHERE f.material_id=$1 AND f.revision=$2 ORDER BY r.id LIMIT 21`, id, m.Revision)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var f coursework.MaterialFile
		if err = rows.Scan(&f.ReceiptID, &f.Filename, &f.Bytes, &f.SHA256, &f.State); err != nil {
			return m, err
		}
		m.Files = append(m.Files, f)
	}
	if len(m.Files) > 20 {
		return m, coursework.ErrUnavailable
	}
	return m, rows.Err()
}
func materialText(v coursework.MaterialInput) bool {
	return utf8.ValidString(v.Title) && utf8.ValidString(v.Description) && strings.TrimSpace(v.Title) != "" && utf8.RuneCountInString(v.Title) <= 200 && utf8.RuneCountInString(v.Description) <= 20000 && !strings.ContainsRune(v.Title+v.Description, 0)
}
func courseworkError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return coursework.ErrNotFound
	}
	return err
}
func courseworkHash(kind, target string, body any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode coursework request: %w", err)
	}
	digest := sha256.Sum256(append([]byte(kind+"|"+target+"|"), b...))
	return digest[:], nil
}
func courseworkReplay(ctx context.Context, tx pgx.Tx, session identity.Session, key, kind string, digest []byte) (coursework.Operation, bool, error) {
	var out coursework.Operation
	var actor, storedKind string
	var storedHash, body []byte
	err := tx.QueryRow(ctx, "SELECT actor_id,kind,request_hash,result_body FROM app.coursework_operations WHERE id=$1", key).Scan(&actor, &storedKind, &storedHash, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if actor != session.Account.ID || storedKind != kind || !bytes.Equal(storedHash, digest) {
		return out, true, coursework.ErrConflict
	}
	if err = json.Unmarshal(body, &out); err != nil {
		return out, true, fmt.Errorf("decode coursework operation: %w", err)
	}
	return out, true, nil
}
func courseworkRecord(ctx context.Context, tx pgx.Tx, session identity.Session, kind string, digest []byte, result coursework.Operation) error {
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.coursework_operations(id,actor_id,session_id,kind,batch_id,material_id,request_hash,result_body) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, result.ID, session.Account.ID, session.ID, kind, result.BatchID, result.MaterialID, digest, string(body))
	return err
}
