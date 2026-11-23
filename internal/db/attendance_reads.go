package db

import (
	"context"
	"errors"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

func (s *AttendanceStore) readStart(ctx context.Context, tx pgx.Tx, session identity.Session, p liveViewProof) error {
	if err := s.accounts.lockGuard(ctx, tx); err != nil {
		return err
	}
	if _, ok := ctx.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan); !ok {
		ctx = withLiveAuthorityAnchors(ctx, session.Account.ID)
	}
	if err := liveAuthorityAnchors(ctx, tx); err != nil {
		return err
	}
	return s.check(ctx, tx, p)
}

func (s *AttendanceStore) reader(ctx context.Context, tx pgx.Tx, session identity.Session, c scheduling.Class, staff bool) (models.Account, error) {
	a, _, err := s.access.browserActor(ctx, tx, session)
	if err != nil {
		return a, err
	}
	if !staff {
		if a.Role != "student" {
			return a, identity.ErrForbidden
		}
		enrollments, err := s.historicalEnrollmentsAt(ctx, tx, c.BatchID, a.ID)
		if err != nil {
			return a, err
		}
		if len(enrollments) != 1 {
			return a, identity.ErrForbidden
		}
		return a, nil
	}
	switch a.Role {
	case "super_admin", "admin":
		return a, nil
	case "instructor":
		if c.SubstituteID != nil && *c.SubstituteID == a.ID {
			return a, nil
		}
		return a, discussionAssignment(ctx, tx, a.ID, c.CourseID, c.BatchID)
	default:
		return a, identity.ErrForbidden
	}
}

func (s *AttendanceStore) rowAt(ctx context.Context, tx pgx.Tx, c scheduling.Class, root string, e attendance.EnrollmentRef, actor models.Account) (attendance.Row, error) {
	r := attendance.Row{BatchID: c.BatchID, ClassID: c.ID, LogicalClassID: root, EnrollmentID: e.EnrollmentID, StudentID: e.StudentID, Title: c.Title,
		Status: attendance.PendingReview, PendingReview: true, Reasons: []string{"evidence_not_yet_reconciled"}}
	if actor.Role != "student" {
		if err := tx.QueryRow(ctx, "SELECT name FROM app.accounts WHERE id=$1", e.StudentID).Scan(&r.StudentName); err != nil {
			return r, err
		}
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT evaluation_id,revision,review_revision,pending_review FROM app.attendance_heads WHERE logical_class_id=$1 AND enrollment_id=$2`, root, e.EnrollmentID).Scan(&id, &r.Revision, &r.ReviewRevision, &r.PendingReview)
	if errors.Is(err, pgx.ErrNoRows) {
		var disposition, manifest, operation string
		err = tx.QueryRow(ctx, "SELECT disposition,manifest_id,operation_id FROM app.attendance_class_heads WHERE logical_class_id=$1 AND class_id=$2", root, c.ID).Scan(&disposition, &manifest, &operation)
		if errors.Is(err, pgx.ErrNoRows) {
			return r, nil
		}
		if err != nil {
			return r, err
		}
		if disposition == "canceled" {
			source, digest, err := s.manifestAt(ctx, tx, manifest)
			if err != nil {
				return r, err
			}
			p, _, err := s.publicationAt(ctx, tx, operation)
			if err != nil {
				return r, err
			}
			if source.Class.Cancellation == nil || p.ManifestID != manifest || source.Class.Disposition != attendance.DispositionCanceled {
				return r, live.ErrRecovery
			}
			r.Status, r.Final, r.PendingReview, r.EvidenceAvailable, r.SourceManifestSHA256 = attendance.Excluded, true, false, true, digest
			r.Reasons = []string{"class_canceled"}
		}
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err = s.checkAttendanceHeadAt(ctx, tx, root, e.EnrollmentID, id, r.Revision, r.ReviewRevision, r.PendingReview); err != nil {
		return r, err
	}
	ref, body, err := s.evaluationAt(ctx, tx, id)
	if err != nil {
		return r, err
	}
	if ref.Revision != r.Revision || ref.EnrollmentID != e.EnrollmentID || ref.StudentID != e.StudentID || ref.BatchID != c.BatchID || ref.LogicalClassID != root {
		return r, live.ErrRecovery
	}
	r.EvaluationID = &id
	r.Status, r.Final, r.AttendedMS, r.TeachingMS, r.RequiredMS = ref.Status, body.Evaluation.Final, ref.AttendedMS, ref.TeachingMS, ref.RequiredMS
	r.SourceManifestSHA256, r.Reasons, r.EvidenceAvailable = ref.SourceManifestSHA256, append([]string{}, body.Evaluation.Reasons...), true
	if r.PendingReview {
		r.Status, r.Final = attendance.PendingReview, false
		r.Reasons = append(r.Reasons, "review_pending")
	}
	r.AllowedActions = attendance.Actions{RequestReview: actor.Role == "student", Correct: actor.Role == "super_admin"}
	return r, nil
}

func (s *AttendanceStore) GetOwnClass(ctx context.Context, session identity.Session, id string) (attendance.Row, error) {
	if !canonicalID(id) || !canonicalID(session.Account.ID) {
		return attendance.Row{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.Row{}, err
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.Row, error) {
		if err := s.readStart(ctx, tx, session, p); err != nil {
			return attendance.Row{}, err
		}
		c, root, _, err := s.classChainAt(ctx, tx, id)
		if err != nil {
			return attendance.Row{}, err
		}
		a, err := s.reader(ctx, tx, session, c.Class, false)
		if err != nil {
			return attendance.Row{}, err
		}
		es, err := s.historicalEnrollmentsAt(ctx, tx, c.Class.BatchID, a.ID)
		if err != nil {
			return attendance.Row{}, err
		}
		r, err := s.rowAt(ctx, tx, c.Class, root, es[0], a)
		if err != nil {
			return r, err
		}
		_, err = s.reader(ctx, tx, session, c.Class, false)
		return r, err
	})
	return r, attendanceError(err)
}

func (s *AttendanceStore) GetOwnBatch(ctx context.Context, session identity.Session, batch string, q attendance.Query) (attendance.Page, error) {
	if !canonicalID(batch) || !canonicalID(session.Account.ID) || q.Validate() != nil {
		return attendance.Page{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.Page{}, err
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.Page, error) {
		out := attendance.Page{Items: []attendance.Row{}}
		if err := s.readStart(ctx, tx, session, p); err != nil {
			return out, err
		}
		course, err := scheduleCatalogue(ctx, tx, batch)
		if err != nil {
			return out, err
		}
		c := scheduling.Class{BatchID: batch, CourseID: course}
		a, err := s.reader(ctx, tx, session, c, false)
		if err != nil {
			return out, err
		}
		es, err := s.historicalEnrollmentsAt(ctx, tx, batch, a.ID)
		if err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM app.classes WHERE batch_id=$1 AND replacement_id IS NULL AND ($2='' OR id>NULLIF($2,'')::uuid) ORDER BY id LIMIT $3`, batch, q.After, q.Limit+1)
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
		if len(ids) > q.Limit {
			next := ids[q.Limit-1]
			out.NextCursor = &next
			ids = ids[:q.Limit]
		}
		for _, id := range ids {
			current, root, _, err := s.classChainAt(ctx, tx, id)
			if err != nil {
				return out, err
			}
			r, err := s.rowAt(ctx, tx, current.Class, root, es[0], a)
			if err != nil {
				return out, err
			}
			out.Items = append(out.Items, r)
		}
		_, err = s.reader(ctx, tx, session, c, false)
		return out, err
	})
	return out, attendanceError(err)
}

func (s *AttendanceStore) GetStaffClass(ctx context.Context, session identity.Session, id string, q attendance.Query) (attendance.Page, error) {
	if !canonicalID(id) || !canonicalID(session.Account.ID) || q.Validate() != nil {
		return attendance.Page{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.Page{}, err
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.Page, error) {
		out := attendance.Page{Items: []attendance.Row{}}
		if err := s.readStart(ctx, tx, session, p); err != nil {
			return out, err
		}
		c, root, _, err := s.classChainAt(ctx, tx, id)
		if err != nil {
			return out, err
		}
		a, err := s.reader(ctx, tx, session, c.Class, true)
		if err != nil {
			return out, err
		}
		es, err := s.historicalEnrollmentsAt(ctx, tx, c.Class.BatchID, "")
		if err != nil {
			return out, err
		}
		for _, e := range es {
			if e.EnrollmentID <= q.After {
				continue
			}
			if len(out.Items) == q.Limit {
				next := out.Items[len(out.Items)-1].EnrollmentID
				out.NextCursor = &next
				break
			}
			r, err := s.rowAt(ctx, tx, c.Class, root, e, a)
			if err != nil {
				return out, err
			}
			out.Items = append(out.Items, r)
		}
		_, err = s.reader(ctx, tx, session, c.Class, true)
		return out, err
	})
	return out, attendanceError(err)
}

func (s *AttendanceStore) GetHistory(ctx context.Context, session identity.Session, id, enrollment string, q attendance.Query) (attendance.HistoryPage, error) {
	if !canonicalID(id) || !canonicalID(enrollment) || !canonicalID(session.Account.ID) || q.Validate() != nil {
		return attendance.HistoryPage{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.HistoryPage{}, err
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.HistoryPage, error) {
		out := attendance.HistoryPage{Items: []attendance.HistoryEntry{}}
		if err := s.readStart(ctx, tx, session, p); err != nil {
			return out, err
		}
		c, root, _, err := s.classChainAt(ctx, tx, id)
		if err != nil {
			return out, err
		}
		if _, err = s.reader(ctx, tx, session, c.Class, true); err != nil {
			return out, err
		}
		es, err := s.historicalEnrollmentsAt(ctx, tx, c.Class.BatchID, "")
		if err != nil {
			return out, err
		}
		found := false
		for _, e := range es {
			if e.EnrollmentID == enrollment {
				found = true
			}
		}
		if !found {
			return out, identity.ErrForbidden
		}
		rows, err := tx.Query(ctx, `SELECT id,'evaluation' FROM app.attendance_evaluations WHERE logical_class_id=$1 AND enrollment_id=$2
 UNION ALL SELECT id,'review' FROM app.attendance_reviews WHERE logical_class_id=$1 AND enrollment_id=$2 LIMIT 501`, root, enrollment)
		if err != nil {
			return out, err
		}
		type historyID struct{ id, original, kind string }
		ids := []historyID{}
		for rows.Next() {
			var value historyID
			if err = rows.Scan(&value.original, &value.kind); err != nil {
				rows.Close()
				return out, err
			}
			value.id = scheduleKey("attendance-history", value.original, value.kind)
			ids = append(ids, value)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(ids) > 500 {
			return out, attendance.ErrUnavailable
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i].id < ids[j].id })
		for i := 1; i < len(ids); i++ {
			if ids[i-1].id == ids[i].id {
				return out, live.ErrRecovery
			}
		}
		first := sort.Search(len(ids), func(i int) bool { return ids[i].id > q.After })
		ids = ids[first:]
		if len(ids) > q.Limit {
			next := ids[q.Limit-1].id
			out.NextCursor = &next
			ids = ids[:q.Limit]
		}
		for _, value := range ids {
			if value.kind == "review" {
				entry, err := s.reviewAt(ctx, tx, value.original)
				if err != nil {
					return out, err
				}
				entry.ID = value.id
				out.Items = append(out.Items, entry)
				continue
			}
			ref, _, err := s.evaluationAt(ctx, tx, value.original)
			if err != nil {
				return out, err
			}
			out.Items = append(out.Items, attendance.HistoryEntry{ID: value.id, EvaluationID: value.original, Revision: ref.Revision, Kind: "evaluation"})
		}
		_, err = s.reader(ctx, tx, session, c.Class, true)
		return out, err
	})
	return out, attendanceError(err)
}
