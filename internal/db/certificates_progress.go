package db

import (
	"bytes"
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *CertificateStore) Progress(ctx context.Context, session identity.Session, batch string, q certificates.Query) (certificates.ProgressPage, error) {
	var out certificates.ProgressPage
	if err := q.Validate(); err != nil {
		return out, err
	}
	if batch != "" && !canonicalID(batch) {
		return out, certificates.ErrValidation
	}
	if s.payments == nil {
		return out, certificates.ErrUnavailable
	}
	finance, err := s.payments.verifiedHistory(ctx)
	if err != nil {
		return out, err
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return out, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.ProgressPage, error) {
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return out, err
		}
		if _, err := s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		if err := learningFinanceCurrent(ctx, tx, finance); err != nil {
			return out, err
		}
		student := session.Account.ID
		if batch != "" {
			if err = s.certificateStaffAt(ctx, tx, session, batch); err != nil {
				return out, err
			}
			student = ""
		}
		out, err = certificateProgressAt(ctx, tx, student, batch, q)
		if err != nil {
			return out, err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		if batch != "" {
			return out, s.certificateStaffAt(ctx, tx, session, batch)
		}
		_, err = s.actor(ctx, tx, session, false)
		return out, err
	})
}
func certificateProgressAt(ctx context.Context, tx pgx.Tx, student, batch string, q certificates.Query) (certificates.ProgressPage, error) {
	out := certificates.ProgressPage{Items: []certificates.Progress{}}
	rows, err := tx.Query(ctx, `SELECT e.order_id,e.batch_id,c.title,b.title FROM app.purchase_enrollments e JOIN app.batches b ON b.id=e.batch_id JOIN app.courses c ON c.id=b.course_id WHERE ($1='' OR e.student_id=nullif($1,'')::uuid) AND ($2='' OR e.batch_id=nullif($2,'')::uuid) AND ($3='' OR e.order_id>nullif($3,'')::uuid) ORDER BY e.order_id LIMIT $4`, student, batch, q.After, q.Limit+1)
	if err != nil {
		return out, err
	}
	var items []certificates.Progress
	for rows.Next() {
		var v certificates.Progress
		if err = rows.Scan(&v.EnrollmentID, &v.BatchID, &v.Course, &v.Batch); err != nil {
			rows.Close()
			return out, err
		}
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if len(items) > q.Limit {
		out.NextCursor = items[q.Limit-1].EnrollmentID
		items = items[:q.Limit]
	}
	for _, v := range items {
		origin, err := certificatePurchaseAt(ctx, tx, v.EnrollmentID, v.BatchID)
		if err != nil {
			return out, err
		}
		if student != "" && origin.StudentID != student {
			return out, certificates.ErrRecovery
		}
		v.Status = "pending"
		v.Reason = "batch_not_finalized"
		var head *string
		if err = tx.QueryRow(ctx, "SELECT head_id FROM app.certificate_curricula WHERE batch_id=$1", v.BatchID).Scan(&head); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		if head == nil {
			out.Items = append(out.Items, v)
			continue
		}
		v.Reason = "attendance_review_pending"
		var taskID string
		err = tx.QueryRow(ctx, `SELECT t.id FROM app.certificate_tasks t WHERE t.batch_id=$1 AND t.kind='certificate_evaluate' AND convert_from(t.body,'UTF8')::jsonb->>'enrollment_id'=$2 AND convert_from(t.body,'UTF8')::jsonb->>'finalization_id'=$3 ORDER BY t.created_at DESC,t.id DESC LIMIT 1`, v.BatchID, v.EnrollmentID, *head).Scan(&taskID)
		if errors.Is(err, pgx.ErrNoRows) {
			out.Items = append(out.Items, v)
			continue
		}
		if err != nil {
			return out, err
		}
		task, err := loadCertificateTask(ctx, tx, taskID)
		if err != nil {
			return out, err
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return out, err
		}
		if task.State == "exhausted" || task.State != "complete" && !now.Before(task.AdmissionUntil) {
			v.Status = "reconciliation_required"
			v.Reason = "work_exhausted"
			out.Items = append(out.Items, v)
			continue
		}
		var body, hash, intent []byte
		var state string
		err = tx.QueryRow(ctx, `SELECT a.body,a.body_hash,o.intent,o.state FROM app.certificate_acceptances a JOIN app.certificate_operations o ON o.id=a.id WHERE o.task_id=$1 ORDER BY o.created_at DESC,o.id DESC LIMIT 1`, taskID).Scan(&body, &hash, &intent, &state)
		if errors.Is(err, pgx.ErrNoRows) {
			out.Items = append(out.Items, v)
			continue
		}
		if err != nil {
			return out, err
		}
		var a certificates.Acceptance
		var in certificateIntent
		var allocation certificateEvaluation
		if state != "confirmed" || !bytes.Equal(hashBytes(body), hash) || certificateDecode(body, &a) != nil || certificateDecode(intent, &in) != nil || certificateDecode(in.Candidate, &allocation) != nil || allocation.Acceptance == nil || !bytes.Equal(certificateJSON(allocation.Acceptance), body) || a.Enrollment != origin || a.FinalizationID != *head {
			return out, certificates.ErrRecovery
		}
		v.Status = string(a.Outcome.Status)
		v.Reason = a.Outcome.Reason
		for _, child := range allocation.Tasks {
			if child.Kind != "certificate_render" {
				continue
			}
			work, err := loadCertificateTask(ctx, tx, child.ID)
			if err != nil {
				return out, err
			}
			if work.State == "exhausted" || work.State != "complete" && !now.Before(work.AdmissionUntil) {
				v.Status = "reconciliation_required"
				v.Reason = "work_exhausted"
			}
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}
func (s *CertificateStore) History(ctx context.Context, session identity.Session, batch, family string, q certificates.Query) (certificates.HistoryPage, error) {
	out := certificates.HistoryPage{Items: []certificates.HistoryEntry{}}
	if !canonicalID(batch) || !canonicalID(family) || q.Validate() != nil {
		return out, certificates.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return out, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.HistoryPage, error) {
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return out, err
		}
		if _, err := s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		if err = s.certificateStaffAt(ctx, tx, session, batch); err != nil {
			return out, err
		}
		var found bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.certificate_families WHERE id=$1 AND batch_id=$2)", family, batch).Scan(&found); err != nil {
			return out, err
		}
		if !found {
			return out, certificates.ErrNotFound
		}
		rows, err := tx.Query(ctx, `SELECT h.id,h.issue_id,h.operation_id,h.status,h.reason,h.source_ref,h.created_at FROM app.certificate_status_history h JOIN app.certificate_issues i ON i.id=h.issue_id WHERE i.family_id=$1 AND i.record_until>clock_timestamp() AND ($2='' OR h.id>nullif($2,'')::uuid) ORDER BY h.id LIMIT $3`, family, q.After, q.Limit+1)
		if err != nil {
			return out, err
		}
		var entries []certificates.HistoryEntry
		for rows.Next() {
			var h certificates.HistoryEntry
			if err = rows.Scan(&h.ID, &h.IssueID, &h.OperationID, &h.Status, &h.Reason, &h.SourceRef, &h.CreatedAt); err != nil {
				rows.Close()
				return out, err
			}
			entries = append(entries, h)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(entries) > q.Limit {
			out.NextCursor = entries[q.Limit-1].ID
			entries = entries[:q.Limit]
		}
		for _, h := range entries {
			v := certificateRecord{HistoryID: h.ID, View: certificates.Certificate{ID: h.IssueID, FamilyID: family, Status: h.Status}}
			if err = certificateStatusProof(ctx, tx, v); err != nil {
				return out, err
			}
			out.Items = append(out.Items, h)
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		return out, s.certificateStaffAt(ctx, tx, session, batch)
	})
}

func (s *CertificateStore) certificateStaffAt(ctx context.Context, tx pgx.Tx, session identity.Session, batch string) error {
	if _, err := s.actor(ctx, tx, session, false); err != nil {
		return err
	}
	a, err := currentAccount(ctx, tx, session.Account.ID)
	if err != nil {
		return err
	}
	switch a.Role {
	case "super_admin", "admin":
		return certificateStaffClockAt(ctx, tx, session, []string{batch})
	case "instructor":
		var course string
		if err = tx.QueryRow(ctx, "SELECT course_id FROM app.batches WHERE id=$1", batch).Scan(&course); err != nil {
			return err
		}
		if err = discussionAssignment(ctx, tx, a.ID, course, batch); err != nil {
			return err
		}
		return certificateStaffClockAt(ctx, tx, session, []string{batch})
	default:
		return identity.ErrForbidden
	}
}

func certificateStaffClockAt(ctx context.Context, tx pgx.Tx, session identity.Session, batches []string) error {
	var current bool
	err := tx.QueryRow(ctx, `WITH clock AS MATERIALIZED (SELECT clock_timestamp() AS now)
 SELECT NOT s.revoked AND s.rotation_id IS NULL AND s.security_pending IS NULL
 AND s.access_expires_at>clock.now AND s.absolute_expires_at>clock.now AND s.idle_expires_at>clock.now
 AND x.checked_at<=clock.now AND x.checked_at>clock.now-interval '5 minutes'
 AND NOT u.blocked AND u.security_pending IS NULL AND u.role IN('super_admin','admin','instructor')
 AND (u.role<>'instructor' OR NOT EXISTS (SELECT 1 FROM unnest($4::uuid[]) AS selected(batch_id) WHERE NOT EXISTS (
 SELECT 1 FROM app.instructor_assignments i JOIN app.accounts g ON g.id=i.grantor_id
 WHERE i.account_id=u.id AND i.batch_id=selected.batch_id AND i.revoked_at IS NULL
 AND i.starts_at<=clock.now AND (i.expires_at IS NULL OR i.expires_at>clock.now)
 AND g.role='super_admin' AND NOT g.blocked AND g.security_pending IS NULL)))
 FROM app.identity_sessions s JOIN app.accounts u ON u.id=s.account_id
 JOIN app.identity_security x ON x.issuer=u.provider_issuer AND x.subject=u.provider_subject CROSS JOIN clock
 WHERE s.id=$1 AND s.account_id=$2 AND s.generation=$3`, session.ID, session.Account.ID, session.Generation, batches).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return identity.ErrForbidden
	}
	return nil
}
