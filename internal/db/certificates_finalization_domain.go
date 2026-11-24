package db

import (
	"bytes"
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type certificateFinalizationPurchaseCut interface {
	AnchorIDsTx(context.Context, pgx.Tx) ([]string, error)
	GraphAt(context.Context, pgx.Tx, int64, uint64) (certificateCapacityGraph, error)
}

type certificateFinalizationDomain struct {
	original  certificateOperation
	intent    certificateIntent
	snapshot  certificates.FinalizationSnapshot
	cut       certificateFinalizationPurchaseCut
	fence     func(context.Context, pgx.Tx) error
	authorize certificateAuthorize
	deadline  time.Time
}

// The immutable root intent is the persisted seal. A refreshed roster cannot
// replace its member vector after the original operation is saved.
func newCertificateFinalizationDomain(original certificateOperation, command recovery.CertificateCommandRequestV2, cut certificateFinalizationPurchaseCut, fence func(context.Context, pgx.Tx) error, authorize certificateAuthorize) (*certificateFinalizationDomain, error) {
	in, err := decodeCertificateCommandIntent(original)
	if err != nil || original.Kind != "finalize" || in.Command == nil || in.CapacityGraph == nil || cut == nil || fence == nil || authorize == nil || !bytes.Equal(certificateJSON(command), certificateJSON(in.Command)) {
		return nil, certificates.ErrRecovery
	}
	var f certificates.FinalizationSnapshot
	if recovery.DecodeCanonical(in.Candidate, &f, certificates.MaxSnapshotBytes) != nil || !certificateCapacityUUID(f.CourseID) || !certificates.Text(f.CourseTitle, 200) || !certificates.Text(f.BatchTitle, 200) || f.Journal != (attendance.JournalRef{}) || f.FinalizedAt.Before(original.AdmittedAt) || f.FinalizedAt.After(original.CreatedAt) || f.Approval.Validate(original.CreatedAt) != nil {
		return nil, certificates.ErrRecovery
	}
	hash, err := certificates.CurriculumHash(f.BatchID, f.Classes)
	if err != nil || hash != f.CurriculumSHA256 || f.Fence.BatchID != f.BatchID || f.Fence.CurriculumRevision != f.Revision || f.Fence.CurriculumSHA256 != hash || f.Fence.VerificationEpoch != original.Epoch || len(f.Fence.Classes) != len(f.Classes) || f.Revision == 1 && f.ParentID != "" || f.Revision > 1 && !certificateCapacityUUID(f.ParentID) {
		return nil, certificates.ErrRecovery
	}
	for i, c := range f.Classes {
		v := f.Fence.Classes[i]
		if v.LogicalClassID != c.LogicalClassID || v.ClassID != c.ClassID || v.ClassRevision != c.ClassRevision || v.SourceManifestSHA256 != c.SourceManifestSHA256 || v.Disposition != c.Kind || v.Heads != nil {
			return nil, certificates.ErrRecovery
		}
	}
	if original.State != "prepared" {
		var result certificateResult
		if recovery.DecodeCanonical(original.Result, &result, certificates.MaxSnapshotBytes) != nil || result.Error != "" {
			return nil, certificates.ErrRecovery
		}
	}
	original.Hash, original.Intent, original.Result = bytes.Clone(original.Hash), bytes.Clone(original.Intent), bytes.Clone(original.Result)
	deadline := original.AdmissionUntil
	if original.State != "confirmed" && original.PreparedUntil.Before(deadline) {
		deadline = original.PreparedUntil
	}
	return &certificateFinalizationDomain{original: original, intent: in, snapshot: f, cut: cut, fence: fence, authorize: authorize, deadline: deadline}, nil
}

// The returned common proof supplies no reservation, charge or terminal effect.
func (s *CertificateStore) prepareCertificateFinalizationCommandProof(ctx context.Context, liveStore *LiveStore, session identity.Session, command recovery.CertificateCommandRequestV2) (*certificateFinalizationDomain, certificateCommandProof, error) {
	var zero certificateCommandProof
	proofs, err := newCommandProofStore(liveStore, s)
	if err != nil || s.attendance == nil {
		return nil, zero, certificates.ErrRecovery
	}
	change, err := decodeCertificateCommandChange(command)
	if err != nil || change.Kind != "finalize" || command.ActorID != session.Account.ID {
		return nil, zero, certificates.ErrValidation
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	original, err := withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
		return scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", command.OperationID))
	})
	if err != nil {
		return nil, zero, err
	}
	in, err := decodeCertificateCommandIntent(original)
	var snapshot certificates.FinalizationSnapshot
	if err != nil || original.Kind != "finalize" || recovery.DecodeCanonical(in.Candidate, &snapshot, certificates.MaxSnapshotBytes) != nil || snapshot.Approval != s.options.Approval {
		return nil, zero, certificates.ErrRecovery
	}
	cut, err := s.prepareCertificateEnrollmentCut(ctx, session.Account.ID, change)
	if err != nil {
		return nil, zero, err
	}
	fence, err := prepareCertificateFinalizationFence(ctx, s.attendance, snapshot)
	if err != nil {
		return nil, zero, err
	}
	session.RefreshCiphertext = bytes.Clone(session.RefreshCiphertext)
	domain, err := newCertificateFinalizationDomain(original, command, cut, fence, func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		return s.actor(ctx, tx, session, true)
	})
	if err != nil {
		return nil, zero, err
	}
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(domain.deadline) {
		domain.deadline = deadline
	}
	authority := commandAuthority{Original: domain.intent.Authority, Session: &session, Deadline: domain.deadline, AnchorIDsTx: domain.AnchorIDsTx, Reauthorize: domain.CheckAt}
	proof, err := proofs.prepareCertificateCommandProof(ctx, original.ID, authority)
	if err != nil {
		return nil, zero, err
	}
	return domain, proof, nil
}

func prepareCertificateFinalizationFence(ctx context.Context, source CertificateAttendance, snapshot certificates.FinalizationSnapshot) (func(context.Context, pgx.Tx) error, error) {
	if source == nil {
		return nil, certificates.ErrRecovery
	}
	classes, current, err := source.ProofFinalization(ctx, snapshot.BatchID)
	if err != nil {
		return nil, err
	}
	current.CurriculumRevision = snapshot.Revision
	current.CurriculumSHA256 = snapshot.CurriculumSHA256
	if !bytes.Equal(certificateJSON(classes), certificateJSON(snapshot.Classes)) || !bytes.Equal(certificateJSON(current), certificateJSON(snapshot.Fence)) {
		return nil, certificates.ErrStale
	}
	check, err := source.PrepareCertificateFence(ctx, snapshot.Fence)
	if err != nil {
		return nil, err
	}
	if check == nil {
		return nil, certificates.ErrRecovery
	}
	return check, nil
}

func (d *certificateFinalizationDomain) AnchorIDsTx(ctx context.Context, tx pgx.Tx) ([]string, error) {
	if d == nil || d.cut == nil || tx == nil {
		return nil, certificates.ErrRecovery
	}
	ids, err := d.cut.AnchorIDsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	ids, err = commandAnchors(d.original.ActorID, ids)
	if err != nil {
		return nil, err
	}
	want := []string{d.original.ActorID}
	for _, member := range d.intent.CapacityGraph.Enrollments {
		want = append(want, member.StudentID)
	}
	want, err = commandAnchors(d.original.ActorID, want)
	if err != nil || !bytes.Equal(certificateJSON(ids), certificateJSON(want)) {
		return nil, certificates.ErrRecovery
	}
	return ids, nil
}

func (d *certificateFinalizationDomain) GraphAt(ctx context.Context, tx pgx.Tx) (certificateCapacityGraph, error) {
	if err := d.CheckAt(ctx, tx, commandProofRead); err != nil {
		return certificateCapacityGraph{}, err
	}
	var graph certificateCapacityGraph
	if recovery.DecodeCanonical(certificateJSON(d.intent.CapacityGraph), &graph, certificates.MaxSnapshotBytes) != nil {
		return certificateCapacityGraph{}, certificates.ErrRecovery
	}
	return graph, nil
}

func (d *certificateFinalizationDomain) CheckAt(ctx context.Context, tx pgx.Tx, phase commandProofPhase) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d == nil || tx == nil || d.cut == nil || d.fence == nil || d.authorize == nil || phase != commandProofRead && phase != commandProofTransition && phase != commandProofConfirm {
		return certificates.ErrRecovery
	}
	if err := commandDeadlineAt(ctx, tx, d.deadline); err != nil {
		return err
	}
	if err := d.currentAt(ctx, tx); err != nil {
		return err
	}
	if err := d.fence(ctx, tx); err != nil {
		return err
	}
	if err := d.currentAt(ctx, tx); err != nil {
		return err
	}
	authority, err := d.authorize(ctx, tx)
	if err != nil {
		return err
	}
	if authority != d.intent.Authority {
		return identity.ErrForbidden
	}
	now, err := certificateTime(ctx, tx)
	if err != nil {
		return err
	}
	if !now.Before(d.deadline) || !time.Now().Before(d.deadline) || d.snapshot.FinalizedAt.After(now) || d.snapshot.Approval.Validate(now) != nil || d.snapshot.CompletionDate > now.In(time.FixedZone("IST", 19800)).Format("2006-01-02") {
		return certificates.ErrStale
	}
	return ctx.Err()
}

func (d *certificateFinalizationDomain) currentAt(ctx context.Context, tx pgx.Tx) error {
	current, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", d.original.ID))
	if err != nil {
		return err
	}
	in, err := decodeCertificateCommandIntent(current)
	if err != nil || !bytes.Equal(current.Intent, d.original.Intent) || !bytes.Equal(current.Hash, d.original.Hash) {
		return certificates.ErrRecovery
	}
	if d.original.State == "confirmed" && current.State != "confirmed" || d.original.State == "applied" && current.State == "prepared" {
		return certificates.ErrRecovery
	}
	if current.State != "prepared" {
		var result certificateResult
		if recovery.DecodeCanonical(current.Result, &result, certificates.MaxSnapshotBytes) != nil || result.Error != "" {
			return certificates.ErrRecovery
		}
	}
	graph, err := d.cut.GraphAt(ctx, tx, current.Epoch, in.CapacityGraph.ChannelGeneration)
	if err != nil {
		return err
	}
	if !bytes.Equal(certificateJSON(graph), certificateJSON(d.intent.CapacityGraph)) {
		return certificates.ErrRecovery
	}
	var head, pending, course string
	var revision uint64
	if err = tx.QueryRow(ctx, "SELECT coalesce(head_id::text,''),revision,coalesce(pending_operation::text,'') FROM app.certificate_curricula WHERE batch_id=$1 FOR SHARE", current.BatchID).Scan(&head, &revision, &pending); err != nil {
		return err
	}
	f := d.snapshot
	if current.State == "confirmed" {
		if head != f.ID || revision != f.Revision || pending != "" {
			return certificates.ErrStale
		}
	} else if head != f.ParentID || revision != f.Revision-1 || pending != current.ID {
		return certificates.ErrStale
	}
	if err = tx.QueryRow(ctx, "SELECT course_id FROM app.batches WHERE id=$1", current.BatchID).Scan(&course); err != nil {
		return err
	}
	if course != f.CourseID {
		return certificates.ErrRecovery
	}
	if current.State != "prepared" {
		var raw, hash, curriculum []byte
		var batch, parent string
		if err = tx.QueryRow(ctx, "SELECT snapshot,snapshot_hash,batch_id,course_id,revision,coalesce(parent_id::text,''),curriculum_hash FROM app.certificate_finalizations WHERE id=$1", current.ID).Scan(&raw, &hash, &batch, &course, &revision, &parent, &curriculum); err != nil {
			return err
		}
		classes := certificateJSON(struct {
			BatchID string                        `json:"batch_id"`
			Classes []attendance.ClassDisposition `json:"classes"`
		}{f.BatchID, f.Classes})
		if !bytes.Equal(raw, in.Candidate) || !bytes.Equal(hash, hashBytes(raw)) || batch != f.BatchID || course != f.CourseID || revision != f.Revision || parent != f.ParentID || !bytes.Equal(curriculum, hashBytes(classes)) {
			return certificates.ErrRecovery
		}
	}
	return ctx.Err()
}
