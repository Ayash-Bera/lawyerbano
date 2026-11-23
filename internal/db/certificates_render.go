package db

import (
	"bytes"
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type certificateRenderProof struct {
	Task         certificateTaskRecord
	Allocation   certificateEvaluation
	Source       certificateOperation
	Intent       certificateIntent
	Finalization certificates.FinalizationSnapshot
	Check        func(context.Context, pgx.Tx) error
}

func (s *CertificateStore) renderProof(ctx context.Context, m jobs.Message) (certificateRenderProof, error) {
	var p certificateRenderProof
	var err error
	p, err = withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateRenderProof, error) {
		t, err := loadCertificateTask(ctx, tx, m.OperationKey)
		if err != nil {
			return p, err
		}
		p.Task = t
		if t.Kind != "certificate_render" || t.Body.IssueID == "" {
			return p, certificates.ErrConflict
		}
		p.Source, err = scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", t.Source))
		if err != nil {
			return p, err
		}
		p.Intent, err = certificateConfirmedCandidate(p.Source)
		if err != nil || p.Source.Kind != "evaluate" || certificateDecode(p.Intent.Candidate, &p.Allocation) != nil {
			return p, certificates.ErrRecovery
		}
		v := p.Allocation
		if v.Acceptance == nil || v.Acceptance.Outcome.Status != certificates.Qualifying || v.IssueID != t.Body.IssueID || v.FamilyID != t.Body.FamilyID || v.Revision != t.Body.ExpectedRevision || v.FinalizationID != t.Body.FinalizationID || v.Acceptance.Enrollment.ID != t.Body.EnrollmentID {
			return p, certificates.ErrRecovery
		}
		p.Finalization, err = loadCertificateFinalization(ctx, tx, v.FinalizationID)
		return p, err
	})
	if err != nil {
		return p, err
	}
	if s.attendance == nil {
		return p, certificates.ErrUnavailable
	}
	p.Check, err = s.attendance.PrepareCertificateFence(ctx, p.Allocation.Acceptance.Fence)
	if err == nil && p.Check == nil {
		err = certificates.ErrRecovery
	}
	return p, err
}
func (s *CertificateStore) renderCurrent(ctx context.Context, tx pgx.Tx, p certificateRenderProof) error {
	if err := s.background(ctx, tx, p.Intent.Authority); err != nil {
		return err
	}
	if p.Check == nil {
		return certificates.ErrRecovery
	}
	if err := p.Check(ctx, tx); err != nil {
		return err
	}
	if err := checkCertificateCurriculum(ctx, tx, p.Finalization); err != nil {
		return err
	}
	if err := certificateIdentityCurrent(ctx, tx, p.Allocation); err != nil {
		return err
	}
	var head, status string
	var revision uint64
	var pending *string
	err := tx.QueryRow(ctx, `SELECT coalesce(f.head_id::text,''),f.revision,f.pending_operation,s.status FROM app.certificate_families f JOIN app.certificate_status s ON s.issue_id=f.head_id WHERE f.id=$1 FOR UPDATE OF f`, p.Allocation.FamilyID).Scan(&head, &revision, &pending, &status)
	if err != nil {
		return err
	}
	if head != p.Allocation.IssueID || revision != p.Allocation.Revision || pending != nil || (status != "pending" && status != "valid") {
		return certificates.ErrStale
	}
	now, err := certificateTime(ctx, tx)
	if err != nil {
		return err
	}
	return p.Allocation.Approval.Validate(now)
}
func (s *CertificateStore) LoadRender(parent context.Context, m jobs.Message) (certificates.RenderWork, error) {
	ctx := certificateWorkContext(parent, m)
	var out certificates.RenderWork
	rp, err := s.renderProof(ctx, m)
	if err != nil {
		return out, err
	}
	own, err := s.pendingTaskOperation(ctx, m.OperationKey)
	if err != nil {
		return out, err
	}
	ctx = certificateFenceContext(ctx, rp.Check)
	p, err := s.proof(ctx, own, "")
	if err != nil {
		return out, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.RenderWork, error) {
		if err := s.lockProof(ctx, tx, p, rp.Task.ActorID, rp.Allocation.Acceptance.Enrollment.StudentID); err != nil {
			return out, err
		}
		if err := s.renderCurrent(ctx, tx, rp); err != nil {
			return out, err
		}
		v, err := loadCertificate(ctx, tx, rp.Allocation.IssueID)
		if err != nil {
			return out, err
		}
		raw := certificateJSON(rp.Allocation.Snapshot)
		out = certificates.RenderWork{TaskID: m.OperationKey, Snapshot: raw, Identity: certificates.ArtifactIdentity{IssueID: v.View.ID, OperationID: rp.Source.ID, SnapshotSHA256: certificateHash(raw), ImageID: rp.Allocation.Approval.ImageID, ManifestSHA256: rp.Allocation.Approval.ManifestSHA256}}
		var artifact, result []byte
		var state string
		err = tx.QueryRow(ctx, "SELECT d.artifact,o.result,o.state FROM app.certificate_render_digests d JOIN app.certificate_operations o ON o.id=d.operation_id WHERE d.issue_id=$1", v.View.ID).Scan(&artifact, &result, &state)
		if err == nil {
			var a certificates.Artifact
			var r certificateResult
			if state != "confirmed" || certificateDecode(artifact, &a) != nil || certificateDecode(result, &r) != nil || r.Error != "" || !bytes.Equal(r.Data, artifact) || a.ArtifactIdentity != out.Identity || a.Validate() != nil {
				return out, certificates.ErrRecovery
			}
			out.Reserved = &a
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		if err = s.renderCurrent(ctx, tx, rp); err != nil {
			return out, err
		}
		return out, s.checkProof(ctx, tx, p)
	})
}
func (s *CertificateStore) ReserveRender(ctx context.Context, m jobs.Message, w certificates.RenderWork, a certificates.Artifact) error {
	return s.renderResult(ctx, m, w, a, true)
}
func (s *CertificateStore) CompleteRender(ctx context.Context, m jobs.Message, w certificates.RenderWork, a certificates.Artifact) error {
	return s.renderResult(ctx, m, w, a, false)
}
func (s *CertificateStore) renderResult(parent context.Context, m jobs.Message, w certificates.RenderWork, a certificates.Artifact, reserve bool) error {
	if a.Validate() != nil || a.ArtifactIdentity != w.Identity || w.TaskID != m.OperationKey || certificateHash(w.Snapshot) != a.SnapshotSHA256 {
		return certificates.ErrConflict
	}
	ctx := certificateWorkContext(parent, m)
	var rp certificateRenderProof
	refresh := func(ctx context.Context) error { var err error; rp, err = s.renderProof(ctx, m); return err }
	authorize := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		return rp.Intent.Authority, s.renderCurrent(ctx, tx, rp)
	}
	kind := "render"
	if reserve {
		kind = "render_reserve"
	}
	op := certificateTaskID(m.OperationKey, "operation", kind)
	task, err := s.taskRecord(ctx, m)
	if err != nil {
		return err
	}
	build := func(ctx context.Context, tx pgx.Tx) (any, error) {
		raw := certificateJSON(rp.Allocation.Snapshot)
		expected := certificates.ArtifactIdentity{IssueID: rp.Allocation.IssueID, OperationID: rp.Source.ID, SnapshotSHA256: certificateHash(raw), ImageID: rp.Allocation.Approval.ImageID, ManifestSHA256: rp.Allocation.Approval.ManifestSHA256}
		if expected != a.ArtifactIdentity || !bytes.Equal(raw, w.Snapshot) {
			return nil, certificates.ErrConflict
		}
		if !reserve {
			var digest []byte
			var confirmed bool
			if err := tx.QueryRow(ctx, "SELECT d.artifact,o.state='confirmed' FROM app.certificate_render_digests d JOIN app.certificate_operations o ON o.id=d.operation_id WHERE issue_id=$1", a.IssueID).Scan(&digest, &confirmed); err != nil {
				return nil, err
			}
			if !confirmed || !bytes.Equal(digest, certificateJSON(a)) {
				return nil, certificates.ErrRecovery
			}
		}
		return a, nil
	}
	apply := func(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) (certificateResult, error) {
		if !bytes.Equal(in.Candidate, certificateJSON(a)) {
			return certificateResult{}, certificates.ErrConflict
		}
		return certificateResult{Receipt: certificates.Receipt{OperationID: o.ID, ResourceID: a.IssueID, Revision: rp.Allocation.Revision, State: "confirmed"}, Data: in.Candidate}, nil
	}
	confirm := func(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) (certificateResult, error) {
		if reserve {
			_, err := tx.Exec(ctx, "INSERT INTO app.certificate_render_digests(issue_id,operation_id,artifact) VALUES($1,$2,$3)", a.IssueID, o.ID, in.Candidate)
			return certificateResult{}, err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO app.certificate_artifacts(issue_id,operation_id,body,body_hash) VALUES($1,$2,$3,$4)", a.IssueID, o.ID, in.Candidate, hashBytes(in.Candidate)); err != nil {
			return certificateResult{}, err
		}
		v := rp.Allocation
		if v.PreviousID != "" {
			if err := certificateSetStatus(ctx, tx, v.PreviousID, v.FamilyID, o.ID, "replaced", "replacement_issued", v.IssueID); err != nil {
				return certificateResult{}, err
			}
			if err := certificateNotification(ctx, tx, v.PreviousID, o.ID, v.Acceptance.Enrollment.StudentID, "replaced"); err != nil {
				return certificateResult{}, err
			}
		}
		if err := certificateSetStatus(ctx, tx, v.IssueID, v.FamilyID, o.ID, "valid", "", v.FinalizationID); err != nil {
			return certificateResult{}, err
		}
		return certificateResult{}, certificateNotification(ctx, tx, v.IssueID, o.ID, v.Acceptance.Enrollment.StudentID, "issued")
	}
	ctx = certificateFenceContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if rp.Check == nil {
			return certificates.ErrRecovery
		}
		return rp.Check(ctx, tx)
	})
	var student string
	err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT student_id FROM app.certificate_families WHERE id=$1", task.Body.FamilyID).Scan(&student)
	})
	if err != nil {
		return err
	}
	var replay certificateAuthorize
	if !reserve {
		replay = func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
			source, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", task.Source))
			var in certificateIntent
			if err != nil || certificateDecode(source.Intent, &in) != nil {
				return live.Authority{}, certificates.ErrRecovery
			}
			return in.Authority, s.background(ctx, tx, in.Authority)
		}
	}
	_, err = s.critical(ctx, certificateCommand{ID: op, Kind: kind, ActorID: task.ActorID, BatchID: task.BatchID, TaskID: task.ID, Anchors: []string{student}, Request: a, Refresh: refresh, Replay: replay}, authorize, build, nil, apply, confirm)
	if err != nil {
		return err
	}
	if !reserve {
		return s.completeTask(ctx, m)
	}
	return nil
}

var _ certificates.WorkRepository = (*CertificateStore)(nil)
