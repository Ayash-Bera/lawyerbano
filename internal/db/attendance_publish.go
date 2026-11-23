package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type attendanceHeadState struct {
	EnrollmentID, EvaluationID string
	Revision, ReviewRevision   uint64
	Pending                    bool
}
type attendancePublicationCandidate struct {
	Source               attendance.SourceManifestV1
	Publication          attendancePublication
	Evaluations          []attendanceEvaluationBody
	Heads                []attendanceHeadState
	Disposition          string
	ResolvedEnrollmentID string
}

func attendanceHeadsAt(ctx context.Context, tx pgx.Tx, logical string) ([]attendanceHeadState, error) {
	rows, err := tx.Query(ctx, "SELECT enrollment_id,evaluation_id,revision,review_revision,pending_review FROM app.attendance_heads WHERE logical_class_id=$1 ORDER BY enrollment_id", logical)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []attendanceHeadState{}
	for rows.Next() {
		var h attendanceHeadState
		if err = rows.Scan(&h.EnrollmentID, &h.EvaluationID, &h.Revision, &h.ReviewRevision, &h.Pending); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *AttendanceStore) publicationCandidateAt(ctx context.Context, tx pgx.Tx, source attendance.SourceManifestV1, pages []live.AttendanceReportPage) (attendancePublicationCandidate, error) {
	out := attendancePublicationCandidate{Source: source, Evaluations: []attendanceEvaluationBody{}, Disposition: "pending_review"}
	digest, err := attendance.ManifestDigest(source)
	if err != nil {
		return out, err
	}
	out.Heads, err = attendanceHeadsAt(ctx, tx, source.Class.LogicalClassID)
	if err != nil {
		return out, err
	}
	p := attendancePublication{ClassID: source.Class.ClassID, LogicalClassID: source.Class.LogicalClassID, BatchID: source.Class.BatchID, ManifestID: scheduleKey("attendance-manifest", source.Class.ClassID, digest), ManifestSHA256: digest, ExpectedHeadsSHA256: live.AttendanceDigest(scheduleJSON(out.Heads))}
	if err = tx.QueryRow(ctx, "SELECT coalesce(max(revision),0)+1 FROM app.attendance_publications WHERE logical_class_id=$1", p.LogicalClassID).Scan(&p.Revision); err != nil {
		return out, err
	}
	if p.Revision > 1<<53-1 {
		return out, live.ErrConflict
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	values := attendance.ReconcileSource(source, pages, now)
	if source.Class.Disposition == attendance.DispositionCanceled && source.Class.Cancellation != nil {
		out.Disposition = "canceled"
		values = nil
	} else if len(values) > 0 {
		out.Disposition = "held"
		for _, v := range values {
			if !v.Final {
				out.Disposition = "pending_review"
			}
		}
	}
	for _, v := range values {
		var enrollment attendance.EnrollmentRef
		for _, e := range source.Enrollments {
			if e.EnrollmentID == v.EnrollmentID {
				enrollment = e
			}
		}
		body := attendanceEvaluationBody{Revision: 1, ManifestID: p.ManifestID, Class: source.Class, Enrollment: enrollment, SourceManifestSHA256: digest, Evaluation: v}
		for _, h := range out.Heads {
			if h.EnrollmentID != v.EnrollmentID {
				continue
			}
			if h.Revision >= 1<<53-1 {
				return out, live.ErrConflict
			}
			old, previous, err := s.evaluationAt(ctx, tx, h.EvaluationID)
			if err != nil {
				return out, err
			}
			body.ParentID, body.Revision, body.ReviewRevision, body.CorrectionRevision = h.EvaluationID, h.Revision+1, h.ReviewRevision, old.CorrectionRevision
			if previous.Evaluation.Final && !bytes.Equal(scheduleJSON(previous.Evaluation), scheduleJSON(v)) {
				body.ReviewHold = true
				body.Evaluation = attendanceHeldSuccessor(v)
			}
		}
		body.ID = scheduleKey("attendance-evaluation", p.ManifestID, struct {
			Enrollment                   string
			Revision, Review, Correction uint64
		}{enrollment.EnrollmentID, body.Revision, body.ReviewRevision, body.CorrectionRevision})
		out.Evaluations = append(out.Evaluations, body)
	}
	sort.Slice(out.Evaluations, func(i, j int) bool { return out.Evaluations[i].ID < out.Evaluations[j].ID })
	p.Disposition = out.Disposition
	out.Publication = p
	attendancePublicationRoots(&out)
	return out, nil
}

func attendanceHeldSuccessor(v attendance.Evaluation) attendance.Evaluation {
	v.Final = false
	v.Result = attendance.Result{Status: attendance.PendingReview, Reason: "late_evidence_review"}
	v.RequiredMS = 0
	v.Reasons = append(append([]string{}, v.Reasons...), "late_evidence_review")
	return v
}

func (s *AttendanceStore) publishAt(ctx context.Context, tx pgx.Tx, operation string, candidate attendancePublicationCandidate) error {
	p := candidate.Publication
	c := candidate.Source.Class
	head, err := attendanceHeadsAt(ctx, tx, c.LogicalClassID)
	if err != nil {
		return err
	}
	if live.AttendanceDigest(scheduleJSON(head)) != p.ExpectedHeadsSHA256 {
		return live.ErrConflict
	}
	var next uint64
	if err = tx.QueryRow(ctx, "SELECT coalesce(max(revision),0)+1 FROM app.attendance_publications WHERE logical_class_id=$1", c.LogicalClassID).Scan(&next); err != nil {
		return err
	}
	if next != p.Revision || p.Disposition != candidate.Disposition {
		return live.ErrConflict
	}
	raw := scheduleJSON(candidate.Source)
	_, err = tx.Exec(ctx, `INSERT INTO app.attendance_manifests(id,batch_id,class_id,logical_class_id,class_revision,scan_id,operation_id,body,body_sha256)
 VALUES($1,$2,$3,$4,$5,NULLIF($6,'')::uuid,$7,$8,$9) ON CONFLICT(id) DO NOTHING`, p.ManifestID, c.BatchID, c.ClassID, c.LogicalClassID, c.ClassRevision, candidate.Source.Scan.ID, operation, raw, p.ManifestSHA256)
	if err != nil {
		return err
	}
	var stored []byte
	if err = tx.QueryRow(ctx, "SELECT body FROM app.attendance_manifests WHERE id=$1", p.ManifestID).Scan(&stored); err != nil {
		return err
	}
	if !bytes.Equal(stored, raw) {
		return live.ErrRecovery
	}
	raw = scheduleJSON(p)
	if _, err = tx.Exec(ctx, "INSERT INTO app.attendance_publications(operation_id,manifest_id,evaluation_count,evaluation_root,body,body_sha256,logical_class_id,revision) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", operation, p.ManifestID, p.EvaluationCount, p.EvaluationRoot, raw, live.AttendanceDigest(raw), p.LogicalClassID, p.Revision); err != nil {
		return err
	}
	for _, body := range candidate.Evaluations {
		v := body.Evaluation
		raw = scheduleJSON(body)
		if _, err = tx.Exec(ctx, `INSERT INTO app.attendance_evaluations(id,batch_id,class_id,logical_class_id,class_revision,enrollment_id,student_id,manifest_id,operation_id,revision,parent_id,status,final,attended_ms,teaching_ms,required_ms,review_revision,correction_revision,body,body_sha256)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NULLIF($11,'')::uuid,$12,$13,$14,$15,$16,$17,$18,$19,$20)`, body.ID, c.BatchID, c.ClassID, c.LogicalClassID, c.ClassRevision, body.Enrollment.EnrollmentID, body.Enrollment.StudentID, p.ManifestID, operation, body.Revision, body.ParentID, v.Result.Status, v.Final, v.Result.AttendedMS, v.Result.TeachingMS, v.RequiredMS, body.ReviewRevision, body.CorrectionRevision, raw, live.AttendanceDigest(raw)); err != nil {
			return err
		}
		event := attendancePublicationEvent(candidate, body)
		pending := event.PendingReview
		if _, err = tx.Exec(ctx, `INSERT INTO app.attendance_heads(batch_id,logical_class_id,enrollment_id,student_id,evaluation_id,revision,review_revision,pending_review)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(logical_class_id,enrollment_id) DO UPDATE SET evaluation_id=EXCLUDED.evaluation_id,revision=EXCLUDED.revision,review_revision=EXCLUDED.review_revision,pending_review=EXCLUDED.pending_review`, c.BatchID, c.LogicalClassID, body.Enrollment.EnrollmentID, body.Enrollment.StudentID, body.ID, body.Revision, body.ReviewRevision, pending); err != nil {
			return err
		}
		raw = scheduleJSON(event)
		if _, err = tx.Exec(ctx, "INSERT INTO app.attendance_outbox(id,evaluation_id,operation_id,kind,body,body_sha256) VALUES($1,$2,$3,'attendance.final-change',$4,$5)", event.ID, body.ID, operation, raw, live.AttendanceDigest(raw)); err != nil {
			return err
		}
	}
	var oldManifest string
	var review uint64
	err = tx.QueryRow(ctx, "SELECT manifest_id,review_revision FROM app.attendance_class_heads WHERE logical_class_id=$1", c.LogicalClassID).Scan(&oldManifest, &review)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if oldManifest != "" && oldManifest != p.ManifestID {
		review++
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.attendance_class_heads(logical_class_id,batch_id,class_id,class_revision,manifest_id,operation_id,disposition,review_revision,publication_revision)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT(logical_class_id) DO UPDATE SET class_id=EXCLUDED.class_id,class_revision=EXCLUDED.class_revision,manifest_id=EXCLUDED.manifest_id,operation_id=EXCLUDED.operation_id,disposition=EXCLUDED.disposition,review_revision=EXCLUDED.review_revision,publication_revision=EXCLUDED.publication_revision`, c.LogicalClassID, c.BatchID, c.ClassID, c.ClassRevision, p.ManifestID, operation, candidate.Disposition, review, p.Revision)
	return err
}

func attendancePublicationEvent(candidate attendancePublicationCandidate, body attendanceEvaluationBody) attendance.FinalChangeEvent {
	pending := !body.Evaluation.Final
	for _, old := range candidate.Heads {
		if old.EnrollmentID == body.Enrollment.EnrollmentID {
			pending = pending || old.Pending && candidate.ResolvedEnrollmentID != old.EnrollmentID
		}
	}
	return attendance.FinalChangeEvent{Version: 1, ID: scheduleKey("attendance-final-change", body.ID, body.ID), EvaluationID: body.ID, BatchID: body.Class.BatchID, LogicalClassID: body.Class.LogicalClassID, EnrollmentID: body.Enrollment.EnrollmentID, StudentID: body.Enrollment.StudentID, Revision: body.Revision, ReviewRevision: body.ReviewRevision, CorrectionRevision: body.CorrectionRevision, SourceManifestSHA256: body.SourceManifestSHA256, PendingReview: pending}
}
func attendancePublicationRoots(candidate *attendancePublicationCandidate) {
	candidate.Publication.EvaluationCount = len(candidate.Evaluations)
	h := sha256.New()
	events := []attendance.FinalChangeEvent{}
	for _, body := range candidate.Evaluations {
		_, _ = h.Write([]byte(body.ID + ":" + live.AttendanceDigest(scheduleJSON(body)) + "\n"))
		events = append(events, attendancePublicationEvent(*candidate, body))
	}
	candidate.Publication.EvaluationRoot = hex.EncodeToString(h.Sum(nil))
	sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
	h = sha256.New()
	for _, event := range events {
		_, _ = h.Write([]byte(event.ID + ":" + live.AttendanceDigest(scheduleJSON(event)) + "\n"))
	}
	candidate.Publication.EventRoot = hex.EncodeToString(h.Sum(nil))
}
