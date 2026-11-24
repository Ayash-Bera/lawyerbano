package db

import (
	"bytes"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

type certificateCapacityLineage struct {
	Node         certificateCapacityNode
	Originals    []certificateOperation
	Tasks        []certificateTaskRecord
	Finalization certificates.FinalizationSnapshot
	Reservations []certificateCapacityReservation
}

type certificateCapacityReservation struct {
	OperationID string
	Artifact    certificates.Artifact
}

// This is the structural inventory entry point. Its caller must independently
// verify every retained original and must not turn local state into membership.
func certificateCapacityDomainOriginal(history certificateHistory, original certificateOperation) (certificateCapacityLineage, error) {
	var zero certificateCapacityLineage
	if history.Epoch <= 0 || original.Epoch != history.Epoch || len(history.Operations) > 500 {
		return zero, certificates.ErrRecovery
	}
	all := make(map[string]certificateOperation, len(history.Operations))
	for _, o := range history.Operations {
		if !certificateCapacityUUID(o.ID) || o.Epoch != history.Epoch {
			return zero, certificates.ErrRecovery
		}
		if _, found := all[o.ID]; found {
			return zero, certificates.ErrRecovery
		}
		o.Hash, o.Intent, o.Result = bytes.Clone(o.Hash), bytes.Clone(o.Intent), bytes.Clone(o.Result)
		all[o.ID] = o
	}
	if !sameRecoveryHistory(all[original.ID], original) {
		return zero, certificates.ErrRecovery
	}
	used := map[string]certificateOperation{original.ID: all[original.ID]}
	accepted := func(id string) (certificateOperation, error) {
		o, found := all[id]
		if !found || o.State != "confirmed" {
			return certificateOperation{}, certificates.ErrRecovery
		}
		if _, err := certificateConfirmedCandidate(o); err != nil {
			return certificateOperation{}, err
		}
		used[id] = o
		return o, nil
	}
	ref, err := decodeCertificateCommandCapacityUse(original)
	if err != nil || ref.Component != "domain" {
		return zero, certificates.ErrRecovery
	}
	root, err := accepted(ref.RootID)
	if err != nil {
		return zero, err
	}
	g, node, _, err := certificateCapacityNodeBinding(root, original)
	if err != nil {
		return zero, err
	}
	final, err := accepted(g.FinalizationID)
	if err != nil || final.Kind != "finalize" || final.BatchID != root.BatchID {
		return zero, certificates.ErrRecovery
	}
	finalIntent, err := certificateConfirmedCandidate(final)
	var f certificates.FinalizationSnapshot
	if err != nil || recovery.DecodeCanonical(finalIntent.Candidate, &f, certificates.MaxSnapshotBytes) != nil || f.ID != g.FinalizationID || f.BatchID != root.BatchID {
		return zero, certificates.ErrRecovery
	}
	f.Journal = attendance.JournalRef{OperationID: final.ID, IntentSHA256: certificateHash(final.Intent), ReceiptSHA256: certificateHash(certificateReceipt(final)), SourceEpoch: final.Epoch}
	out := certificateCapacityLineage{Node: node, Finalization: f, Tasks: []certificateTaskRecord{}, Reservations: []certificateCapacityReservation{}}
	seen := map[string]bool{}
	for current := original; current.ID != root.ID; {
		if seen[current.ID] || len(seen) >= len(g.Nodes) {
			return zero, certificates.ErrRecovery
		}
		seen[current.ID] = true
		_, currentNode, in, err := certificateCapacityNodeBinding(root, current)
		if err != nil {
			return zero, err
		}
		task := certificateTaskRecord{ID: current.TaskID, ActorID: root.ActorID, BatchID: root.BatchID, AdmittedAt: root.AdmittedAt, AdmissionUntil: root.AdmissionUntil}
		switch current.Kind {
		case "evaluate":
			task.Kind = "certificate_evaluate"
			if recovery.DecodeCanonical(in.Request, &task.Body, certificates.MaxSnapshotBytes) != nil {
				return zero, certificates.ErrRecovery
			}
			allocation, err := certificateCapacityEvaluation(g, current, in, f)
			if err != nil {
				return zero, err
			}
			if g.Kind != "finalize" {
				rootIntent, err := certificateConfirmedCandidate(root)
				var correction certificateCorrection
				if err != nil || recovery.DecodeCanonical(rootIntent.Candidate, &correction, certificates.MaxSnapshotBytes) != nil {
					return zero, certificates.ErrRecovery
				}
				status := correction.Status
				if status == "valid" || status == "pending" {
					status = "revoked"
				}
				if allocation.PreviousID != correction.IssueID || allocation.OldStatus != status {
					return zero, certificates.ErrRecovery
				}
			}
			task.Source, err = certificateCapacityEvaluationSource(g, current.TaskID, task.Body)
			if err != nil {
				return zero, err
			}
		case "render_reserve", "render":
			task.Kind = "certificate_render"
			binding := currentNode.Binding.AllocatedArtifact
			if binding == nil {
				return zero, certificates.ErrRecovery
			}
			task.Source = binding.EvaluationOperationID
			source, err := accepted(task.Source)
			if err != nil {
				return zero, err
			}
			_, _, sourceIntent, err := certificateCapacityNodeBinding(root, source)
			if err != nil {
				return zero, err
			}
			allocation, err := certificateCapacityEvaluation(g, source, sourceIntent, f)
			if err != nil || allocation.Acceptance == nil {
				return zero, certificates.ErrRecovery
			}
			task.Body = certificateTask{FinalizationID: g.FinalizationID, EnrollmentID: allocation.Acceptance.Enrollment.ID, FamilyID: allocation.FamilyID, IssueID: allocation.IssueID, ExpectedRevision: allocation.Revision}
			if task.ID != certificateTaskID(source.ID, "render", allocation.IssueID) || certificateCapacityRender(current, in, allocation, task.Body) != nil {
				return zero, certificates.ErrRecovery
			}
			if current.Kind == "render" {
				reservation, err := accepted(certificateTaskID(task.ID, "operation", "render_reserve"))
				if err != nil {
					return zero, err
				}
				_, _, reserved, err := certificateCapacityNodeBinding(root, reservation)
				if err != nil || reservation.TaskID != current.TaskID || !bytes.Equal(reserved.Request, in.Request) || certificateCapacityRender(reservation, reserved, allocation, task.Body) != nil {
					return zero, certificates.ErrRecovery
				}
				var artifact certificates.Artifact
				if recovery.DecodeCanonical(reserved.Request, &artifact, certificates.MaxSnapshotBytes) != nil {
					return zero, certificates.ErrRecovery
				}
				out.Reservations = append(out.Reservations, certificateCapacityReservation{reservation.ID, artifact})
			}
		default:
			return zero, certificates.ErrRecovery
		}
		task.Raw = certificateJSON(task.Body)
		source, err := accepted(task.Source)
		if err != nil {
			return zero, err
		}
		if source.ID != root.ID {
			var parentIntent certificateIntent
			var parent certificateEvaluation
			if source.Kind != "evaluate" || recovery.DecodeCanonical(source.Intent, &parentIntent, certificates.MaxSnapshotBytes) != nil || recovery.DecodeCanonical(parentIntent.Candidate, &parent, certificates.MaxSnapshotBytes) != nil {
				return zero, certificates.ErrRecovery
			}
			matches := 0
			for _, child := range parent.Tasks {
				if child.ID == task.ID && child.Kind == task.Kind && child.Body == task.Body {
					matches++
				}
			}
			if matches != 1 {
				return zero, certificates.ErrRecovery
			}
		}
		out.Tasks = append(out.Tasks, task)
		current = source
	}
	for _, o := range used {
		out.Originals = append(out.Originals, o)
	}
	sort.Slice(out.Originals, func(i, j int) bool { return out.Originals[i].ID < out.Originals[j].ID })
	sort.Slice(out.Tasks, func(i, j int) bool { return out.Tasks[i].ID < out.Tasks[j].ID })
	return out, nil
}

func certificateCapacityEvaluationSource(g certificateCapacityGraph, taskID string, body certificateTask) (string, error) {
	if g.Kind != "finalize" {
		if (g.Kind == "reissue" || g.Kind == "correct_name") && taskID == certificateTaskID(g.RootOperationID, "replacement", body.FamilyID) {
			return g.RootOperationID, nil
		}
		return "", certificates.ErrRecovery
	}
	index := -1
	for i, e := range g.Enrollments {
		if body.EnrollmentID == e.ID || body.EnrollmentID == "" && body.After == e.ID {
			index = i
			break
		}
	}
	page := 0
	if body.EnrollmentID == "" {
		if body.After == "" {
			if taskID == g.RootOperationID {
				return g.RootOperationID, nil
			}
			return "", certificates.ErrRecovery
		}
		if index < 0 || (index+1)%20 != 0 || index+1 >= len(g.Enrollments) || taskID != certificateTaskID(g.FinalizationID, "page", body.After) {
			return "", certificates.ErrRecovery
		}
		page = index / 20
	} else {
		if index < 0 || taskID != certificateTaskID(g.FinalizationID, "enrollment", body.EnrollmentID) {
			return "", certificates.ErrRecovery
		}
		page = index / 20
	}
	parent := g.RootOperationID
	if page > 0 {
		parent = certificateTaskID(g.FinalizationID, "page", g.Enrollments[page*20-1].ID)
	}
	return certificateTaskID(parent, "operation", "evaluate"), nil
}
