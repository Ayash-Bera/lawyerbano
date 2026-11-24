package db

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/jackc/pgx/v5"
)

type certificateCapacityNodeFixture struct {
	history certificateHistory
	root    certificateOperation
	graph   certificateCapacityGraph
	final   certificates.FinalizationSnapshot
	pages   []certificateOperation
	leaf    certificateOperation
	reserve certificateOperation
	render  certificateOperation
}

func certificateCapacityNodeTestFixture(t *testing.T, members int, kind string) certificateCapacityNodeFixture {
	t.Helper()
	input := certificateGraphFixture(members)
	root := certificateCommandIntentFixture(t, "finalize")
	var in certificateIntent
	if certificateDecode(root.Intent, &in) != nil {
		t.Fatal("root fixture")
	}
	journal := attendance.JournalRef{OperationID: "90000000-0000-4000-8000-000000000001", IntentSHA256: strings.Repeat("a", 64), ReceiptSHA256: strings.Repeat("b", 64), SourceEpoch: 1}
	class := attendance.ClassDisposition{Kind: attendance.DispositionHeld, BatchID: root.BatchID, LogicalClassID: "70000000-0000-4000-8000-000000000001", ClassID: "80000000-0000-4000-8000-000000000001", ClassRevision: 1, SourceManifestSHA256: strings.Repeat("c", 64), Journal: journal}
	approval := certificates.Approval{Version: "TEST ONLY", Operator: "TEST ONLY", Signatory: "TEST ONLY", AttendanceBasis: "TEST ONLY", CompletionConvention: "approved_calendar_date", ImageID: "sha256:" + strings.Repeat("d", 64), ManifestSHA256: strings.Repeat("e", 64), RetentionPolicy: "TEST ONLY", RecordUntil: root.CreatedAt.Add(24 * time.Hour), DocumentUntil: root.CreatedAt.Add(12 * time.Hour), PublicUntil: root.CreatedAt.Add(12 * time.Hour)}
	f := certificates.FinalizationSnapshot{ID: root.ID, BatchID: root.BatchID, CourseID: "60000000-0000-4000-8000-000000000001", CourseTitle: "TEST ONLY Course", BatchTitle: "TEST ONLY Batch", Revision: 1, Classes: []attendance.ClassDisposition{class}, ActorID: root.ActorID, AuthorityRevision: 1, FinalizedAt: root.CreatedAt, CompletionDate: input.Change.CompletionDate, Approval: approval}
	var err error
	f.CurriculumSHA256, err = certificates.CurriculumHash(f.BatchID, f.Classes)
	if err != nil {
		t.Fatal(err)
	}
	f.Fence = attendance.CurrentFence{BatchID: f.BatchID, CurriculumRevision: f.Revision, CurriculumSHA256: f.CurriculumSHA256, VerificationEpoch: 1, Classes: []attendance.ClassFence{{LogicalClassID: class.LogicalClassID, ClassID: class.ClassID, ClassRevision: 1, SourceManifestSHA256: class.SourceManifestSHA256, Disposition: class.Kind}}}
	input.Change.CurriculumSHA256 = f.CurriculumSHA256
	g, err := buildCertificateCapacityGraph(input)
	if err != nil {
		t.Fatal(err)
	}
	in.Request, in.Candidate, in.CapacityGraph = certificateJSON(input.Change), certificateJSON(f), &g
	in.RequestSHA256 = certificateHash(in.Request)
	in.Command = certificateCapacityBrowserCommand(root.ActorID, input.Change, 1)
	root.Hash, root.Intent = hashBytes(in.Request), certificateJSON(in)
	root.Result = certificateJSON(certificateResult{Receipt: certificates.Receipt{OperationID: root.ID, ResourceID: root.ID, Revision: 1, State: "confirmed"}, Data: in.Candidate})
	out := certificateCapacityNodeFixture{history: certificateHistory{Epoch: 1, Revision: 1, Operations: []certificateOperation{root}}}
	f.Journal = attendance.JournalRef{OperationID: root.ID, IntentSHA256: certificateHash(root.Intent), ReceiptSHA256: certificateHash(certificateReceipt(root)), SourceEpoch: 1}
	if kind != "finalize" {
		if members != 1 {
			t.Fatal("family fixture requires one original enrollment")
		}
		input.Change = certificates.Change{Key: "a0000000-0000-4000-8000-000000000001", Kind: kind, BatchID: root.BatchID, FamilyID: certificateTaskID(g.Enrollments[0].ID, "family", certificates.CertificateType), ExpectedRevision: 3, Reason: "TEST ONLY", SourceRef: "TEST ONLY"}
		if kind == "correct_name" {
			input.Change.Name = "TEST ONLY Corrected"
		}
		g, err = buildCertificateCapacityGraph(input)
		if err != nil {
			t.Fatal(err)
		}
		root.ID, root.Kind = input.Change.Key, kind
		root.CreatedAt = root.CreatedAt.Add(3 * time.Minute)
		root.AdmittedAt, root.AdmissionUntil, root.PreparedUntil = root.CreatedAt, root.CreatedAt.Add(certificates.AdmissionLifetime), root.CreatedAt.Add(certificates.PreparedLifetime)
		in.ID, in.Kind = root.ID, kind
		in.CreatedAt, in.AdmittedAt, in.AdmissionUntil, in.PreparedUntil = root.CreatedAt, root.AdmittedAt, root.AdmissionUntil, root.PreparedUntil
		in.Request = certificateJSON(input.Change)
		in.RequestSHA256 = certificateHash(in.Request)
		in.Candidate = certificateJSON(certificateCorrection{FamilyID: input.Change.FamilyID, IssueID: "b0000000-0000-4000-8000-000000000001", FinalizationID: f.ID, StudentID: g.Enrollments[0].StudentID, Revision: 3, Status: "revoked"})
		in.Command, in.CapacityGraph = certificateCapacityBrowserCommand(root.ActorID, input.Change, 1), &g
		root.Hash, root.Intent = hashBytes(in.Request), certificateJSON(in)
		root.Result = certificateJSON(certificateResult{Receipt: certificates.Receipt{OperationID: root.ID, ResourceID: input.Change.FamilyID, Revision: 4, State: "confirmed"}, Data: in.Candidate})
		out.history.Operations = append(out.history.Operations, root)
	}
	out.root, out.graph, out.final = root, g, f
	if kind == "finalize" {
		for start := 0; start < max(members, 1); start += 20 {
			task, body := root.ID, certificateTask{FinalizationID: f.ID}
			if start > 0 {
				body.After = g.Enrollments[start-1].ID
				task = certificateTaskID(f.ID, "page", body.After)
			}
			v, err := certificateCapacityPage(g, body)
			if err != nil {
				t.Fatal(err)
			}
			o := certificateCapacityNodeOperation(t, root, "evaluate", task, body, v, "", 0)
			out.pages = append(out.pages, o)
			out.history.Operations = append(out.history.Operations, o)
		}
	}
	if members == 0 {
		return out
	}
	e := g.Enrollments[members-1]
	body := certificateTask{FinalizationID: f.ID, EnrollmentID: e.ID}
	task := certificateTaskID(f.ID, "enrollment", e.ID)
	if kind != "finalize" {
		task = certificateTaskID(root.ID, "replacement", input.Change.FamilyID)
		body.FamilyID, body.Name, body.ExpectedRevision = input.Change.FamilyID, input.Change.Name, 4
	}
	evaluationID := certificateTaskID(task, "operation", "evaluate")
	ref := attendance.FinalAttendanceRef{EvaluationID: "c0000000-0000-4000-8000-000000000001", Revision: 1, EvaluationSHA256: strings.Repeat("f", 64), BatchID: e.BatchID, LogicalClassID: class.LogicalClassID, ClassID: class.ClassID, EnrollmentID: e.ID, StudentID: e.StudentID, ClassRevision: 1, Status: attendance.Present, AttendedMS: 5000, TeachingMS: 10000, RequiredMS: 4500, PolicyVersion: certificates.EvaluatorVersion, SourceManifestSHA256: class.SourceManifestSHA256, Journal: journal}
	fence := f.Fence
	fence.Classes = append([]attendance.ClassFence(nil), fence.Classes...)
	fence.Classes[0].Heads = []attendance.HeadFence{{EnrollmentID: e.ID, EvaluationID: ref.EvaluationID, EvaluationSHA256: ref.EvaluationSHA256, Revision: 1}}
	a, err := certificates.Accept(evaluationID, e, f, []attendance.FinalAttendanceRef{ref}, fence)
	if err != nil {
		t.Fatal("acceptance fixture", err)
	}
	v := certificateEvaluation{FinalizationID: f.ID, Acceptance: &a, FamilyID: certificateTaskID(e.ID, "family", certificates.CertificateType), IssueID: certificateTaskID(evaluationID, "issue", certificates.CertificateType), Revision: 1, NameRevision: 1, Serial: "LB-C-" + strings.Repeat("A", 32), PublicID: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), Approval: approval}
	name := "TEST ONLY Name"
	if kind != "finalize" {
		v.ExpectedRevision, v.Revision, v.PreviousID, v.OldStatus = 4, 5, "b0000000-0000-4000-8000-000000000001", "revoked"
		if body.Name != "" {
			name = body.Name
		}
	}
	v.Snapshot = certificates.DocumentSnapshot{SchemaVersion: 1, Kind: "certificate", DocumentID: v.IssueID, TemplateID: "lawyerbano-certificate-v1", TemplateVersion: 1, Locale: "en-IN", Serial: v.Serial, IssuedAt: root.CreatedAt.Add(time.Minute), Name: name, Course: f.CourseTitle, Batch: f.BatchTitle, CompletionDate: f.CompletionDate, AttendanceBasis: approval.AttendanceBasis, Operator: approval.Operator, Signatory: approval.Signatory, ContentVersion: approval.Version}
	renderTask := certificateTaskID(evaluationID, "render", v.IssueID)
	v.Tasks = []certificateChild{{ID: renderTask, Kind: "certificate_render", Body: certificateTask{FinalizationID: f.ID, EnrollmentID: e.ID, FamilyID: v.FamilyID, IssueID: v.IssueID, ExpectedRevision: v.Revision}}}
	out.leaf = certificateCapacityNodeOperation(t, root, "evaluate", task, body, v, v.FamilyID, v.Revision)
	aPDF := certificates.Artifact{ArtifactIdentity: certificates.ArtifactIdentity{IssueID: v.IssueID, OperationID: evaluationID, SnapshotSHA256: certificateHash(certificateJSON(v.Snapshot)), ImageID: approval.ImageID, ManifestSHA256: approval.ManifestSHA256}, SHA256: strings.Repeat("a", 64), Size: 128}
	out.reserve = certificateCapacityNodeOperation(t, root, "render_reserve", renderTask, aPDF, aPDF, v.IssueID, v.Revision)
	out.render = certificateCapacityNodeOperation(t, root, "render", renderTask, aPDF, aPDF, v.IssueID, v.Revision)
	out.history.Operations = append(out.history.Operations, out.leaf, out.reserve, out.render)
	return out
}

func certificateCapacityNodeOperation(t *testing.T, root certificateOperation, kind, task string, request, candidate any, resource string, revision uint64) certificateOperation {
	t.Helper()
	var parent certificateIntent
	if certificateDecode(root.Intent, &parent) != nil {
		t.Fatal("root")
	}
	id := certificateTaskID(task, "operation", kind)
	now := root.CreatedAt.Add(time.Minute)
	in := certificateIntent{Epoch: root.Epoch, ID: id, Kind: kind, ActorID: root.ActorID, BatchID: root.BatchID, TaskID: task, Authority: parent.Authority, Request: certificateJSON(request), Candidate: certificateJSON(candidate), CreatedAt: now, AdmittedAt: root.AdmittedAt, AdmissionUntil: root.AdmissionUntil, PreparedUntil: now.Add(certificates.PreparedLifetime), CapacityV2: &certificateCommandCapacityReference{Version: 2, RootID: root.ID, RootIntentSHA256: certificateHash(root.Intent), RootReceiptSHA256: certificateHash(certificateReceipt(root)), Component: "domain", NodeID: id}}
	in.RequestSHA256 = certificateHash(in.Request)
	return certificateOperation{ID: id, Kind: kind, ActorID: root.ActorID, BatchID: root.BatchID, TaskID: task, State: "confirmed", Epoch: root.Epoch, Hash: hashBytes(in.Request), Intent: certificateJSON(in), Result: certificateJSON(certificateResult{Receipt: certificates.Receipt{OperationID: id, ResourceID: resource, Revision: revision, State: "confirmed"}, Data: in.Candidate}), CreatedAt: now, AdmittedAt: in.AdmittedAt, AdmissionUntil: in.AdmissionUntil, PreparedUntil: in.PreparedUntil}
}

func certificateCapacityReplace(h certificateHistory, o certificateOperation) certificateHistory {
	h.Operations = append([]certificateOperation(nil), h.Operations...)
	for i := range h.Operations {
		if h.Operations[i].ID == o.ID {
			h.Operations[i] = o
		}
	}
	return h
}

func certificateCapacityMutate(t *testing.T, o certificateOperation, mutate func(*certificateIntent)) certificateOperation {
	t.Helper()
	var in certificateIntent
	var result certificateResult
	if certificateDecode(o.Intent, &in) != nil || certificateDecode(o.Result, &result) != nil {
		t.Fatal("original fixture")
	}
	mutate(&in)
	in.RequestSHA256 = certificateHash(in.Request)
	o.Hash, o.Intent = hashBytes(in.Request), certificateJSON(in)
	result.Data = in.Candidate
	o.Result = certificateJSON(result)
	return o
}

func TestCertificateCapacityNodeCompleteLineage(t *testing.T) {
	for _, n := range []int{0, 1, 20, 21, 41} {
		f := certificateCapacityNodeTestFixture(t, n, "finalize")
		originals := append([]certificateOperation(nil), f.pages...)
		if n > 0 {
			originals = append(originals, f.leaf, f.reserve, f.render)
		}
		before := certificateJSON(f.history)
		for _, original := range originals {
			got, err := certificateCapacityDomainOriginal(f.history, original)
			if err != nil || got.Node.OriginalID != original.ID || len(got.Tasks) == 0 || len(got.Originals) < 2 {
				t.Fatal("full original lineage", n, original.Kind, err)
			}
			got.Originals[0].Intent[0] = 0
			if !bytes.Equal(before, certificateJSON(f.history)) {
				t.Fatal("original history aliased")
			}
		}
	}
	for _, kind := range []string{"reissue", "correct_name"} {
		f := certificateCapacityNodeTestFixture(t, 1, kind)
		for _, original := range []certificateOperation{f.leaf, f.reserve, f.render} {
			got, err := certificateCapacityDomainOriginal(f.history, original)
			if err != nil || got.Node.OriginalID != original.ID {
				t.Fatal("family lineage", kind, original.Kind, err)
			}
		}
		for _, field := range []string{"previous issue", "previous status"} {
			changed := certificateCapacityMutate(t, f.leaf, func(in *certificateIntent) {
				var v certificateEvaluation
				if certificateDecode(in.Candidate, &v) != nil {
					t.Fatal("replacement candidate")
				}
				if field == "previous issue" {
					v.PreviousID = "b0000000-0000-4000-8000-000000000002"
				} else {
					v.OldStatus = "held"
				}
				in.Candidate = certificateJSON(v)
			})
			if _, err := certificateCapacityDomainOriginal(certificateCapacityReplace(f.history, changed), changed); err == nil {
				t.Fatal("replacement changed original correction", kind, field)
			}
			if _, err := certificateCapacityDomainOriginal(f.history, f.leaf); err != nil {
				t.Fatal("restored original correction", err)
			}
		}
	}
}

func TestCertificateCapacityNodeOriginalCorruption(t *testing.T) {
	f := certificateCapacityNodeTestFixture(t, 41, "finalize")
	for name, mutate := range map[string]func(*certificateIntent){
		"root intent":         func(in *certificateIntent) { in.CapacityV2.RootIntentSHA256 = strings.Repeat("0", 64) },
		"root receipt":        func(in *certificateIntent) { in.CapacityV2.RootReceiptSHA256 = strings.Repeat("0", 64) },
		"different authority": func(in *certificateIntent) { in.Authority.Subject += "other" },
		"changed task":        func(in *certificateIntent) { in.TaskID = f.root.ID },
		"changed allocation": func(in *certificateIntent) {
			var v certificateEvaluation
			_ = certificateDecode(in.Candidate, &v)
			v.IssueID = f.root.ID
			in.Candidate = certificateJSON(v)
		},
		"wrong learner": func(in *certificateIntent) {
			var v certificateEvaluation
			_ = certificateDecode(in.Candidate, &v)
			v.Acceptance.Enrollment = f.graph.Enrollments[0]
			in.Candidate = certificateJSON(v)
		},
		"invented outcome": func(in *certificateIntent) {
			var v certificateEvaluation
			_ = certificateDecode(in.Candidate, &v)
			v.Acceptance.Outcome.Present++
			in.Candidate = certificateJSON(v)
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := certificateCapacityMutate(t, f.leaf, mutate)
			if got, err := certificateCapacityDomainOriginal(certificateCapacityReplace(f.history, changed), changed); err == nil || got.Node.OriginalID != "" {
				t.Fatal("changed original accepted", err)
			}
			if _, err := certificateCapacityDomainOriginal(f.history, f.leaf); err != nil {
				t.Fatal("restored original", err)
			}
		})
	}
	for _, page := range f.pages {
		changed := certificateCapacityMutate(t, page, func(in *certificateIntent) {
			var v certificateEvaluation
			_ = certificateDecode(in.Candidate, &v)
			v.Tasks = v.Tasks[:len(v.Tasks)-1]
			in.Candidate = certificateJSON(v)
		})
		if _, err := certificateCapacityDomainOriginal(certificateCapacityReplace(f.history, changed), f.leaf); err == nil {
			t.Fatal("missing sealed child accepted")
		}
		if _, err := certificateCapacityDomainOriginal(f.history, f.leaf); err != nil {
			t.Fatal("restored page", err)
		}
	}
	duplicate := f.history
	duplicate.Operations = append(append([]certificateOperation(nil), duplicate.Operations...), f.root)
	if _, err := certificateCapacityDomainOriginal(duplicate, f.leaf); err == nil {
		t.Fatal("duplicate original accepted")
	}
}

func TestCertificateCapacityNodeReservationAndPhases(t *testing.T) {
	f := certificateCapacityNodeTestFixture(t, 1, "finalize")
	for _, source := range []certificateOperation{f.root, f.pages[0], f.leaf, f.reserve} {
		for _, state := range []string{"prepared", "applied", "rejected", "missing"} {
			h := f.history
			changed := source
			switch state {
			case "prepared":
				changed.State, changed.Result = "prepared", nil
			case "applied":
				changed.State = "applied"
			case "rejected":
				var result certificateResult
				_ = certificateDecode(changed.Result, &result)
				result.Error, result.Receipt.State = "operation_aborted", "rejected"
				changed.Result = certificateJSON(result)
			case "missing":
				h.Operations = nil
				for _, o := range f.history.Operations {
					if o.ID != source.ID {
						h.Operations = append(h.Operations, o)
					}
				}
			}
			if state != "missing" {
				h = certificateCapacityReplace(h, changed)
			}
			if _, err := certificateCapacityDomainOriginal(h, f.render); err == nil {
				t.Fatal("unaccepted source", source.Kind, state)
			}
			if _, err := certificateCapacityDomainOriginal(f.history, f.render); err != nil {
				t.Fatal("restored accepted source", err)
			}
		}
	}
	for _, field := range []string{"digest", "image", "snapshot", "size"} {
		changed := certificateCapacityMutate(t, f.render, func(in *certificateIntent) {
			var a certificates.Artifact
			_ = certificateDecode(in.Request, &a)
			switch field {
			case "digest":
				a.SHA256 = strings.Repeat("b", 64)
			case "image":
				a.ImageID = "sha256:" + strings.Repeat("b", 64)
			case "snapshot":
				a.SnapshotSHA256 = strings.Repeat("b", 64)
			case "size":
				a.Size++
			}
			in.Request, in.Candidate = certificateJSON(a), certificateJSON(a)
		})
		if _, err := certificateCapacityDomainOriginal(certificateCapacityReplace(f.history, changed), changed); err == nil {
			t.Fatal("different reserved artifact", field)
		}
		if _, err := certificateCapacityDomainOriginal(f.history, f.render); err != nil {
			t.Fatal("restored artifact", err)
		}
	}
	for _, state := range []string{"prepared", "applied", "confirmed", "rejected"} {
		original := f.render
		switch state {
		case "prepared":
			original.State, original.Result = "prepared", nil
		case "applied":
			original.State = "applied"
		case "rejected":
			var result certificateResult
			_ = certificateDecode(original.Result, &result)
			result.Error, result.Receipt.State, result.Receipt.ResourceID, result.Receipt.Revision = "operation_aborted", "rejected", original.ID, 0
			original.Result = certificateJSON(result)
		}
		if _, err := certificateCapacityDomainOriginal(certificateCapacityReplace(f.history, original), original); err != nil {
			t.Fatal("original retained phase", state, err)
		}
		if state != "prepared" {
			var result certificateResult
			_ = certificateDecode(original.Result, &result)
			result.Receipt.Revision++
			wrong := original
			wrong.Result = certificateJSON(result)
			if _, err := certificateCapacityDomainOriginal(certificateCapacityReplace(f.history, wrong), wrong); err == nil {
				t.Fatal("unassociated original result", state)
			}
			if _, err := certificateCapacityDomainOriginal(certificateCapacityReplace(f.history, original), original); err != nil {
				t.Fatal("restored result", state, err)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := certificateCapacityDomainNodeAt(ctx, nil, certificateCommandProof{}, f.render); !errors.Is(err, context.Canceled) || got.OriginalID != "" {
		t.Fatal("canceled boundary", err)
	}
	if got, err := certificateCapacityDomainNodeAt(context.Background(), nil, certificateCommandProof{}, f.render); err == nil || got.OriginalID != "" {
		t.Fatal("absent proof boundary")
	}
}

func TestCertificateCapacityNodeAcceptanceWithoutIssue(t *testing.T) {
	f := certificateCapacityNodeTestFixture(t, 1, "finalize")
	for _, status := range []string{"absent", "pending", "existing_valid"} {
		original := certificateCapacityMutate(t, f.leaf, func(in *certificateIntent) {
			var v certificateEvaluation
			if certificateDecode(in.Candidate, &v) != nil {
				t.Fatal("candidate")
			}
			a := v.Acceptance
			switch status {
			case "absent":
				a.Refs[0].Status, a.Refs[0].AttendedMS = attendance.Absent, 1000
			case "pending":
				a.Refs[0].Status = attendance.PendingReview
				a.Fence.Classes[0].Heads[0].PendingReview = true
			case "existing_valid":
				v.PreviousID, v.OldStatus = "b0000000-0000-4000-8000-000000000001", "valid"
			}
			accepted, err := certificates.Accept(f.leaf.ID, a.Enrollment, f.final, a.Refs, a.Fence)
			if err != nil {
				t.Fatal(err)
			}
			v.Acceptance = &accepted
			v.IssueID, v.Serial, v.PublicID, v.NameRevision = "", "", "", 0
			v.Snapshot, v.Approval, v.Tasks = certificates.DocumentSnapshot{}, certificates.Approval{}, []certificateChild{}
			in.Candidate = certificateJSON(v)
		})
		history := certificateCapacityReplace(f.history, original)
		if _, err := certificateCapacityDomainOriginal(history, original); err != nil {
			t.Fatal("retained non-issuing acceptance", status, err)
		}
		if _, err := certificateCapacityDomainOriginal(history, f.render); err == nil {
			t.Fatal("non-issuing acceptance authorized artifact lineage", status)
		}
		if _, err := certificateCapacityDomainOriginal(f.history, f.render); err != nil {
			t.Fatal("restored allocation", err)
		}
	}
}

type certificateCapacityObservedTx struct {
	pgx.Tx
	reads int
}

func (tx *certificateCapacityObservedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.reads++
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestDisposableCertificateCapacityNodeOriginalRows(t *testing.T) {
	f := newCertificateLifecycleFixture(t)
	if _, err := f.cert.Change(f.ctx, f.session, f.finalization); err != nil {
		t.Fatal("actual original finalization", err)
	}
	original, err := scanCertificateOperation(f.owner.QueryRow(f.ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", f.finalization.Key))
	if err != nil {
		t.Fatal(err)
	}
	if err = withTxErr(f.ctx, f.cert.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := certificateCapacityOriginalAt(ctx, tx, original); err != nil {
			return err
		}
		for _, field := range []string{"hash", "intent", "result", "epoch", "state", "admission"} {
			changed := original
			switch field {
			case "hash":
				changed.Hash = []byte("changed")
			case "intent":
				changed.Intent = []byte(`{}`)
			case "result":
				changed.Result = []byte(`{}`)
			case "epoch":
				changed.Epoch++
			case "state":
				changed.State = "applied"
			case "admission":
				changed.AdmissionUntil = changed.AdmissionUntil.Add(time.Microsecond)
			}
			if err := certificateCapacityOriginalAt(ctx, tx, changed); !errors.Is(err, certificates.ErrRecovery) {
				t.Fatal("changed SQL original", field, err)
			}
			if err := certificateCapacityOriginalAt(ctx, tx, original); err != nil {
				return err
			}
		}
		fixture := certificateCapacityNodeTestFixture(t, 1, "finalize")
		observed := &certificateCapacityObservedTx{Tx: tx}
		if got, err := certificateCapacityDomainNodeAt(ctx, observed, certificateCommandProof{}, fixture.render); err == nil || got.OriginalID != "" || observed.reads != 0 {
			t.Fatal("absent opaque proof reached SQL", observed.reads, err)
		}
		return certificateCapacityOriginalAt(ctx, tx, original)
	}); err != nil {
		t.Fatal(err)
	}
}
