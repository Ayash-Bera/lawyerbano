package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type attendanceCorrectionRecord struct {
	ClassID, LogicalClassID, BatchID, EnrollmentID, StudentID, EvaluationID, ManifestID, EpisodeID, ReservationID string
	Request                                                                                                       attendance.Correction
	ReviewRevision                                                                                                uint64
	Source                                                                                                        attendance.JournalRef
}

func attendanceCorrectionSource(source attendance.SourceManifestV1, id string) (attendance.JournalRef, error) {
	refs := []attendance.JournalRef{source.Class.Schedule, source.Class.ScheduleResult}
	if source.Class.Cancellation != nil {
		refs = append(refs, *source.Class.Cancellation)
	}
	for _, t := range source.Teaching {
		refs = append(refs, t.Journal)
	}
	for _, e := range source.Events {
		refs = append(refs, e.Journal)
	}
	for _, b := range source.Bindings {
		refs = append(refs, b.Request, b.Result)
	}
	for _, r := range refs {
		if r.OperationID == id {
			return r, nil
		}
	}
	return attendance.JournalRef{}, attendance.ErrValidation
}

func (s *AttendanceStore) correctionAt(ctx context.Context, tx pgx.Tx, id string) (attendanceCorrectionRecord, attendance.JournalRef, error) {
	var c attendanceCorrectionRecord
	var raw []byte
	var hash, operation, class, batch, enrollment, student, evaluation, reason, source string
	var revision uint64
	err := tx.QueryRow(ctx, `SELECT body,body_sha256,operation_id,logical_class_id,batch_id,enrollment_id,student_id,evaluation_id,revision,reason,source_ref FROM app.attendance_reviews WHERE id=$1 AND kind='correction'`, id).Scan(&raw, &hash, &operation, &class, &batch, &enrollment, &student, &evaluation, &revision, &reason, &source)
	if err != nil {
		return c, attendance.JournalRef{}, err
	}
	if json.Unmarshal(raw, &c) != nil || !bytes.Equal(raw, scheduleJSON(c)) || live.AttendanceDigest(raw) != hash || operation != id || c.LogicalClassID != class || c.BatchID != batch || c.EnrollmentID != enrollment || c.StudentID != student || c.EvaluationID != evaluation || c.ReviewRevision != revision || c.Request.Reason != reason || c.Request.SourceRef != source || c.Source.OperationID != source || c.Request.Validate() != nil {
		return c, attendance.JournalRef{}, live.ErrRecovery
	}
	op, _, err := scheduleOperation(ctx, tx, id, "attendance_correction", "class", c.ClassID, c)
	if err != nil {
		return c, attendance.JournalRef{}, err
	}
	result := attendance.Receipt{OperationID: id, State: "confirmed", Revision: c.Request.Revision, ReviewRevision: c.ReviewRevision}
	if scheduleApplied(op, result) != nil {
		return c, attendance.JournalRef{}, live.ErrRecovery
	}
	ref, err := attendanceJournal(op)
	return c, ref, err
}

func (s *AttendanceStore) Correct(ctx context.Context, session identity.Session, key, class string, in attendance.Correction) (attendance.Receipt, error) {
	out := attendance.Receipt{OperationID: key, State: "pending"}
	if ctx == nil || !s.ready() {
		return out, attendance.ErrUnavailable
	}
	if !canonicalID(key) || !canonicalID(class) || !canonicalID(session.Account.ID) || in.Validate() != nil || !canonicalID(in.SourceRef) {
		return out, attendance.ErrValidation
	}
	requestSHA := live.AttendanceDigest(scheduleJSON(struct {
		Actor, Class string
		Input        attendance.Correction
	}{session.Account.ID, class, in}))
	publishKey := scheduleKey("attendance-correction-publish", key, key)
	own, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		return attendancePendingStepAt(ctx, tx, attendanceResumeStep{key, "attendance_correction", "class", class}, attendanceResumeStep{publishKey, "attendance_publish", "class", class})
	})
	if err != nil {
		return out, err
	}
	proof, err := s.proof(ctx, own, "")
	if err != nil {
		return out, err
	}
	var learner string
	if err = s.pool.QueryRow(ctx, "SELECT student_id FROM app.purchase_enrollments WHERE order_id=$1", in.EnrollmentID).Scan(&learner); err != nil {
		return out, attendanceError(err)
	}
	ctx = withLiveAuthorityAnchors(ctx, session.Account.ID, learner)
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := s.checkLearning(ctx, tx, proof.Learning); err != nil {
			return live.Authority{}, err
		}
		_, a, err := s.access.browserActor(ctx, tx, session, "super_admin")
		if err != nil {
			return a, err
		}
		if err = scheduleLocks(ctx, tx, "class:"+class); err != nil {
			return a, err
		}
		c, _, _, err := s.classChainAt(ctx, tx, class)
		if err != nil {
			return a, err
		}
		roster, err := s.historicalEnrollmentsAt(ctx, tx, c.Class.BatchID, learner)
		if err != nil {
			return a, err
		}
		if len(roster) != 1 || roster[0].EnrollmentID != in.EnrollmentID {
			return a, identity.ErrForbidden
		}
		return a, nil
	}
	record, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendanceCorrectionRecord, error) {
		var c attendanceCorrectionRecord
		if err := s.readStart(ctx, tx, session, proof); err != nil {
			return c, err
		}
		if _, err := auth(ctx, tx); err != nil {
			return c, err
		}
		if err := scheduleLocks(ctx, tx, "attendance-command:"+key); err != nil {
			return c, err
		}
		found, err := attendanceCandidateAt(ctx, tx, key, "attendance_correction", requestSHA, &c)
		if err != nil || found {
			return c, err
		}
		_, root, _, err := s.classChainAt(ctx, tx, class)
		if err != nil {
			return c, err
		}
		var evaluation string
		var revision, review uint64
		if err = tx.QueryRow(ctx, "SELECT evaluation_id,revision,review_revision FROM app.attendance_heads WHERE logical_class_id=$1 AND enrollment_id=$2 FOR UPDATE", root, in.EnrollmentID).Scan(&evaluation, &revision, &review); err != nil {
			return c, err
		}
		if revision != in.Revision || review != in.ReviewRevision || review >= 1<<53-1 {
			return c, live.ErrConflict
		}
		ref, body, err := s.evaluationAt(ctx, tx, evaluation)
		if err != nil {
			return c, err
		}
		if ref.SourceManifestSHA256 != in.SourceManifestSHA256 || ref.ClassID != class {
			return c, live.ErrConflict
		}
		source, _, err := s.manifestAt(ctx, tx, body.ManifestID)
		if err != nil {
			return c, err
		}
		original, err := attendanceCorrectionSource(source, in.SourceRef)
		if err != nil {
			return c, err
		}
		var task string
		if err = tx.QueryRow(ctx, "SELECT id FROM app.attendance_tasks WHERE scan_id=$1 AND ordinal=1", source.Scan.ID).Scan(&task); err != nil {
			return c, err
		}
		w, err := s.workAt(ctx, tx, task)
		if err != nil {
			return c, err
		}
		c = attendanceCorrectionRecord{ClassID: class, LogicalClassID: root, BatchID: ref.BatchID, EnrollmentID: in.EnrollmentID, StudentID: learner, EvaluationID: evaluation, ManifestID: body.ManifestID, EpisodeID: w.Start.Episode.ID, ReservationID: w.Start.Episode.ReservationID, Request: in, ReviewRevision: review + 1, Source: original}
		return c, freezeAttendanceCandidateAt(ctx, tx, key, "attendance_correction", requestSHA, c)
	})
	if err != nil {
		return out, attendanceError(err)
	}
	baseAuthority := auth
	auth = func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		a, err := baseAuthority(ctx, tx)
		if err != nil {
			return a, err
		}
		source, _, err := s.manifestAt(ctx, tx, record.ManifestID)
		if err != nil {
			return a, err
		}
		fresh, err := s.sourceAt(ctx, tx, class, source.SourceEpoch)
		if err != nil {
			return a, err
		}
		if !sameAttendanceSource(source, fresh) {
			return a, live.ErrConflict
		}
		return a, nil
	}
	ctx = withLiveCapacityReservation(ctx, record.ReservationID, "attendance", record.EpisodeID)
	confirmed, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if err := s.readStart(ctx, tx, session, proof); err != nil {
			return false, err
		}
		if _, err := auth(ctx, tx); err != nil {
			return false, err
		}
		var state string
		err := tx.QueryRow(ctx, "SELECT state FROM app.live_operations WHERE id=$1", key).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if state != "confirmed" {
			return false, nil
		}
		stored, _, err := s.correctionAt(ctx, tx, key)
		if err != nil {
			return false, err
		}
		if !bytes.Equal(scheduleJSON(stored), scheduleJSON(record)) {
			return false, live.ErrConflict
		}
		return true, nil
	})
	if err != nil {
		return out, err
	}
	if !confirmed {
		_, err = s.access.critical(ctx, liveCommand{ID: key, Kind: "attendance_correction", ActorID: session.Account.ID, ResourceKind: "class", ResourceID: class, Payload: record}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
			var evaluation string
			var revision, review uint64
			if err := tx.QueryRow(ctx, "SELECT evaluation_id,revision,review_revision FROM app.attendance_heads WHERE logical_class_id=$1 AND enrollment_id=$2 FOR UPDATE", record.LogicalClassID, in.EnrollmentID).Scan(&evaluation, &revision, &review); err != nil {
				return nil, err
			}
			if evaluation != record.EvaluationID || revision != in.Revision || review != in.ReviewRevision {
				return nil, live.ErrConflict
			}
			raw := scheduleJSON(record)
			_, err := tx.Exec(ctx, `INSERT INTO app.attendance_reviews(id,batch_id,logical_class_id,enrollment_id,student_id,evaluation_id,revision,actor_id,operation_id,kind,reason,source_ref,body,body_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$1,'correction',$9,$10,$11,$12)`, key, record.BatchID, record.LogicalClassID, in.EnrollmentID, record.StudentID, evaluation, record.ReviewRevision, session.Account.ID, in.Reason, in.SourceRef, raw, live.AttendanceDigest(raw))
			if err != nil {
				return nil, err
			}
			if _, err = tx.Exec(ctx, "UPDATE app.attendance_heads SET pending_review=true,review_revision=$3 WHERE logical_class_id=$1 AND enrollment_id=$2", record.LogicalClassID, in.EnrollmentID, record.ReviewRevision); err != nil {
				return nil, err
			}
			return attendance.Receipt{OperationID: key, State: "confirmed", Revision: revision, ReviewRevision: record.ReviewRevision}, nil
		})
		if err != nil {
			return out, attendanceError(err)
		}
	}
	out, err = s.publishCorrection(ctx, session, record, key, publishKey, auth)
	return out, attendanceError(err)
}
