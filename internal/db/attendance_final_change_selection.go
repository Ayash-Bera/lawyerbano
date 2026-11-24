package db

import (
	"bytes"
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

// This selection fences event consumption; issuance still needs the complete certificate fence.
func (s *AttendanceStore) PrepareFinalChangeSelection(parent context.Context, id string) (attendance.FinalChangeSelection, func(context.Context, pgx.Tx) error, error) {
	if parent == nil || !s.ready() {
		return attendance.FinalChangeSelection{}, nil, attendance.ErrUnavailable
	}
	if !canonicalID(id) {
		return attendance.FinalChangeSelection{}, nil, attendance.ErrValidation
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.FinalChangeSelection{}, nil, err
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.FinalChangeSelection, error) {
		return s.finalChangeSelectionAt(ctx, tx, id, p)
	})
	if err != nil {
		return attendance.FinalChangeSelection{}, nil, err
	}
	if err = attendanceFinalChangeCurrent(ctx, deadline, out, out); err != nil {
		return attendance.FinalChangeSelection{}, nil, err
	}
	frozen := out
	check := func(parent context.Context, tx pgx.Tx) error {
		if parent == nil || tx == nil {
			return attendance.ErrUnavailable
		}
		ctx, cancel := context.WithDeadline(parent, deadline)
		defer cancel()
		if err := ctx.Err(); err != nil {
			return err
		}
		got, err := s.finalChangeSelectionAt(ctx, tx, id, p)
		if err != nil {
			return err
		}
		return attendanceFinalChangeCurrent(ctx, deadline, frozen, got)
	}
	return out, check, nil
}

func (s *AttendanceStore) finalChangeSelectionAt(ctx context.Context, tx pgx.Tx, id string, p liveViewProof) (attendance.FinalChangeSelection, error) {
	var out attendance.FinalChangeSelection
	if err := s.check(ctx, tx, p); err != nil {
		return out, err
	}
	change, err := s.finalChangeAt(ctx, tx, id)
	if err != nil {
		return out, err
	}
	historical, originalBody, err := s.evaluationAt(ctx, tx, change.Event.EvaluationID)
	if err != nil {
		return out, err
	}
	var head attendance.HeadFence
	err = tx.QueryRow(ctx, `SELECT h.enrollment_id,h.evaluation_id,e.body_sha256,h.revision,h.review_revision,h.pending_review
 FROM app.attendance_heads h JOIN app.attendance_evaluations e ON e.id=h.evaluation_id
 WHERE h.batch_id=$1 AND h.logical_class_id=$2 AND h.enrollment_id=$3 FOR SHARE OF h`, historical.BatchID, historical.LogicalClassID, historical.EnrollmentID).Scan(&head.EnrollmentID, &head.EvaluationID, &head.EvaluationSHA256, &head.Revision, &head.ReviewRevision, &head.PendingReview)
	if err != nil {
		return out, err
	}
	if err = s.checkAttendanceHeadAt(ctx, tx, historical.LogicalClassID, head.EnrollmentID, head.EvaluationID, head.Revision, head.ReviewRevision, head.PendingReview); err != nil {
		return out, err
	}
	current, currentBody, err := s.evaluationAt(ctx, tx, head.EvaluationID)
	if err != nil {
		return out, err
	}
	enrollments, err := s.historicalEnrollmentsAt(ctx, tx, historical.BatchID, historical.StudentID)
	if err != nil {
		return out, err
	}
	if len(enrollments) != 1 || !bytes.Equal(scheduleJSON(enrollments[0]), scheduleJSON(originalBody.Enrollment)) || !bytes.Equal(scheduleJSON(enrollments[0]), scheduleJSON(currentBody.Enrollment)) {
		return out, live.ErrRecovery
	}
	out = attendance.FinalChangeSelection{Change: change, Historical: historical, HistoricalFinal: originalBody.Evaluation.Final, Current: current, CurrentFinal: currentBody.Evaluation.Final, Head: head}
	if err = out.Validate(); err != nil {
		return attendance.FinalChangeSelection{}, err
	}
	if err = s.check(ctx, tx, p); err != nil {
		return attendance.FinalChangeSelection{}, err
	}
	if err = ctx.Err(); err != nil {
		return attendance.FinalChangeSelection{}, err
	}
	return out, nil
}

func attendanceFinalChangeCurrent(ctx context.Context, deadline time.Time, want, got attendance.FinalChangeSelection) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline.IsZero() || !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	if want.Validate() != nil || got.Validate() != nil || want != got {
		return attendance.ErrConflict
	}
	return nil
}
