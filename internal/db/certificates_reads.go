package db

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

type certificateRecord struct {
	View                                       certificates.Certificate
	StudentID, OrderID, OperationID, HistoryID string
	Snapshot                                   certificates.DocumentSnapshot
	RecordUntil, DocumentUntil, PublicUntil    time.Time
	Artifact                                   *certificates.Artifact
	StatusRevision                             uint64
}

func loadCertificate(ctx context.Context, tx pgx.Tx, id string) (certificateRecord, error) {
	var v certificateRecord
	var raw, hash, intent []byte
	var issueState, statusState, publicID string
	err := tx.QueryRow(ctx, `SELECT i.id,i.family_id,f.batch_id,f.student_id,f.order_id,i.operation_id,i.revision,i.serial,coalesce(i.previous_id::text,''),i.snapshot,i.snapshot_hash,i.issued_at,i.record_until,i.document_until,i.public_until,s.status,s.history_id,o.state,o.intent,h.state,i.public_id,f.revision,s.revision,coalesce(f.head_id::text,'')
 FROM app.certificate_issues i JOIN app.certificate_families f ON f.id=i.family_id
 JOIN app.certificate_status s ON s.issue_id=i.id JOIN app.certificate_status_history sh ON sh.id=s.history_id
 JOIN app.certificate_operations o ON o.id=i.operation_id JOIN app.certificate_operations h ON h.id=sh.operation_id WHERE i.id=$1`, id).Scan(&v.View.ID, &v.View.FamilyID, &v.View.BatchID, &v.StudentID, &v.OrderID, &v.OperationID, &v.View.Revision, &v.View.Serial, &v.View.PreviousID, &raw, &hash, &v.View.IssuedAt, &v.RecordUntil, &v.DocumentUntil, &v.PublicUntil, &v.View.Status, &v.HistoryID, &issueState, &intent, &statusState, &publicID, &v.View.ExpectedRevision, &v.StatusRevision, &v.View.FamilyHeadID)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, certificates.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	if !bytes.Equal(hashBytes(raw), hash) || certificateDecode(raw, &v.Snapshot) != nil || v.Snapshot.DocumentID != id || v.Snapshot.Serial != v.View.Serial || !v.Snapshot.IssuedAt.Equal(v.View.IssuedAt) {
		return v, certificates.ErrRecovery
	}
	var i certificateIntent
	var allocation certificateEvaluation
	if certificateDecode(intent, &i) != nil || certificateDecode(i.Candidate, &allocation) != nil || allocation.IssueID != id || allocation.FamilyID != v.View.FamilyID || allocation.Revision != v.View.Revision || allocation.Serial != v.View.Serial || allocation.PreviousID != v.View.PreviousID || allocation.PublicID != publicID || !allocation.Approval.RecordUntil.Equal(v.RecordUntil) || !allocation.Approval.DocumentUntil.Equal(v.DocumentUntil) || !allocation.Approval.PublicUntil.Equal(v.PublicUntil) || !bytes.Equal(certificateJSON(allocation.Snapshot), raw) {
		return v, certificates.ErrRecovery
	}
	v.View.Name = v.Snapshot.Name
	v.View.Course = v.Snapshot.Course
	v.View.Batch = v.Snapshot.Batch
	if issueState != "confirmed" || statusState != "confirmed" {
		return v, certificates.ErrRecovery
	}
	if err = certificateCurrentStatusProof(ctx, tx, v); err != nil {
		return v, err
	}
	if v.View.Status == "valid" {
		var body, bodyHash, opResult []byte
		var state string
		err = tx.QueryRow(ctx, `SELECT a.body,a.body_hash,o.state,o.result FROM app.certificate_artifacts a JOIN app.certificate_operations o ON o.id=a.operation_id WHERE a.issue_id=$1`, id).Scan(&body, &bodyHash, &state, &opResult)
		if err != nil {
			return v, certificates.ErrRecovery
		}
		var a certificates.Artifact
		var result certificateResult
		if state != "confirmed" || !bytes.Equal(hashBytes(body), bodyHash) || certificateDecode(body, &a) != nil || a.Validate() != nil || a.IssueID != id || a.OperationID != v.OperationID || a.SnapshotSHA256 != certificateHash(raw) || a.ImageID != allocation.Approval.ImageID || a.ManifestSHA256 != allocation.Approval.ManifestSHA256 || certificateDecode(opResult, &result) != nil || result.Error != "" || !bytes.Equal(result.Data, body) {
			return v, certificates.ErrRecovery
		}
		v.Artifact = &a
	}
	return v, nil
}
func (s *CertificateStore) List(ctx context.Context, session identity.Session, q certificates.Query) (certificates.Page, error) {
	if err := q.Validate(); err != nil {
		return certificates.Page{}, err
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return certificates.Page{}, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.Page, error) {
		out := certificates.Page{Items: []certificates.Certificate{}}
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return out, err
		}
		if _, err := s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT i.id FROM app.certificate_issues i JOIN app.certificate_families f ON f.id=i.family_id WHERE f.student_id=$1 AND ($2='' OR i.id>nullif($2,'')::uuid) AND i.record_until>clock_timestamp() ORDER BY i.id LIMIT $3`, session.Account.ID, q.After, q.Limit+1)
		if err != nil {
			return out, err
		}
		var ids []string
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
		if len(ids) > q.Limit {
			out.NextCursor = ids[q.Limit-1]
			ids = ids[:q.Limit]
		}
		for _, id := range ids {
			v, err := loadCertificate(ctx, tx, id)
			if err != nil {
				return out, err
			}
			v.View.Download = v.Artifact != nil && v.View.Status == "valid"
			now, err := certificateTime(ctx, tx)
			if err != nil {
				return out, err
			}
			v.View.Download = v.View.Download && now.Before(v.DocumentUntil)
			out.Items = append(out.Items, v.View)
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		_, err = s.actor(ctx, tx, session, false)
		return out, err
	})
}
func (s *CertificateStore) Get(ctx context.Context, session identity.Session, id string) (certificates.Certificate, error) {
	if !canonicalID(id) {
		return certificates.Certificate{}, certificates.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return certificates.Certificate{}, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.Certificate, error) {
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return certificates.Certificate{}, err
		}
		if _, err := s.actor(ctx, tx, session, false); err != nil {
			return certificates.Certificate{}, err
		}
		v, err := loadCertificate(ctx, tx, id)
		if err != nil {
			return v.View, err
		}
		if v.StudentID != session.Account.ID {
			return certificates.Certificate{}, certificates.ErrNotFound
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return v.View, err
		}
		if !now.Before(v.RecordUntil) {
			return certificates.Certificate{}, certificates.ErrNotFound
		}
		v.View.Download = v.Artifact != nil && v.View.Status == "valid" && now.Before(v.DocumentUntil)
		if err = s.checkProof(ctx, tx, p); err != nil {
			return certificates.Certificate{}, err
		}
		_, err = s.actor(ctx, tx, session, false)
		return v.View, err
	})
}
func validPublicID(v string) bool {
	b, e := base64.RawURLEncoding.DecodeString(v)
	return e == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == v
}
func (s *CertificateStore) Verify(ctx context.Context, publicID string) (certificates.PublicVerification, error) {
	var empty certificates.PublicVerification
	if !validPublicID(publicID) {
		return empty, certificates.ErrNotFound
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return empty, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.PublicVerification, error) {
		if err := s.lockProof(ctx, tx, p); err != nil {
			return empty, err
		}
		var id string
		if err := tx.QueryRow(ctx, "SELECT id FROM app.certificate_issues WHERE public_id=$1 AND public_until>clock_timestamp()", publicID).Scan(&id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = certificates.ErrNotFound
			}
			return empty, err
		}
		v, err := loadCertificate(ctx, tx, id)
		if err != nil {
			return empty, err
		}
		if v.View.Status != "valid" && v.View.Status != "revoked" && v.View.Status != "replaced" {
			return empty, certificates.ErrNotFound
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return empty, err
		}
		if !now.Before(v.PublicUntil) {
			return empty, certificates.ErrNotFound
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return empty, err
		}
		return certificates.PublicVerification{Name: v.View.Name, Course: v.View.Course, Batch: v.View.Batch, IssuedAt: v.View.IssuedAt, Status: v.View.Status}, nil
	})
}

func (s *CertificateStore) Review(ctx context.Context, session identity.Session, batch string, q certificates.Query) (certificates.Review, error) {
	var out certificates.Review
	if !canonicalID(batch) || q.Validate() != nil {
		return out, certificates.ErrValidation
	}
	if s.attendance == nil {
		return out, certificates.ErrUnavailable
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return out, err
	}
	classes, fence, sourceErr := s.attendance.ProofFinalization(ctx, batch)
	var check func(context.Context, pgx.Tx) error
	if sourceErr == nil {
		for n := range fence.Classes {
			fence.Classes[n].Heads = nil
		}
		check, sourceErr = s.attendance.PrepareCertificateFence(ctx, fence)
	}
	if check != nil {
		ctx = certificateFenceContext(ctx, check)
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.Review, error) {
		out = certificates.Review{BatchID: batch, Classes: classes, Blockers: []string{}, Certificates: certificates.Page{Items: []certificates.Certificate{}}}
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return out, err
		}
		if _, err := s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		account, err := currentAccount(ctx, tx, session.Account.ID)
		if err != nil {
			return out, err
		}
		var course string
		if err = tx.QueryRow(ctx, "SELECT course_id FROM app.batches WHERE id=$1 FOR SHARE", batch).Scan(&course); err != nil {
			return out, err
		}
		switch account.Role {
		case "super_admin", "admin":
		case "instructor":
			if err = discussionAssignment(ctx, tx, account.ID, course, batch); err != nil {
				return out, err
			}
		default:
			return out, identity.ErrForbidden
		}
		var pending *string
		err = tx.QueryRow(ctx, "SELECT revision,pending_operation FROM app.certificate_curricula WHERE batch_id=$1", batch).Scan(&out.Revision, &pending)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		if sourceErr != nil || check == nil {
			out.Blockers = append(out.Blockers, "attendance_unresolved")
		} else if err = check(ctx, tx); err != nil {
			return out, err
		} else {
			out.CurriculumSHA256, err = certificates.CurriculumHash(batch, classes)
			if err != nil {
				out.Blockers = append(out.Blockers, "curriculum_unresolved")
			}
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return out, err
		}
		if s.options.Approval.Validate(now) != nil {
			out.Blockers = append(out.Blockers, "approved_content_unavailable")
		}
		if pending != nil {
			out.Blockers = append(out.Blockers, "confirmation_pending")
		}
		out.CanFinalize = account.Role == "super_admin" && len(out.Blockers) == 0
		out.CanManage = account.Role == "super_admin"
		rows, err := tx.Query(ctx, "SELECT i.id FROM app.certificate_issues i JOIN app.certificate_families f ON f.id=i.family_id WHERE f.batch_id=$1 AND ($2='' OR i.id>nullif($2,'')::uuid) ORDER BY i.id LIMIT $3", batch, q.After, q.Limit+1)
		if err != nil {
			return out, err
		}
		var ids []string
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
		if len(ids) > q.Limit {
			out.Certificates.NextCursor = ids[q.Limit-1]
			ids = ids[:q.Limit]
		}
		for _, id := range ids {
			v, err := loadCertificate(ctx, tx, id)
			if err != nil {
				return out, err
			}
			out.Certificates.Items = append(out.Certificates.Items, v.View)
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		return out, s.certificateStaffAt(ctx, tx, session, batch)
	})
}

func (s *CertificateStore) Grant(ctx context.Context, session identity.Session, id string) (certificates.DownloadGrant, error) {
	var out certificates.DownloadGrant
	if !canonicalID(id) {
		return out, certificates.ErrValidation
	}
	origin, err := certificateFilesOrigin(s.options.FilesOrigin)
	if err != nil {
		return out, err
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return out, err
	}
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return out, certificates.ErrUnavailable
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.DownloadGrant, error) {
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return out, err
		}
		if _, err := s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		v, err := loadCertificate(ctx, tx, id)
		if err != nil {
			return out, err
		}
		if v.StudentID != session.Account.ID || v.View.Status != "valid" || v.Artifact == nil {
			return out, certificates.ErrNotFound
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return out, err
		}
		if !now.Before(v.DocumentUntil) {
			return out, certificates.ErrNotFound
		}
		a, err := currentAccount(ctx, tx, session.Account.ID)
		if err != nil {
			return out, err
		}
		expires := now.Add(certificates.GrantStartLifetime)
		_, err = tx.Exec(ctx, `INSERT INTO app.certificate_grants(token_hash,issue_id,student_id,session_id,authority_revision,session_generation,purpose,artifact_hash,status_history_id,expires_at,created_at,family_id) VALUES($1,$2,$3,$4,$5,$6,'certificate_pdf',$7,$8,$9,$10,$11)`, hashBytes([]byte(token)), id, a.ID, session.ID, a.Revision, session.Generation, hashBytes(certificateJSON(v.Artifact)), v.HistoryID, expires, now, v.View.FamilyID)
		if err != nil {
			return out, err
		}
		if _, err = s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		if _, err = s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		return certificates.DownloadGrant{URL: origin + "/v1/certificate-files/" + token, ExpiresAt: expires}, nil
	})
}
func (s *CertificateStore) downloadAt(ctx context.Context, tx pgx.Tx, token [32]byte, consume bool) (certificates.GrantAccess, error) {
	var out certificates.GrantAccess
	var issue, student, sessionID, purpose, statusID string
	var revision, generation uint64
	var hash []byte
	var expires time.Time
	var consumed *time.Time
	err := tx.QueryRow(ctx, "SELECT issue_id,student_id,session_id,authority_revision,session_generation,purpose,artifact_hash,status_history_id,expires_at,consumed_at FROM app.certificate_grants WHERE token_hash=$1 FOR UPDATE", token[:]).Scan(&issue, &student, &sessionID, &revision, &generation, &purpose, &hash, &statusID, &expires, &consumed)
	if err != nil {
		return out, certificates.ErrNotFound
	}

	session, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", sessionID))
	if err != nil || pending || session.Generation != generation || session.Account.ID != student {
		return out, identity.ErrSessionStale
	}
	if _, err = s.actor(ctx, tx, session, false); err != nil {
		return out, err
	}
	a, err := currentAccount(ctx, tx, student)
	if err != nil || a.Revision != revision {
		return out, identity.ErrSessionStale
	}
	v, err := loadCertificate(ctx, tx, issue)
	if err != nil {
		return out, err
	}
	now, err := certificateTime(ctx, tx)
	if err != nil {
		return out, err
	}
	if purpose != "certificate_pdf" || v.StudentID != student || v.View.Status != "valid" || v.HistoryID != statusID || v.Artifact == nil || !bytes.Equal(hashBytes(certificateJSON(v.Artifact)), hash) || !now.Before(v.DocumentUntil) || consume && (consumed != nil || !now.Before(expires)) || !consume && (consumed == nil || now.Sub(*consumed) > 45*time.Second) {
		return out, certificates.ErrNotFound
	}
	if consume {
		tag, err := tx.Exec(ctx, "UPDATE app.certificate_grants SET consumed_at=clock_timestamp() WHERE token_hash=$1 AND consumed_at IS NULL AND expires_at>clock_timestamp()", token[:])
		if err != nil {
			return out, err
		}
		if tag.RowsAffected() != 1 {
			return out, certificates.ErrNotFound
		}
	}
	if _, err = s.actor(ctx, tx, session, false); err != nil {
		return out, err
	}
	return certificates.GrantAccess{TokenHash: token, Artifact: *v.Artifact, StatusID: statusID, Filename: "certificate-" + v.View.Serial + ".pdf"}, nil
}
func (s *CertificateStore) ConsumeGrant(ctx context.Context, hash [32]byte) (certificates.GrantAccess, error) {
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return certificates.GrantAccess{}, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.GrantAccess, error) {
		var student string
		if err := tx.QueryRow(ctx, "SELECT student_id FROM app.certificate_grants WHERE token_hash=$1", hash[:]).Scan(&student); err != nil {
			return certificates.GrantAccess{}, certificates.ErrNotFound
		}
		if err := s.lockProof(ctx, tx, p, student); err != nil {
			return certificates.GrantAccess{}, err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return certificates.GrantAccess{}, err
		}
		return s.downloadAt(ctx, tx, hash, true)
	})
}
func (s *CertificateStore) CheckDownload(ctx context.Context, want certificates.GrantAccess) error {
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return err
	}
	return withCertificateTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var student string
		if err := tx.QueryRow(ctx, "SELECT student_id FROM app.certificate_grants WHERE token_hash=$1", want.TokenHash[:]).Scan(&student); err != nil {
			return certificates.ErrNotFound
		}
		if err := s.lockProof(ctx, tx, p, student); err != nil {
			return err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return err
		}
		got, err := s.downloadAt(ctx, tx, want.TokenHash, false)
		if err != nil {
			return err
		}
		if got != want {
			return certificates.ErrConflict
		}
		return nil
	})
}

var _ certificates.Repository = (*CertificateStore)(nil)
var _ certificates.DownloadRepository = (*CertificateStore)(nil)
