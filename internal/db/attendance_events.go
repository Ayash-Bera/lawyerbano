package db

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *AttendanceStore) finalChangeAt(ctx context.Context, tx pgx.Tx, id string) (attendance.ConfirmedFinalChange, error) {
	var out attendance.ConfirmedFinalChange
	var raw []byte
	var operation, digest, evaluation string
	if err := tx.QueryRow(ctx, "SELECT body,body_sha256,operation_id,evaluation_id FROM app.attendance_outbox WHERE id=$1 AND kind='attendance.final-change'", id).Scan(&raw, &digest, &operation, &evaluation); err != nil {
		return out, err
	}
	if json.Unmarshal(raw, &out.Event) != nil || !bytes.Equal(raw, scheduleJSON(out.Event)) || live.AttendanceDigest(raw) != digest || out.Event.Version != 1 || out.Event.ID != id || out.Event.EvaluationID != evaluation || id != scheduleKey("attendance-final-change", evaluation, evaluation) {
		return out, live.ErrRecovery
	}
	p, ref, err := s.publicationAt(ctx, tx, operation)
	if err != nil {
		return out, err
	}
	v, body, err := s.evaluationAt(ctx, tx, evaluation)
	if err != nil {
		return out, err
	}
	e := out.Event
	if p.ManifestSHA256 != e.SourceManifestSHA256 || v.Journal != ref || v.BatchID != e.BatchID || v.LogicalClassID != e.LogicalClassID || v.EnrollmentID != e.EnrollmentID || v.StudentID != e.StudentID || v.Revision != e.Revision || v.ReviewRevision != e.ReviewRevision || v.CorrectionRevision != e.CorrectionRevision || !body.Evaluation.Final && !e.PendingReview {
		return out, live.ErrRecovery
	}
	out.Journal = ref
	return out, nil
}

func (s *AttendanceStore) ResolveFinalChange(ctx context.Context, id string) (attendance.ConfirmedFinalChange, error) {
	if !canonicalID(id) {
		return attendance.ConfirmedFinalChange{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.ConfirmedFinalChange{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.ConfirmedFinalChange, error) {
		if err := s.check(ctx, tx, p); err != nil {
			return attendance.ConfirmedFinalChange{}, err
		}
		return s.finalChangeAt(ctx, tx, id)
	})
}
