package db

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type certificateTerminalOperation struct {
	ID            string `json:"operation_id"`
	IntentSHA256  string `json:"intent_sha256"`
	ReceiptSHA256 string `json:"receipt_sha256"`
}
type certificateTerminal struct {
	Version    int                            `json:"version"`
	RootID     string                         `json:"root_id"`
	CloseID    string                         `json:"close_id,omitempty"`
	Operations []certificateTerminalOperation `json:"operations"`
	Unused     []certificateTerminalUnused    `json:"unused"`
}
type certificateTerminalUnused struct {
	NodeID   string `json:"node_id"`
	Reason   string `json:"reason"`
	SourceID string `json:"source_id"`
}

func certificateCountedRootGraph(o certificateOperation) (certificateCapacityGraph, error) {
	in, err := decodeCertificateCommandIntent(o)
	if err != nil || o.State != "confirmed" || in.CapacityGraph == nil {
		return certificateCapacityGraph{}, certificates.ErrRecovery
	}
	return *in.CapacityGraph, nil
}

func certificateTerminalInventory(h certificateHistory, root certificateOperation, at time.Time) (certificateTerminal, error) {
	out := certificateTerminal{Version: 1, RootID: root.ID, Operations: []certificateTerminalOperation{}, Unused: []certificateTerminalUnused{}}
	g, err := certificateCountedRootGraph(root)
	if err != nil {
		return out, err
	}
	all := map[string]certificateOperation{}
	for _, o := range h.Operations {
		all[o.ID] = o
	}
	for _, node := range g.Nodes {
		if node.Component != "domain" {
			continue
		}
		o, exists := all[node.OriginalID]
		if !exists {
			unused, err := certificateUnusedNode(g, all, node, at)
			if err != nil {
				return out, err
			}
			out.Unused = append(out.Unused, unused)
			continue
		}
		if o.State != "confirmed" {
			return out, certificates.ErrConflict
		}
		if o.ID != root.ID {
			if _, err := certificateCapacityDomainOriginal(h, o); err != nil {
				return out, err
			}
		}
		out.Operations = append(out.Operations, certificateTerminalOperation{ID: o.ID, IntentSHA256: certificateHash(o.Intent), ReceiptSHA256: certificateHash(certificateReceipt(o))})
	}
	sort.Slice(out.Operations, func(i, j int) bool { return out.Operations[i].ID < out.Operations[j].ID })
	sort.Slice(out.Unused, func(i, j int) bool { return out.Unused[i].NodeID < out.Unused[j].NodeID })
	return out, nil
}

func certificateCountedTaskBody(g certificateCapacityGraph, node certificateCapacityNode) (certificateTask, error) {
	if node.Kind != "evaluate" {
		return certificateTask{}, certificates.ErrRecovery
	}
	if g.Kind != "finalize" {
		return certificateTask{}, certificates.ErrRecovery
	}
	if node.TaskID == g.RootOperationID {
		return certificateTask{FinalizationID: g.FinalizationID}, nil
	}
	for i, e := range g.Enrollments {
		if node.TaskID == certificateTaskID(g.FinalizationID, "enrollment", e.ID) {
			return certificateTask{FinalizationID: g.FinalizationID, EnrollmentID: e.ID}, nil
		}
		if (i+1)%20 == 0 && i+1 < len(g.Enrollments) && node.TaskID == certificateTaskID(g.FinalizationID, "page", e.ID) {
			return certificateTask{FinalizationID: g.FinalizationID, After: e.ID}, nil
		}
	}
	return certificateTask{}, certificates.ErrRecovery
}

func certificateUnusedNode(g certificateCapacityGraph, all map[string]certificateOperation, node certificateCapacityNode, at time.Time) (certificateTerminalUnused, error) {
	out := certificateTerminalUnused{NodeID: node.OriginalID}
	root := all[g.RootOperationID]
	byID := map[string]certificateCapacityNode{}
	for _, n := range g.Nodes {
		byID[n.OriginalID] = n
	}
	current := node
	for steps := 0; steps < len(g.Nodes); steps++ {
		source := g.RootOperationID
		if current.Kind == "evaluate" && g.Kind == "finalize" {
			body, err := certificateCountedTaskBody(g, current)
			if err != nil {
				return out, err
			}
			source, err = certificateCapacityEvaluationSource(g, current.TaskID, body)
			if err != nil {
				return out, err
			}
		} else if current.Binding.AllocatedArtifact != nil {
			source = current.Binding.AllocatedArtifact.EvaluationOperationID
		}
		if current.Kind == "render" {
			reserve := certificateTaskID(current.TaskID, "operation", "render_reserve")
			if o, ok := all[reserve]; ok {
				var result certificateResult
				if certificateDecode(o.Result, &result) != nil {
					return out, certificates.ErrRecovery
				}
				if o.State == "confirmed" && result.Error == "operation_aborted" {
					out.Reason, out.SourceID = "parent_aborted", reserve
					return out, nil
				}
			}
		}
		if o, ok := all[source]; ok {
			if o.State != "confirmed" {
				return out, certificates.ErrConflict
			}
			var in certificateIntent
			var result certificateResult
			if certificateDecode(o.Intent, &in) != nil || certificateDecode(o.Result, &result) != nil {
				return out, certificates.ErrRecovery
			}
			if result.Error == "operation_aborted" {
				out.Reason, out.SourceID = "parent_aborted", source
				return out, nil
			}
			if o.Kind == "evaluate" && current.Binding.AllocatedArtifact != nil {
				var allocation certificateEvaluation
				if certificateDecode(in.Candidate, &allocation) != nil {
					return out, certificates.ErrRecovery
				}
				if allocation.IssueID == "" {
					out.Reason, out.SourceID = "no_artifact", source
					return out, nil
				}
			}
			break
		}
		next, ok := byID[source]
		if !ok || source == current.OriginalID {
			return out, certificates.ErrRecovery
		}
		current = next
	}
	if !at.Before(root.AdmissionUntil) {
		out.Reason, out.SourceID = "admission_elapsed", root.ID
		return out, nil
	}
	return out, certificates.ErrConflict
}

func (s *CertificateStore) checkCertificateTerminalTasksAt(ctx context.Context, tx pgx.Tx, h certificateHistory, root certificateOperation) error {
	return s.checkCertificateTaskInventoryAt(ctx, tx, h, root, true)
}

func (s *CertificateStore) checkCertificateTaskInventoryAt(ctx context.Context, tx pgx.Tx, h certificateHistory, root certificateOperation, terminal bool) error {
	g, err := certificateCountedRootGraph(root)
	if err != nil {
		return err
	}
	now, err := certificateTime(ctx, tx)
	if err != nil {
		return err
	}
	expected := map[string]certificateTaskRecord{}
	for _, o := range h.Operations {
		var in certificateIntent
		var result certificateResult
		if certificateDecode(o.Intent, &in) != nil {
			return certificates.ErrRecovery
		}
		if o.ID != root.ID && (in.CapacityV2 == nil || in.CapacityV2.RootID != root.ID || in.CapacityV2.Component != "domain") {
			continue
		}
		if o.State != "confirmed" || certificateDecode(o.Result, &result) != nil {
			return certificates.ErrRecovery
		}
		if result.Error != "" {
			continue
		}
		var children []certificateChild
		if o.ID == root.ID {
			if g.Kind == "finalize" {
				children = []certificateChild{{ID: root.ID, Kind: "certificate_evaluate", Body: certificateTask{FinalizationID: root.ID}}}
			} else if g.Kind != "revoke" {
				var change certificates.Change
				var correction certificateCorrection
				if certificateDecode(in.Request, &change) != nil || certificateDecode(in.Candidate, &correction) != nil || len(g.Enrollments) != 1 {
					return certificates.ErrRecovery
				}
				children = []certificateChild{{ID: certificateTaskID(root.ID, "replacement", change.FamilyID), Kind: "certificate_evaluate", Body: certificateTask{FinalizationID: g.FinalizationID, EnrollmentID: g.Enrollments[0].ID, FamilyID: change.FamilyID, Name: change.Name, ExpectedRevision: correction.Revision + 1}}}
			}
		} else if o.Kind == "evaluate" {
			var v certificateEvaluation
			if certificateDecode(in.Candidate, &v) != nil {
				return certificates.ErrRecovery
			}
			children = v.Tasks
		}
		for _, child := range children {
			if _, ok := expected[child.ID]; ok {
				return certificates.ErrRecovery
			}
			expected[child.ID] = certificateTaskRecord{ID: child.ID, Source: o.ID, ActorID: root.ActorID, BatchID: root.BatchID, Kind: child.Kind, Body: child.Body, Raw: certificateJSON(child.Body), AdmittedAt: root.AdmittedAt, AdmissionUntil: root.AdmissionUntil}
		}
	}
	rows, err := tx.Query(ctx, `SELECT t.id FROM app.certificate_tasks t JOIN app.certificate_capacity_charges c ON c.operation_id=t.source_operation WHERE c.root_operation_id=$1 ORDER BY t.id LIMIT 501`, root.ID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(ids) != len(expected) {
		return certificates.ErrRecovery
	}
	for _, id := range ids {
		want, ok := expected[id]
		if !ok {
			return certificates.ErrRecovery
		}
		actual, err := loadCertificateTask(ctx, tx, id)
		if err != nil {
			return err
		}
		if actual.Source != want.Source || actual.ActorID != want.ActorID || actual.BatchID != want.BatchID || actual.Kind != want.Kind || !bytes.Equal(actual.Raw, want.Raw) || !actual.AdmittedAt.Equal(want.AdmittedAt) || !actual.AdmissionUntil.Equal(want.AdmissionUntil) {
			return certificates.ErrRecovery
		}
		if terminal && actual.State != "complete" && actual.State != "exhausted" && now.Before(actual.AdmissionUntil) {
			return certificates.ErrConflict
		}
	}
	return nil
}

func validateCertificateTerminalOriginal(h certificateHistory, o certificateOperation) error {
	in, err := decodeCertificateCommandIntent(o)
	if err != nil || in.CapacityV2 == nil {
		return certificates.ErrRecovery
	}
	ref := in.CapacityV2
	var root, close certificateOperation
	for _, v := range h.Operations {
		if v.ID == ref.RootID {
			root = v
		}
		if v.ID == certificateTaskID(ref.RootID, "operation", "command_close") {
			close = v
		}
	}
	var rootIntent certificateIntent
	if certificateDecode(root.Intent, &rootIntent) != nil || rootIntent.Authority != in.Authority || root.ActorID != o.ActorID || root.BatchID != o.BatchID || root.Epoch != o.Epoch || ref.RootIntentSHA256 != certificateHash(root.Intent) || ref.RootReceiptSHA256 != certificateHash(certificateReceipt(root)) {
		return certificates.ErrRecovery
	}
	expected, err := certificateTerminalInventory(h, root, o.CreatedAt)
	if err != nil {
		return err
	}
	switch o.Kind {
	case "command_close":
		if o.ID != certificateTaskID(root.ID, "operation", "command_close") || ref.Component != "domain_completion" {
			return certificates.ErrRecovery
		}
	case "command_fence":
		if o.ID != certificateTaskID(root.ID, "operation", "command_fence") || ref.Component != "arrival_fence" || close.State != "confirmed" {
			return certificates.ErrRecovery
		}
		if err := validateCertificateTerminalOriginal(h, close); err != nil {
			return err
		}
		expected.CloseID = close.ID
	default:
		return certificates.ErrRecovery
	}
	if !bytes.Equal(in.Request, certificateJSON(expected)) || !bytes.Equal(in.Candidate, in.Request) {
		return certificates.ErrRecovery
	}
	if o.State != "prepared" {
		var result certificateResult
		if certificateDecode(o.Result, &result) != nil || result.Error != "" || result.Receipt.ResourceID != root.ID || result.Receipt.Revision != uint64(rootIntent.CapacityGraph.ChannelGeneration) {
			return certificates.ErrRecovery
		}
	}
	return nil
}

func (s *CertificateStore) settleCountedConfirmationAt(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) error {
	if o.Kind != "command_close" && o.Kind != "command_fence" {
		return nil
	}
	if in.CapacityV2 == nil {
		return certificates.ErrRecovery
	}
	if o.Kind == "command_close" {
		if _, err := tx.Exec(ctx, "SELECT app.exhaust_expired_certificate_command_tasks($1)", in.CapacityV2.RootID); err != nil {
			return err
		}
	}
	state, remaining := "closed", 1
	previous := "open"
	if o.Kind == "command_fence" {
		state, remaining, previous = "fenced", 0, "closed"
	}
	tag, err := tx.Exec(ctx, `UPDATE app.certificate_capacity_reservations SET state=$2,reserved_operations=$3,reserved_receipts=$3*2 WHERE root_operation_id=$1 AND state=$4`, in.CapacityV2.RootID, state, remaining, previous)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return certificates.ErrConflict
	}
	tag, err = tx.Exec(ctx, `UPDATE app.certificate_command_channels SET state=$2 WHERE root_operation_id=$1 AND state=$3`, in.CapacityV2.RootID, state, previous)
	if err == nil && tag.RowsAffected() != 1 {
		return certificates.ErrConflict
	}
	return err
}

func (s *CertificateStore) closeCertificateCommands(ctx context.Context) error {
	if !s.counted {
		return nil
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return err
	}
	for _, r := range p.History.Counted.Reservations {
		if r.State == "fenced" {
			continue
		}
		var root certificateOperation
		for _, o := range p.History.Operations {
			if o.ID == r.RootID {
				root = o
			}
		}
		if root.State != "confirmed" {
			continue
		}
		kind := "command_close"
		if r.State == "closed" {
			kind = "command_fence"
		}
		if err := s.finishCertificateCommand(ctx, root, kind); err != nil {
			if errors.Is(err, certificates.ErrConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return nil
}

func (s *CertificateStore) finishCertificateCommand(ctx context.Context, root certificateOperation, kind string) error {
	own := certificateTaskID(root.ID, "operation", kind)
	p, err := s.proof(ctx, own, "")
	if err != nil {
		return err
	}
	now, err := withCertificateTx(ctx, s.pool, certificateTime)
	if err != nil {
		return err
	}
	inventory, err := certificateTerminalInventory(p.History, root, now)
	if err != nil {
		return err
	}
	if kind == "command_fence" {
		inventory.CloseID = certificateTaskID(root.ID, "operation", "command_close")
	}
	var original certificateIntent
	if certificateDecode(root.Intent, &original) != nil {
		return certificates.ErrRecovery
	}
	authorize := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := s.background(ctx, tx, original.Authority); err != nil {
			return original.Authority, err
		}
		return original.Authority, s.checkCertificateTerminalTasksAt(ctx, tx, p.History, root)
	}
	build := func(ctx context.Context, tx pgx.Tx) (any, error) {
		current, err := certificateHistoryAt(ctx, tx)
		if err != nil {
			return nil, err
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		expected, err := certificateTerminalInventory(current, root, now)
		if err != nil {
			return nil, err
		}
		if kind == "command_fence" {
			expected.CloseID = inventory.CloseID
		}
		if !bytes.Equal(certificateJSON(expected), certificateJSON(inventory)) {
			return nil, certificates.ErrConflict
		}
		return expected, nil
	}
	apply := func(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) (certificateResult, error) {
		return certificateResult{Receipt: certificates.Receipt{OperationID: o.ID, ResourceID: root.ID, Revision: original.CapacityGraph.ChannelGeneration, State: "confirmed"}, Data: in.Candidate}, nil
	}
	ctx = context.WithValue(ctx, certificateCountedKey{}, &certificateCountedCommand{terminalRoot: &root})
	_, err = s.critical(ctx, certificateCommand{ID: own, Kind: kind, ActorID: root.ActorID, BatchID: root.BatchID, Request: inventory, Replay: authorize}, authorize, build, nil, apply, nil)
	return err
}

func (s *CertificateStore) settleAppliedCertificate(ctx context.Context, id string) error {
	p, err := s.proof(ctx, id, "")
	if err != nil {
		return err
	}
	var o certificateOperation
	for _, candidate := range p.History.Operations {
		if candidate.ID == id {
			o = candidate
		}
	}
	var in certificateIntent
	var result certificateResult
	if o.State != "applied" || certificateDecode(o.Intent, &in) != nil || certificateDecode(o.Result, &result) != nil || result.Error != "" || !bytes.Equal(result.Data, in.Candidate) {
		return certificates.ErrRecovery
	}
	check, anchors, err := s.appliedCertificateAuthority(ctx, o, in)
	if err != nil {
		return err
	}
	ctx = certificateFenceContext(ctx, check)
	for _, evidence := range []recovery.Evidence{
		{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "intent", Body: o.Intent},
		{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "applied", Body: certificateReceipt(o)},
	} {
		if err = withCertificateTxErr(certificateFinalContext(ctx, check), s.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.lockProof(ctx, tx, p, append([]string{o.ActorID}, anchors...)...); err != nil {
				return err
			}
			if err := check(ctx, tx); err != nil {
				return err
			}
			return s.checkProof(ctx, tx, p)
		}); err != nil {
			return err
		}
		if err = s.journal.Record(ctx, evidence); err != nil {
			return certificates.ErrRecovery
		}
	}
	p, err = s.proof(ctx, id, "applied")
	if err != nil {
		return err
	}
	return withCertificateTxErr(certificateFinalContext(ctx, check), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockProof(ctx, tx, p, append([]string{o.ActorID}, anchors...)...); err != nil {
			return err
		}
		if err := check(ctx, tx); err != nil {
			return err
		}
		current, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", o.ID))
		if err != nil {
			return err
		}
		if !sameRecoveryHistory(current, o) {
			return certificates.ErrRecovery
		}
		if err = s.confirmAppliedCertificateAt(ctx, tx, o, in); err != nil {
			return err
		}
		if err = check(ctx, tx); err != nil {
			return err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return err
		}
		if s.counted {
			if err = s.settleCountedConfirmationAt(ctx, tx, o, in); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, "UPDATE app.certificate_operations SET state='confirmed' WHERE id=$1 AND state='applied'", o.ID); err != nil {
			return err
		}
		return certificateBump(ctx, tx)
	})
}

func (s *CertificateStore) appliedCertificateAuthority(ctx context.Context, o certificateOperation, in certificateIntent) (func(context.Context, pgx.Tx) error, []string, error) {
	base := func(ctx context.Context, tx pgx.Tx) error { return s.background(ctx, tx, in.Authority) }
	var fence attendance.CurrentFence
	var finalization certificates.FinalizationSnapshot
	var allocation certificateEvaluation
	var anchors []string
	switch o.Kind {
	case "finalize":
		if certificateDecode(in.Candidate, &finalization) != nil {
			return nil, nil, certificates.ErrRecovery
		}
		fence = finalization.Fence
	case "evaluate":
		if certificateDecode(in.Candidate, &allocation) != nil {
			return nil, nil, certificates.ErrRecovery
		}
		var err error
		finalization, err = withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.FinalizationSnapshot, error) {
			return loadCertificateFinalization(ctx, tx, allocation.FinalizationID)
		})
		if err != nil {
			return nil, nil, err
		}
		fence = finalization.Fence
		if allocation.Acceptance != nil {
			fence = allocation.Acceptance.Fence
			anchors = append(anchors, allocation.Acceptance.Enrollment.StudentID)
			for _, ref := range allocation.Acceptance.Refs {
				resolved, err := s.attendance.ResolveFinalAttendance(ctx, ref)
				if err != nil || resolved != ref {
					return nil, nil, certificates.ErrRecovery
				}
			}
		}
	case "render_reserve", "render":
		p, err := s.renderProof(ctx, jobs.Message{OperationKey: o.TaskID})
		if err != nil {
			return nil, nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) error { return s.renderCurrent(ctx, tx, p) }, []string{p.Allocation.Acceptance.Enrollment.StudentID}, nil
	case "revoke", "reissue", "correct_name":
		var correction certificateCorrection
		if certificateDecode(in.Candidate, &correction) != nil {
			return nil, nil, certificates.ErrRecovery
		}
		return base, []string{correction.StudentID}, nil
	case "command_close", "command_fence":
		if in.CapacityV2 == nil {
			return nil, nil, certificates.ErrRecovery
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			if err := base(ctx, tx); err != nil {
				return err
			}
			h, err := certificateHistoryAt(ctx, tx)
			if err != nil {
				return err
			}
			var root certificateOperation
			for _, candidate := range h.Operations {
				if candidate.ID == in.CapacityV2.RootID {
					root = candidate
				}
			}
			if err = validateCertificateTerminalOriginal(h, o); err != nil {
				return err
			}
			return s.checkCertificateTerminalTasksAt(ctx, tx, h, root)
		}, nil, nil
	default:
		return nil, nil, certificates.ErrRecovery
	}
	if s.attendance == nil {
		return nil, nil, certificates.ErrUnavailable
	}
	check, err := s.attendance.PrepareCertificateFence(ctx, fence)
	if err != nil || check == nil {
		return nil, nil, certificates.ErrRecovery
	}
	var finance financialHistory
	if o.Kind == "evaluate" {
		finance, err = s.payments.verifiedHistory(ctx)
		if err != nil {
			return nil, nil, err
		}
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := base(ctx, tx); err != nil {
			return err
		}
		if err := check(ctx, tx); err != nil {
			return err
		}
		if o.Kind == "evaluate" {
			if err := learningFinanceCurrent(ctx, tx, finance); err != nil {
				return err
			}
			if err := checkCertificateCurriculum(ctx, tx, finalization); err != nil {
				return err
			}
			if err := certificateIdentityCurrent(ctx, tx, allocation); err != nil {
				return err
			}
		}
		return nil
	}, anchors, nil
}

func (s *CertificateStore) confirmAppliedCertificateAt(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) error {
	switch o.Kind {
	case "finalize":
		var f certificates.FinalizationSnapshot
		if certificateDecode(in.Candidate, &f) != nil {
			return certificates.ErrRecovery
		}
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT snapshot FROM app.certificate_finalizations WHERE id=$1", o.ID).Scan(&body); err != nil {
			return err
		}
		if !bytes.Equal(body, in.Candidate) {
			return certificates.ErrRecovery
		}
		tag, err := tx.Exec(ctx, `UPDATE app.certificate_curricula SET head_id=$2,revision=$3,pending_operation=NULL WHERE batch_id=$1 AND pending_operation=$2 AND revision=$3-1`, o.BatchID, o.ID, f.Revision)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return certificates.ErrConflict
		}
		return insertCertificateTask(ctx, tx, o.ID, o.ID, o.ActorID, o.BatchID, "certificate_evaluate", certificateTask{FinalizationID: o.ID})
	case "evaluate":
		var v certificateEvaluation
		if certificateDecode(in.Candidate, &v) != nil {
			return certificates.ErrRecovery
		}
		if v.Acceptance != nil {
			var body []byte
			if err := tx.QueryRow(ctx, "SELECT body FROM app.certificate_acceptances WHERE id=$1", o.ID).Scan(&body); err != nil {
				return err
			}
			if !bytes.Equal(body, certificateJSON(v.Acceptance)) {
				return certificates.ErrRecovery
			}
			if v.IssueID != "" {
				if err := tx.QueryRow(ctx, "SELECT snapshot FROM app.certificate_issues WHERE id=$1 AND operation_id=$2", v.IssueID, o.ID).Scan(&body); err != nil {
					return err
				}
				if !bytes.Equal(body, certificateJSON(v.Snapshot)) {
					return certificates.ErrRecovery
				}
			}
			if v.Acceptance.Outcome.Status == certificates.NotQualifying && v.OldStatus == "valid" {
				if err := certificateSetStatus(ctx, tx, v.PreviousID, v.FamilyID, o.ID, "revoked", "eligibility_changed", v.FinalizationID); err != nil {
					return err
				}
				if err := certificateNotification(ctx, tx, v.PreviousID, o.ID, v.Acceptance.Enrollment.StudentID, "revoked"); err != nil {
					return err
				}
			}
			head := v.PreviousID
			if v.IssueID != "" {
				head = v.IssueID
			}
			tag, err := tx.Exec(ctx, `UPDATE app.certificate_families SET revision=$2,head_id=nullif($3,'')::uuid,pending_operation=NULL WHERE id=$1 AND revision=$4 AND pending_operation=$5`, v.FamilyID, v.Revision, head, v.ExpectedRevision, o.ID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return certificates.ErrConflict
			}
		}
		for _, child := range v.Tasks {
			if err := insertCertificateTask(ctx, tx, child.ID, o.ID, o.ActorID, o.BatchID, child.Kind, child.Body); err != nil {
				return err
			}
		}
		return nil
	case "revoke", "reissue", "correct_name":
		var v certificateCorrection
		var c certificates.Change
		if certificateDecode(in.Candidate, &v) != nil || certificateDecode(in.Request, &c) != nil {
			return certificates.ErrRecovery
		}
		if v.Status == "valid" || v.Status == "pending" {
			var status, operation string
			if err := tx.QueryRow(ctx, `SELECT h.status,h.operation_id FROM app.certificate_status s JOIN app.certificate_status_history h ON h.id=s.history_id WHERE s.issue_id=$1`, v.IssueID).Scan(&status, &operation); err != nil {
				return err
			}
			if status != "revoked" || operation != o.ID {
				return certificates.ErrRecovery
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE app.certificate_families SET revision=revision+1,pending_operation=NULL WHERE id=$1 AND revision=$2 AND pending_operation=$3`, v.FamilyID, v.Revision, o.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return certificates.ErrConflict
		}
		if v.Status == "valid" || v.Status == "pending" {
			if err = certificateNotification(ctx, tx, v.IssueID, o.ID, v.StudentID, "revoked"); err != nil {
				return err
			}
		}
		if c.Kind != "revoke" {
			var order string
			if err = tx.QueryRow(ctx, "SELECT order_id FROM app.certificate_families WHERE id=$1", v.FamilyID).Scan(&order); err != nil {
				return err
			}
			return insertCertificateTask(ctx, tx, certificateTaskID(o.ID, "replacement", v.FamilyID), o.ID, o.ActorID, o.BatchID, "certificate_evaluate", certificateTask{FinalizationID: v.FinalizationID, EnrollmentID: order, FamilyID: v.FamilyID, Name: c.Name, ExpectedRevision: v.Revision + 1})
		}
		return nil
	case "render_reserve", "render":
		var a certificates.Artifact
		if certificateDecode(in.Candidate, &a) != nil || a.Validate() != nil {
			return certificates.ErrRecovery
		}
		if o.Kind == "render_reserve" {
			_, err := tx.Exec(ctx, "INSERT INTO app.certificate_render_digests(issue_id,operation_id,artifact) VALUES($1,$2,$3)", a.IssueID, o.ID, in.Candidate)
			return err
		}
		var digest []byte
		if err := tx.QueryRow(ctx, `SELECT d.artifact FROM app.certificate_render_digests d JOIN app.certificate_operations o ON o.id=d.operation_id WHERE d.issue_id=$1 AND o.state='confirmed'`, a.IssueID).Scan(&digest); err != nil {
			return err
		}
		if !bytes.Equal(digest, in.Candidate) {
			return certificates.ErrRecovery
		}
		source, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", a.OperationID))
		if err != nil {
			return err
		}
		sourceIntent, err := certificateConfirmedCandidate(source)
		var v certificateEvaluation
		if err != nil || certificateDecode(sourceIntent.Candidate, &v) != nil || v.Acceptance == nil {
			return certificates.ErrRecovery
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.certificate_artifacts(issue_id,operation_id,body,body_hash) VALUES($1,$2,$3,$4)", a.IssueID, o.ID, in.Candidate, hashBytes(in.Candidate)); err != nil {
			return err
		}
		if v.PreviousID != "" {
			if err = certificateSetStatus(ctx, tx, v.PreviousID, v.FamilyID, o.ID, "replaced", "replacement_issued", v.IssueID); err != nil {
				return err
			}
			if err = certificateNotification(ctx, tx, v.PreviousID, o.ID, v.Acceptance.Enrollment.StudentID, "replaced"); err != nil {
				return err
			}
		}
		if err = certificateSetStatus(ctx, tx, v.IssueID, v.FamilyID, o.ID, "valid", "", v.FinalizationID); err != nil {
			return err
		}
		return certificateNotification(ctx, tx, v.IssueID, o.ID, v.Acceptance.Enrollment.StudentID, "issued")
	case "command_close", "command_fence":
		return nil
	}
	return certificates.ErrRecovery
}
