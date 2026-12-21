package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AttachmentStore struct {
	pool           *pgxpool.Pool
	coursework     *CourseworkStore
	downloadPolicy attachments.ScanPolicy
}

func NewAttachmentStore(pool *pgxpool.Pool, coursework *CourseworkStore, policy ...attachments.ScanPolicy) *AttachmentStore {
	s := &AttachmentStore{pool: pool, coursework: coursework}
	if len(policy) == 1 {
		s.downloadPolicy = policy[0]
		s.downloadPolicy.Formats = slices.Clone(policy[0].Formats)
	}
	return s
}
func (s *AttachmentStore) CreateUpload(ctx context.Context, session identity.Session, material, key string, input attachments.UploadInput, limits attachments.UploadLimits) (attachments.Upload, error) {
	if s == nil || s.pool == nil || s.coursework == nil {
		return attachments.Upload{}, attachments.ErrUnavailable
	}
	if !canonicalID(material) || !canonicalID(key) || input.ExpectedRevision == 0 || input.ExpectedRevision >= 1<<63-1 || !attachmentFilename(input.Filename) || attachments.CheckQuota(attachments.Material, 0, 0, input.Bytes) != nil || limits.TTL < time.Second || limits.TTL > time.Hour || limits.WorkTimeout < time.Millisecond || limits.WorkTimeout > 20*time.Second || limits.AccountBytes <= 0 || limits.BatchBytes <= 0 {
		return attachments.Upload{}, attachments.ErrValidation
	}
	proof, err := s.coursework.securityProof(ctx)
	if err != nil {
		return attachments.Upload{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attachments.Upload, error) {
		if err := s.coursework.securityAt(ctx, tx, proof); err != nil {
			return attachments.Upload{}, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_materials WHERE id=$1", material).Scan(&batch); err != nil {
			return attachments.Upload{}, courseworkError(err)
		}
		if _, err := s.coursework.staffAt(ctx, tx, session, batch, authorization.UploadMaterial, proof); err != nil {
			return attachments.Upload{}, err
		}
		keys := []string{"attachment-account:" + session.Account.ID, "attachment-batch:" + batch}
		slices.Sort(keys)
		for _, lock := range keys {
			if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,270027))", lock); err != nil {
				return attachments.Upload{}, err
			}
		}
		hash, err := courseworkHash("upload_create", material, input)
		if err != nil {
			return attachments.Upload{}, err
		}
		_, found, err := courseworkReplay(ctx, tx, session, key, "upload_create", hash)
		if err != nil {
			return attachments.Upload{}, err
		}
		if found {
			return readAttachmentUpload(ctx, tx, key, false)
		}
		m, err := readMaterial(ctx, tx, material, true)
		if err != nil {
			return attachments.Upload{}, err
		}
		if m.Revision != input.ExpectedRevision || m.Published {
			return attachments.Upload{}, coursework.ErrConflict
		}
		var count int
		var reserved, account, batchBytes int64
		if err = tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(expected_bytes),0) FROM app.attachment_uploads WHERE material_id=$1 AND state NOT IN ('expired','canceled')`, material).Scan(&count, &reserved); err != nil {
			return attachments.Upload{}, err
		}
		if err = attachments.CheckQuota(attachments.Material, count, reserved, input.Bytes); err != nil {
			return attachments.Upload{}, err
		}
		if err = tx.QueryRow(ctx, `SELECT coalesce(sum(expected_bytes),0) FROM app.attachment_uploads WHERE owner_id=$1 AND state NOT IN ('expired','canceled')`, session.Account.ID).Scan(&account); err != nil {
			return attachments.Upload{}, err
		}
		if err = tx.QueryRow(ctx, `SELECT coalesce(sum(expected_bytes),0) FROM app.attachment_uploads WHERE batch_id=$1 AND state NOT IN ('expired','canceled')`, batch).Scan(&batchBytes); err != nil {
			return attachments.Upload{}, err
		}
		if input.Bytes > limits.AccountBytes-account || input.Bytes > limits.BatchBytes-batchBytes {
			return attachments.Upload{}, attachments.ErrValidation
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,material_id,purpose,filename,expected_bytes,expires_at) VALUES($1,$2,$3,$4,$5,'material',$6,$7,clock_timestamp()+$8::bigint*interval '1 millisecond')`, key, session.Account.ID, session.ID, batch, material, input.Filename, input.Bytes, limits.TTL.Milliseconds()); err != nil {
			return attachments.Upload{}, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$1,'attachment_finalize','initiate',1,$2)`, key, limits.WorkTimeout.Milliseconds()); err != nil {
			return attachments.Upload{}, err
		}
		if _, err = tx.Exec(ctx, "SELECT app.enqueue_attachment_work($1)", key); err != nil {
			return attachments.Upload{}, fmt.Errorf("enqueue upload initiation: %w", err)
		}
		result := coursework.Operation{ID: key, Status: "pending", BatchID: batch, MaterialID: material, UploadID: key, Revision: 1}
		if err = courseworkRecord(ctx, tx, session, "upload_create", hash, result); err != nil {
			return attachments.Upload{}, err
		}
		return readAttachmentUpload(ctx, tx, key, false)
	})
}

func readAttachmentUpload(ctx context.Context, tx pgx.Tx, id string, write bool) (attachments.Upload, error) {
	var u attachments.Upload
	suffix := ""
	if write {
		suffix = " FOR UPDATE"
	}
	err := tx.QueryRow(ctx, `SELECT id,owner_id,batch_id,coalesce(material_id::text,''),coalesce(assignment_id::text,''),purpose,coalesce(assignment_revision,0),filename,expected_bytes,state,revision,expires_at,coalesce(multipart_id,'') FROM app.attachment_uploads WHERE id=$1`+suffix, id).Scan(&u.ID, &u.Binding.OwnerID, &u.Binding.BatchID, &u.Binding.MaterialID, &u.Binding.AssignmentID, &u.Binding.Purpose, &u.Binding.AssignmentRevision, &u.Filename, &u.ExpectedBytes, &u.State, &u.Revision, &u.ExpiresAt, &u.MultipartID)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, attachments.ErrNotFound
	}
	u.OperationID = u.ID
	return u, err
}

func (s *AttachmentStore) Upload(ctx context.Context, session identity.Session, id string) (attachments.Upload, error) {
	if s == nil || s.coursework == nil || s.pool == nil {
		return attachments.Upload{}, attachments.ErrUnavailable
	}
	if !canonicalID(id) {
		return attachments.Upload{}, attachments.ErrValidation
	}
	proof, err := s.uploadProof(ctx, id)
	if err != nil {
		return attachments.Upload{}, err
	}
	return withAttachmentAuthority(ctx, s.pool, &proof, false, func(ctx context.Context, tx pgx.Tx) (attachments.Upload, error) {
		if err := s.coursework.securityAt(ctx, tx, proof.security); err != nil {
			return attachments.Upload{}, err
		}
		u, err := readAttachmentUpload(ctx, tx, id, false)
		if err != nil {
			return u, err
		}
		if u.Binding.OwnerID != session.Account.ID {
			return attachments.Upload{}, attachments.ErrNotFound
		}
		if err = s.uploadAuthorityAt(ctx, tx, session, u.Binding, proof, false); err != nil {
			return attachments.Upload{}, err
		}
		u, err = readAttachmentUpload(ctx, tx, id, true)
		if err != nil {
			return attachments.Upload{}, err
		}
		var r attachments.Receipt
		r.UploadID = u.ID
		r.Binding = u.Binding
		err = tx.QueryRow(ctx, `SELECT id,object_key,object_version,object_etag,encode(sha256,'hex'),byte_length,received_at FROM app.attachment_receipts WHERE upload_id=$1`, id).Scan(&r.ID, &r.Object.Key, &r.Object.Version, &r.Object.ETag, &r.Object.SHA256, &r.Object.Bytes, &r.ReceivedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return attachments.Upload{}, err
		}
		if err == nil {
			u.Receipt = &r
		}
		err = tx.QueryRow(ctx, `SELECT reason FROM app.attachment_work WHERE upload_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, id).Scan(&u.Reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return attachments.Upload{}, attachments.ErrUnavailable
		}
		if err != nil {
			return attachments.Upload{}, err
		}
		return u, s.uploadAuthorityAt(ctx, tx, session, u.Binding, proof, false)
	})
}

func attachmentFilename(name string) bool {
	if !utf8.ValidString(name) || strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 255 || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}
