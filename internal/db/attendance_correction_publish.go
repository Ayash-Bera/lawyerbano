package db

import (
	"bytes"
	"context"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *AttendanceStore) correctionCandidateAt(ctx context.Context, tx pgx.Tx, record attendanceCorrectionRecord, key string) (attendancePublicationCandidate, error) {
	var out attendancePublicationCandidate
	source, _, err := s.manifestAt(ctx, tx, record.ManifestID)
	if err != nil {
		return out, err
	}
	fresh, err := s.sourceAt(ctx, tx, record.ClassID, source.SourceEpoch)
	if err != nil {
		return out, err
	}
	if !sameAttendanceSource(source, fresh) {
		return out, live.ErrConflict
	}
	_, ref, err := s.correctionAt(ctx, tx, key)
	if err != nil {
		return out, err
	}
	source.Corrections = append(append([]attendance.CorrectionSource{}, source.Corrections...), attendance.CorrectionSource{EnrollmentID: record.EnrollmentID, Change: record.Request.Change, Source: record.Source, Journal: ref})
	_, pages, err := s.sealedScanAt(ctx, tx, source.Scan.ID)
	if err != nil {
		return out, err
	}
	out, err = s.publicationCandidateAt(ctx, tx, source, pages)
	if err != nil {
		return out, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	values := attendance.ReconcileSource(source, pages, now)
	found := false
	for i := range out.Evaluations {
		body := &out.Evaluations[i]
		if body.Enrollment.EnrollmentID == record.EnrollmentID {
			if body.Revision != record.Request.Revision+1 || body.ReviewRevision != record.ReviewRevision || body.ParentID != record.EvaluationID {
				return out, live.ErrConflict
			}
			found = true
		}
		if body.Enrollment.EnrollmentID != record.EnrollmentID && record.Request.Change.Kind != "teaching" {
			continue
		}
		if body.CorrectionRevision >= 1<<53-1 {
			return out, live.ErrConflict
		}
		body.CorrectionRevision++
		body.ID = scheduleKey("attendance-evaluation", body.ManifestID, struct {
			Enrollment                   string
			Revision, Review, Correction uint64
		}{body.Enrollment.EnrollmentID, body.Revision, body.ReviewRevision, body.CorrectionRevision})
		body.ReviewHold = false
		for _, v := range values {
			if v.EnrollmentID == body.Enrollment.EnrollmentID {
				body.Evaluation = v
			}
		}
	}
	if !found {
		return out, live.ErrRecovery
	}
	out.ResolvedEnrollmentID = record.EnrollmentID
	out.Publication.CorrectionID = key
	sort.Slice(out.Evaluations, func(i, j int) bool { return out.Evaluations[i].ID < out.Evaluations[j].ID })
	attendancePublicationRoots(&out)
	return out, nil
}

func (s *AttendanceStore) publishCorrection(ctx context.Context, session identity.Session, record attendanceCorrectionRecord, key, operation string, authority liveAuthorize) (attendance.Receipt, error) {
	out := attendance.Receipt{OperationID: key, State: "pending", Revision: record.Request.Revision, ReviewRevision: record.ReviewRevision}
	proof, err := s.proof(ctx, operation, "")
	if err != nil {
		return out, err
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		a, err := authority(ctx, tx)
		if err != nil {
			return a, err
		}
		source, _, err := s.manifestAt(ctx, tx, record.ManifestID)
		if err != nil {
			return a, err
		}
		fresh, err := s.sourceAt(ctx, tx, record.ClassID, source.SourceEpoch)
		if err != nil {
			return a, err
		}
		if !sameAttendanceSource(source, fresh) {
			return a, live.ErrConflict
		}
		return a, nil
	}
	candidate, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendancePublicationCandidate, error) {
		var out attendancePublicationCandidate
		if err := s.readStart(ctx, tx, session, proof); err != nil {
			return out, err
		}
		if _, err := auth(ctx, tx); err != nil {
			return out, err
		}
		request := live.AttendanceDigest(scheduleJSON(record))
		found, err := attendanceCandidateAt(ctx, tx, operation, "attendance_publish", request, &out)
		if err != nil || found {
			return out, err
		}
		out, err = s.correctionCandidateAt(ctx, tx, record, key)
		if err != nil {
			return out, err
		}
		return out, freezeAttendanceCandidateAt(ctx, tx, operation, "attendance_publish", request, out)
	})
	if err != nil {
		return out, err
	}
	_, err = s.access.critical(ctx, liveCommand{ID: operation, Kind: "attendance_publish", ActorID: session.Account.ID, ResourceKind: "class", ResourceID: record.ClassID, Payload: candidate.Publication}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		fresh, err := s.correctionCandidateAt(ctx, tx, record, key)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(scheduleJSON(fresh), scheduleJSON(candidate)) {
			return nil, live.ErrConflict
		}
		if err = s.publishAt(ctx, tx, operation, candidate); err != nil {
			return nil, err
		}
		return candidate.Publication, nil
	})
	if err != nil {
		return out, err
	}
	for _, value := range candidate.Evaluations {
		if value.Enrollment.EnrollmentID == record.EnrollmentID {
			out.Revision = value.Revision
		}
	}
	out.State = "confirmed"
	return out, nil
}

var _ attendance.Repository = (*AttendanceStore)(nil)
