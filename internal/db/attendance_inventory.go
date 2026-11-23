package db

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *AttendanceStore) checkAttendanceInventory(ctx context.Context, tx pgx.Tx, history liveHistory) (err error) {
	stage := "capacity"
	defer func() {
		if err != nil {
			err = fmt.Errorf("attendance inventory %s: %w", stage, err)
		}
	}()
	if _, err := liveCapacityStateAt(ctx, tx, history, ""); err != nil {
		return err
	}
	for _, op := range history.Operations {
		if op.State != "confirmed" || scheduleRejected(op) {
			continue
		}
		stage = op.Kind
		switch op.Kind {
		case "attendance_episode", "attendance_restart":
			var in liveIntent
			var start attendanceScanStart
			if json.Unmarshal(op.Intent, &in) != nil || json.Unmarshal(in.Request, &start) != nil {
				return live.ErrRecovery
			}
			w, err := s.workAt(ctx, tx, start.Task.ID)
			if err != nil {
				return err
			}
			if !bytes.Equal(scheduleJSON(w.Start), scheduleJSON(start)) {
				return live.ErrRecovery
			}
		case "attendance_page":
			body, err := s.pageCommitAt(ctx, tx, op.ID)
			if err != nil {
				return err
			}
			w, err := s.workAt(ctx, tx, body.Task.ID)
			if err != nil {
				return err
			}
			page, err := s.candidateAt(ctx, tx, w)
			if err != nil || page == nil {
				return live.ErrRecovery
			}
			if !bytes.Equal(scheduleJSON(body), scheduleJSON(attendancePageBody(w, *page))) {
				return live.ErrRecovery
			}
		case "attendance_seal":
			if _, _, err := s.sealedScanAt(ctx, tx, op.ResourceID); err != nil {
				return err
			}
		case "attendance_publish":
			p, _, err := s.publicationAt(ctx, tx, op.ID)
			if err != nil {
				return err
			}
			if _, _, err = s.manifestAt(ctx, tx, p.ManifestID); err != nil {
				return err
			}
		case "attendance_correction":
			if _, _, err := s.correctionAt(ctx, tx, op.ID); err != nil {
				return err
			}
		case "attendance_review":
			if _, err := s.reviewAt(ctx, tx, op.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *AttendanceStore) reviewAt(ctx context.Context, tx pgx.Tx, id string) (attendance.HistoryEntry, error) {
	var out attendance.HistoryEntry
	var raw []byte
	var digest, actor, student, operation, batch, logical, enrollment string
	err := tx.QueryRow(ctx, `SELECT id,evaluation_id,revision,kind,reason,source_ref,body,body_sha256,actor_id,student_id,operation_id,
 batch_id,logical_class_id,enrollment_id FROM app.attendance_reviews WHERE id=$1`, id).Scan(&out.ID, &out.EvaluationID, &out.Revision, &out.Kind, &out.Reason, &out.SourceRef, &raw, &digest, &actor, &student, &operation, &batch, &logical, &enrollment)
	if err != nil {
		return out, err
	}
	if operation != id || live.AttendanceDigest(raw) != digest {
		return out, live.ErrRecovery
	}
	if out.Kind == "correction" {
		_, _, err = s.correctionAt(ctx, tx, id)
		return out, err
	}
	if out.Kind != "request" || actor != student {
		return out, live.ErrRecovery
	}
	var command attendanceReviewCommand
	if json.Unmarshal(raw, &command) != nil || !bytes.Equal(raw, scheduleJSON(command)) || command.Request.Validate() != nil || command.Request.Reason != out.Reason || out.SourceRef != "" || out.Revision != command.Request.ReviewRevision+1 {
		return out, live.ErrRecovery
	}
	ref, evaluated, err := s.evaluationAt(ctx, tx, out.EvaluationID)
	if err != nil {
		return out, err
	}
	if ref.BatchID != batch || ref.LogicalClassID != logical || ref.EnrollmentID != enrollment || ref.StudentID != student || ref.ClassID != command.ClassID || ref.Revision != command.Request.Revision || ref.SourceManifestSHA256 != command.Request.SourceManifestSHA256 || ref.ReviewRevision > command.Request.ReviewRevision {
		return out, live.ErrRecovery
	}
	qualified, err := s.historicalEnrollmentsAt(ctx, tx, batch, actor)
	if err != nil {
		return out, err
	}
	if len(qualified) != 1 || !bytes.Equal(scheduleJSON(qualified[0]), scheduleJSON(evaluated.Enrollment)) {
		return out, live.ErrRecovery
	}
	op, _, err := scheduleOperation(ctx, tx, id, "attendance_review", "class", command.ClassID, command)
	if err != nil {
		return out, err
	}
	if op.ActorID != actor || scheduleApplied(op, attendance.Receipt{OperationID: id, State: "confirmed", Revision: command.Request.Revision, ReviewRevision: out.Revision}) != nil {
		return out, live.ErrRecovery
	}
	_, err = attendanceJournal(op)
	return out, err
}

func (s *AttendanceStore) checkAttendanceHeadAt(ctx context.Context, tx pgx.Tx, logical, enrollment, evaluation string, revision, review uint64, pending bool) error {
	var latest string
	var latestRevision, latestReview uint64
	if err := tx.QueryRow(ctx, "SELECT id,revision FROM app.attendance_evaluations WHERE logical_class_id=$1 AND enrollment_id=$2 ORDER BY revision DESC LIMIT 1", logical, enrollment).Scan(&latest, &latestRevision); err != nil {
		return err
	}
	if latest != evaluation || latestRevision != revision {
		return live.ErrRecovery
	}
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(revision),0) FROM app.attendance_reviews WHERE logical_class_id=$1 AND enrollment_id=$2", logical, enrollment).Scan(&latestReview); err != nil {
		return err
	}
	if review != latestReview {
		return live.ErrRecovery
	}
	event, err := s.finalChangeAt(ctx, tx, scheduleKey("attendance-final-change", evaluation, evaluation))
	if err != nil {
		return err
	}
	if event.Event.ReviewRevision > review || pending != (event.Event.PendingReview || review > event.Event.ReviewRevision) {
		return live.ErrRecovery
	}
	return nil
}
