package db

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/jackc/pgx/v5"
)

func certificateOptionalAnchor(student string) []string {
	if student == "" {
		return nil
	}
	return []string{student}
}

func (s *CertificateStore) prepareTaskFence(ctx context.Context, t certificateTaskRecord) (context.Context, certificates.FinalizationSnapshot, string, error) {
	var f certificates.FinalizationSnapshot
	var fence attendance.CurrentFence
	var student string
	if s.attendance == nil {
		return ctx, f, student, certificates.ErrUnavailable
	}
	err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		f, err = loadCertificateFinalization(ctx, tx, t.Body.FinalizationID)
		if err != nil {
			return err
		}
		fence = f.Fence
		if t.Body.EnrollmentID != "" {
			if err = tx.QueryRow(ctx, "SELECT student_id FROM app.purchase_enrollments WHERE order_id=$1 AND batch_id=$2", t.Body.EnrollmentID, t.BatchID).Scan(&student); err != nil {
				return err
			}
		}
		sourceID := t.Source
		if t.Kind == "certificate_evaluate" {
			sourceID = certificateTaskID(t.ID, "operation", "evaluate")
		}
		operation, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", sourceID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if operation.Kind == "evaluate" {
			var in certificateIntent
			var v certificateEvaluation
			if certificateDecode(operation.Intent, &in) != nil || certificateDecode(in.Candidate, &v) != nil {
				return certificates.ErrRecovery
			}
			if v.Acceptance != nil {
				fence = v.Acceptance.Fence
			}
		}
		return nil
	})
	if err != nil {
		return ctx, f, student, err
	}
	if student != "" {
		selected := false
		for _, c := range fence.Classes {
			if len(c.Heads) > 0 {
				selected = true
				break
			}
		}
		if !selected {
			_, fence, err = s.attendance.ProofEnrollment(ctx, t.BatchID, t.Body.EnrollmentID)
			if err != nil {
				return ctx, f, student, err
			}
			fence.CurriculumRevision = f.Revision
			fence.CurriculumSHA256 = f.CurriculumSHA256
		}
	}
	check, err := s.attendance.PrepareCertificateFence(ctx, fence)
	if err != nil {
		return ctx, f, student, err
	}
	if check == nil {
		return ctx, f, student, certificates.ErrRecovery
	}
	return certificateFenceContext(ctx, check), f, student, nil
}
