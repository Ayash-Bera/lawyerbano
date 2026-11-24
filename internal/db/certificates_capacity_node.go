package db

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"regexp"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

// The caller retains the common proof guards and performs the protected charge
// transition. This adapter proves lineage, not current effect authority.
func certificateCapacityDomainNodeAt(ctx context.Context, tx pgx.Tx, proof certificateCommandProof, original certificateOperation) (certificateCapacityNode, error) {
	var zero certificateCapacityNode
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if tx == nil {
		return zero, certificates.ErrRecovery
	}
	ref, err := decodeCertificateCommandCapacityUse(original)
	if err != nil || ref.Component != "domain" {
		return zero, certificates.ErrRecovery
	}
	history, err := proof.history()
	if err != nil {
		return zero, err
	}
	retained, _, err := proof.original(original.ID)
	if err == nil {
		if !sameRecoveryHistory(retained, original) {
			return zero, certificates.ErrRecovery
		}
	} else if !errors.Is(err, ErrNotFound) || original.State != "prepared" || proof.proof.own != original.ID {
		return zero, certificates.ErrRecovery
	} else {
		history.Operations = append(history.Operations, original)
	}
	lineage, err := certificateCapacityDomainOriginal(history, original)
	if err != nil {
		return zero, err
	}
	for _, o := range lineage.Originals {
		if o.ID != original.ID {
			retained, applied, err := proof.original(o.ID)
			if err != nil || !applied || !sameRecoveryHistory(retained, o) {
				return zero, certificates.ErrRecovery
			}
		}
		if err = certificateCapacityOriginalAt(ctx, tx, o); err != nil {
			return zero, err
		}
	}
	f, err := loadCertificateFinalization(ctx, tx, lineage.Finalization.ID)
	if err != nil {
		return zero, err
	}
	if !bytes.Equal(certificateJSON(f), certificateJSON(lineage.Finalization)) {
		return zero, certificates.ErrRecovery
	}
	for _, expected := range lineage.Tasks {
		task, err := loadCertificateTask(ctx, tx, expected.ID)
		if err != nil {
			return zero, err
		}
		if task.Source != expected.Source || task.Kind != expected.Kind || task.ActorID != expected.ActorID || task.BatchID != expected.BatchID || !task.AdmittedAt.Equal(expected.AdmittedAt) || !task.AdmissionUntil.Equal(expected.AdmissionUntil) || !bytes.Equal(task.Raw, expected.Raw) {
			return zero, certificates.ErrRecovery
		}
	}
	for _, reservation := range lineage.Reservations {
		var operation string
		var artifact []byte
		if err = tx.QueryRow(ctx, "SELECT operation_id,artifact FROM app.certificate_render_digests WHERE issue_id=$1", reservation.Artifact.IssueID).Scan(&operation, &artifact); err != nil {
			return zero, err
		}
		if operation != reservation.OperationID || !bytes.Equal(artifact, certificateJSON(reservation.Artifact)) {
			return zero, certificates.ErrRecovery
		}
	}
	for _, o := range lineage.Originals {
		if err = certificateCapacityOriginalAt(ctx, tx, o); err != nil {
			return zero, err
		}
	}
	if err = ctx.Err(); err != nil {
		return zero, err
	}
	return lineage.Node, nil
}

func certificateCapacityOriginalAt(ctx context.Context, tx pgx.Tx, expected certificateOperation) error {
	actual, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", expected.ID))
	if err != nil {
		return err
	}
	if !sameRecoveryHistory(actual, expected) {
		return certificates.ErrRecovery
	}
	return nil
}

func certificateCapacityNodeBinding(root, original certificateOperation) (certificateCapacityGraph, certificateCapacityNode, certificateIntent, error) {
	var zero certificateCapacityGraph
	var node certificateCapacityNode
	var empty certificateIntent
	g, err := decodeConfirmedCertificateCommandGraph(root)
	if err != nil {
		return zero, node, empty, err
	}
	in, err := decodeCertificateCommandIntent(original)
	var parent certificateIntent
	if err != nil || recovery.DecodeCanonical(root.Intent, &parent, certificates.MaxSnapshotBytes) != nil || in.CapacityV2 == nil {
		return zero, node, empty, certificates.ErrRecovery
	}
	r := in.CapacityV2
	if r.Component != "domain" || r.RootID != root.ID || r.RootIntentSHA256 != certificateHash(root.Intent) || r.RootReceiptSHA256 != certificateHash(certificateReceipt(root)) || original.ActorID != root.ActorID || original.BatchID != root.BatchID || original.Epoch != root.Epoch || in.Authority != parent.Authority || !original.AdmittedAt.Equal(root.AdmittedAt) || !original.AdmissionUntil.Equal(root.AdmissionUntil) {
		return zero, node, empty, certificates.ErrRecovery
	}
	for _, candidate := range g.Nodes {
		if candidate.OriginalID == original.ID {
			node = candidate
			break
		}
	}
	if node.OriginalID == "" || node.Kind != original.Kind || node.TaskID != original.TaskID || node.Component != "domain" || original.ID != certificateTaskID(original.TaskID, "operation", original.Kind) {
		return zero, certificateCapacityNode{}, empty, certificates.ErrRecovery
	}
	switch node.Binding.Kind {
	case "fixed_request":
		if original.Kind != "evaluate" || node.Binding.FixedRequest == nil || node.Binding.FixedRequest.RequestSHA256 != in.RequestSHA256 {
			return zero, certificateCapacityNode{}, empty, certificates.ErrRecovery
		}
	case "allocated_artifact":
		var artifact certificates.Artifact
		binding := node.Binding.AllocatedArtifact
		if binding == nil || (original.Kind != "render_reserve" && original.Kind != "render") || recovery.DecodeCanonical(in.Request, &artifact, certificates.MaxSnapshotBytes) != nil || artifact.Validate() != nil || artifact.IssueID != binding.IssueID || artifact.OperationID != binding.EvaluationOperationID || !bytes.Equal(in.Request, in.Candidate) {
			return zero, certificateCapacityNode{}, empty, certificates.ErrRecovery
		}
	default:
		return zero, certificateCapacityNode{}, empty, certificates.ErrRecovery
	}
	return g, node, in, nil
}

func certificateCapacityPage(g certificateCapacityGraph, body certificateTask) (certificateEvaluation, error) {
	var zero certificateEvaluation
	if g.Kind != "finalize" || body.FinalizationID != g.FinalizationID || body.EnrollmentID != "" || body.IssueID != "" || body.FamilyID != "" || body.Name != "" || body.ExpectedRevision != 0 {
		return zero, certificates.ErrRecovery
	}
	start := 0
	if body.After != "" {
		start = -1
		for i, member := range g.Enrollments {
			if member.ID == body.After && (i+1)%20 == 0 && i+1 < len(g.Enrollments) {
				start = i + 1
			}
		}
		if start < 0 {
			return zero, certificates.ErrRecovery
		}
	}
	v := certificateEvaluation{FinalizationID: g.FinalizationID, Tasks: []certificateChild{}}
	end := min(start+20, len(g.Enrollments))
	for _, member := range g.Enrollments[start:end] {
		v.Tasks = append(v.Tasks, certificateChild{ID: certificateTaskID(g.FinalizationID, "enrollment", member.ID), Kind: "certificate_evaluate", Body: certificateTask{FinalizationID: g.FinalizationID, EnrollmentID: member.ID}})
	}
	if end < len(g.Enrollments) {
		after := g.Enrollments[end-1].ID
		v.Tasks = append(v.Tasks, certificateChild{ID: certificateTaskID(g.FinalizationID, "page", after), Kind: "certificate_evaluate", Body: certificateTask{FinalizationID: g.FinalizationID, After: after}})
	}
	return v, nil
}

func certificateCapacityEvaluation(g certificateCapacityGraph, o certificateOperation, in certificateIntent, f certificates.FinalizationSnapshot) (certificateEvaluation, error) {
	var v certificateEvaluation
	var body certificateTask
	if o.Kind != "evaluate" || recovery.DecodeCanonical(in.Request, &body, certificates.MaxSnapshotBytes) != nil || recovery.DecodeCanonical(in.Candidate, &v, certificates.MaxSnapshotBytes) != nil || v.FinalizationID != g.FinalizationID || body.FinalizationID != g.FinalizationID {
		return certificateEvaluation{}, certificates.ErrRecovery
	}
	if body.EnrollmentID == "" {
		expected, err := certificateCapacityPage(g, body)
		if err != nil || !bytes.Equal(in.Candidate, certificateJSON(expected)) || certificateCapacityResult(o, "", 0) != nil {
			return certificateEvaluation{}, certificates.ErrRecovery
		}
		return v, nil
	}
	var member certificates.Enrollment
	for _, e := range g.Enrollments {
		if e.ID == body.EnrollmentID {
			member = e
			break
		}
	}
	if member.ID == "" || v.Acceptance == nil || v.Acceptance.Enrollment != member || f.ID != g.FinalizationID || f.BatchID != g.BatchID || v.FamilyID != certificateTaskID(member.ID, "family", certificates.CertificateType) || v.ExpectedRevision >= 1<<53-1 || v.Revision != v.ExpectedRevision+1 || body.FamilyID != "" && (body.FamilyID != v.FamilyID || body.ExpectedRevision != v.ExpectedRevision) || v.PreviousID != "" && !certificateCapacityUUID(v.PreviousID) {
		return certificateEvaluation{}, certificates.ErrRecovery
	}
	if v.PreviousID == "" && v.OldStatus != "" || v.PreviousID != "" && v.OldStatus != "valid" && v.OldStatus != "pending" && v.OldStatus != "revoked" && v.OldStatus != "held" {
		return certificateEvaluation{}, certificates.ErrRecovery
	}
	a, err := certificates.Accept(o.ID, member, f, v.Acceptance.Refs, v.Acceptance.Fence)
	if err != nil || !bytes.Equal(certificateJSON(a), certificateJSON(v.Acceptance)) || certificateCapacityResult(o, v.FamilyID, v.Revision) != nil {
		return certificateEvaluation{}, certificates.ErrRecovery
	}
	if v.IssueID == "" {
		without := v
		without.Serial, without.PublicID, without.NameRevision = "", "", 0
		without.Snapshot, without.Approval, without.Tasks = certificates.DocumentSnapshot{}, certificates.Approval{}, []certificateChild{}
		if !bytes.Equal(certificateJSON(without), in.Candidate) || a.Outcome.Status == certificates.Qualifying && (v.PreviousID == "" || body.FamilyID != "") {
			return certificateEvaluation{}, certificates.ErrRecovery
		}
		return v, nil
	}
	public, err := base64.RawURLEncoding.DecodeString(v.PublicID)
	if err != nil || len(public) != 32 || base64.RawURLEncoding.EncodeToString(public) != v.PublicID || !certificateCapacitySerial.MatchString(v.Serial) || a.Outcome.Status != certificates.Qualifying || v.IssueID != certificateTaskID(o.ID, "issue", certificates.CertificateType) || v.NameRevision == 0 || v.PreviousID != "" && body.FamilyID == "" || v.OldStatus == "valid" || v.OldStatus == "pending" || v.Approval != f.Approval || v.Approval.Validate(v.Snapshot.IssuedAt) != nil || v.Snapshot.IssuedAt.Before(o.AdmittedAt) || v.Snapshot.IssuedAt.After(o.CreatedAt) || !certificates.Text(v.Snapshot.Name, 200) || body.Name != "" && body.Name != v.Snapshot.Name {
		return certificateEvaluation{}, certificates.ErrRecovery
	}
	expected := v
	expected.Snapshot = certificates.DocumentSnapshot{SchemaVersion: 1, Kind: "certificate", DocumentID: v.IssueID, TemplateID: "lawyerbano-certificate-v1", TemplateVersion: 1, Locale: "en-IN", Serial: v.Serial, IssuedAt: v.Snapshot.IssuedAt, Name: v.Snapshot.Name, Course: f.CourseTitle, Batch: f.BatchTitle, CompletionDate: f.CompletionDate, AttendanceBasis: f.Approval.AttendanceBasis, Operator: f.Approval.Operator, Signatory: f.Approval.Signatory, ContentVersion: f.Approval.Version}
	expected.Tasks = []certificateChild{{ID: certificateTaskID(o.ID, "render", v.IssueID), Kind: "certificate_render", Body: certificateTask{FinalizationID: f.ID, EnrollmentID: member.ID, FamilyID: v.FamilyID, IssueID: v.IssueID, ExpectedRevision: v.Revision}}}
	if !bytes.Equal(in.Candidate, certificateJSON(expected)) {
		return certificateEvaluation{}, certificates.ErrRecovery
	}
	return v, nil
}

var certificateCapacitySerial = regexp.MustCompile(`^LB-C-[0-9A-F]{32}$`)

func certificateCapacityRender(o certificateOperation, in certificateIntent, v certificateEvaluation, body certificateTask) error {
	var a certificates.Artifact
	expected := certificateTask{FinalizationID: v.FinalizationID, EnrollmentID: "", FamilyID: v.FamilyID, IssueID: v.IssueID, ExpectedRevision: v.Revision}
	if v.Acceptance == nil || v.Acceptance.Outcome.Status != certificates.Qualifying || v.IssueID == "" {
		return certificates.ErrRecovery
	}
	expected.EnrollmentID = v.Acceptance.Enrollment.ID
	if body != expected || recovery.DecodeCanonical(in.Request, &a, certificates.MaxSnapshotBytes) != nil || a.Validate() != nil || a.IssueID != v.IssueID || a.OperationID != v.Acceptance.ID || a.SnapshotSHA256 != certificateHash(certificateJSON(v.Snapshot)) || a.ImageID != v.Approval.ImageID || a.ManifestSHA256 != v.Approval.ManifestSHA256 || !bytes.Equal(in.Candidate, in.Request) {
		return certificates.ErrRecovery
	}
	return certificateCapacityResult(o, v.IssueID, v.Revision)
}

func certificateCapacityResult(o certificateOperation, resource string, revision uint64) error {
	if o.State == "prepared" {
		return nil
	}
	var result certificateResult
	if recovery.DecodeCanonical(o.Result, &result, certificates.MaxSnapshotBytes) != nil {
		return certificates.ErrRecovery
	}
	if result.Error == "operation_aborted" {
		resource, revision = o.ID, 0
	}
	if result.Receipt.ResourceID != resource || result.Receipt.Revision != revision {
		return certificates.ErrRecovery
	}
	return nil
}
