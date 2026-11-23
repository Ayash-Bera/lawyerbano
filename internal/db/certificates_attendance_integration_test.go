package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

var _ db.CertificateAttendance = (*db.AttendanceStore)(nil)

type certificateBuilderObjects struct {
	bodies map[string][]byte
}

func (o *certificateBuilderObjects) Put(ctx context.Context, a certificates.Artifact, body []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	hash := sha256.Sum256(body)
	if a.Validate() != nil || int64(len(body)) != a.Size || hex.EncodeToString(hash[:]) != a.SHA256 {
		return certificates.ErrConflict
	}
	if old, ok := o.bodies[a.ObjectKey()]; ok && !bytes.Equal(old, body) {
		return certificates.ErrConflict
	}
	o.bodies[a.ObjectKey()] = bytes.Clone(body)
	return nil
}

func (o *certificateBuilderObjects) Get(ctx context.Context, a certificates.Artifact) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	body, ok := o.bodies[a.ObjectKey()]
	if !ok {
		return nil, certificates.ErrNotFound
	}
	return bytes.Clone(body), nil
}

type certificateBuilderRenderer struct {
	approval certificates.Approval
	calls    int
}

func (r *certificateBuilderRenderer) Render(ctx context.Context, snapshot []byte) (documentrender.Result, error) {
	if err := ctx.Err(); err != nil {
		return documentrender.Result{}, err
	}
	r.calls++
	hash := sha256.Sum256(snapshot)
	pdf := []byte("%PDF-1.7\nTEST ONLY " + hex.EncodeToString(hash[:]))
	return documentrender.Result{PDF: pdf, SHA256: sha256.Sum256(pdf), ImageID: r.approval.ImageID, ManifestSHA256: r.approval.ManifestSHA256}, nil
}

func TestDisposableCertificateActualAttendanceBuilder(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			fixture := newAttendancePipelineFixture(t)
			f, source := fixture.f, fixture.store
			t.Cleanup(func() {
				if _, err := f.owner.Exec(context.Background(), "TRUNCATE app.certificate_operations CASCADE"); err != nil {
					t.Error(err)
				}
			})
			if _, err := source.Reconcile(f.ctx, f.sa, uuid.NewString(), f.class, attendance.ReconcileRequest{ExpectedClassRevision: 1, Reason: "TEST ONLY retained attendance"}); err != nil {
				t.Fatal("attendance admission", err)
			}
			queue := db.NewAttendanceQueue(source)
			message, err := queue.Next(f.ctx)
			if err != nil || message == nil {
				t.Fatal("attendance delivery", message, err)
			}
			attendanceWorker := attendance.Worker{Repository: source, Reports: fixture.reports}
			if err = attendanceWorker.HandleWork(f.ctx, *message); err != nil {
				t.Fatal("attendance publication", err)
			}
			if err = queue.Archive(f.ctx, *message); err != nil {
				t.Fatal("attendance archive", err)
			}
			originalRefs, originalFence, err := source.ProofEnrollment(f.ctx, f.request.BatchID, f.order.Order.ID)
			if err != nil || len(originalRefs) != 1 || len(originalFence.Classes) != 1 || len(originalFence.Classes[0].Heads) != 1 {
				t.Fatal("actual selected proof", originalRefs, originalFence, err)
			}
			original := originalRefs[0]
			if original.Status != attendance.Present || original.Journal.SourceEpoch != originalFence.VerificationEpoch {
				t.Fatal("original evaluation", original)
			}
			if resolved, err := source.ResolveFinalAttendance(f.ctx, original); err != nil || resolved != original {
				t.Fatal("full original reference", resolved, err)
			}
			wrong := original
			wrong.StudentID = f.sa.Account.ID
			if _, err := source.ResolveFinalAttendance(f.ctx, wrong); err == nil {
				t.Fatal("wrong student reference resolved")
			}

			until := time.Now().UTC().Add(24 * time.Hour)
			approval := certificates.Approval{Version: "TEST ONLY", Operator: "TEST ONLY Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY attendance", CompletionConvention: "approved_calendar_date", ImageID: "sha256:" + strings.Repeat("d", 64), ManifestSHA256: strings.Repeat("e", 64), RetentionPolicy: "TEST ONLY", RecordUntil: until, DocumentUntil: until, PublicUntil: until}
			journal := &testEvidence{records: map[string]string{}}
			store := db.NewCertificateStore(f.pool, f.accounts, f.financeFixture.store, source, journal, db.CertificateOptions{Approval: approval, FilesOrigin: "https://files.example.test", RateKey: bytes.Repeat([]byte{18}, 32)})
			objects := &certificateBuilderObjects{bodies: map[string][]byte{}}
			renderer := &certificateBuilderRenderer{approval: approval}
			worker := certificates.Worker{Repository: store, Renderer: renderer, Objects: objects}
			finalize := func(revision uint64) string {
				t.Helper()
				classes, common, err := source.ProofFinalization(f.ctx, f.request.BatchID)
				if err != nil || len(classes) != 1 || len(common.Classes) != 1 || len(common.Classes[0].Heads) != 0 {
					t.Fatal("actual common proof", classes, common, err)
				}
				hash, err := certificates.CurriculumHash(f.request.BatchID, classes)
				if err != nil {
					t.Fatal(err)
				}
				change := certificates.Change{Key: uuid.NewString(), Kind: "finalize", BatchID: f.request.BatchID, ExpectedRevision: revision, CurriculumSHA256: hash, CompletionDate: "2026-01-01"}
				receipt, err := store.Change(f.ctx, f.sa, change)
				if err != nil || receipt.OperationID != change.Key || receipt.State != "confirmed" {
					t.Fatal("actual finalization", receipt, err)
				}
				return change.Key
			}
			read := func(finalization, kind, enrollment string) jobs.Message {
				t.Helper()
				var task string
				if err := f.pool.QueryRow(f.ctx, `SELECT id FROM app.certificate_tasks WHERE kind=$1 AND convert_from(body,'UTF8')::jsonb->>'finalization_id'=$2 AND coalesce(convert_from(body,'UTF8')::jsonb->>'enrollment_id','')=$3`, kind, finalization, enrollment).Scan(&task); err != nil {
					t.Fatal("original task", err)
				}
				// The shared decoder remains a separate composition gate.
				var msg jobs.Message
				var raw []byte
				if err := f.pool.QueryRow(f.ctx, "SELECT msg_id,read_count,message FROM app.read_certificate_job($1)", task).Scan(&msg.ID, &msg.ReadCount, &raw); err != nil {
					t.Fatal("original queue delivery", err)
				}
				var envelope map[string]json.RawMessage
				if json.Unmarshal(raw, &envelope) != nil || len(envelope) != 2 || json.Unmarshal(envelope["kind"], &msg.Kind) != nil || json.Unmarshal(envelope["operation_key"], &msg.OperationKey) != nil || msg.Kind != kind || msg.OperationKey != task || msg.ReadCount != 1 {
					t.Fatal("closed original queue envelope")
				}
				return msg
			}
			run := func(msg jobs.Message) {
				t.Helper()
				if err := worker.HandleWork(f.ctx, msg); err != nil {
					t.Fatal("certificate worker", msg.Kind, err)
				}
				if err := store.Archive(f.ctx, msg); err != nil {
					t.Fatal("certificate archive", err)
				}
			}
			first := finalize(0)
			run(read(first, "certificate_evaluate", ""))
			run(read(first, "certificate_evaluate", f.order.Order.ID))
			run(read(first, "certificate_render", f.order.Order.ID))
			page, err := store.List(f.ctx, f.session, certificates.Query{Limit: 20})
			if err != nil || len(page.Items) != 1 || page.Items[0].Status != "valid" || !page.Items[0].Download || renderer.calls != 1 || len(objects.bodies) != 1 {
				t.Fatal("actual attendance issuance", page, err)
			}
			issued := page.Items[0]
			var publicID string
			var retainedAcceptance []byte
			if err := f.pool.QueryRow(f.ctx, "SELECT public_id FROM app.certificate_issues WHERE id=$1", issued.ID).Scan(&publicID); err != nil {
				t.Fatal(err)
			}
			if err := f.pool.QueryRow(f.ctx, "SELECT body FROM app.certificate_acceptances WHERE finalization_id=$1", first).Scan(&retainedAcceptance); err != nil {
				t.Fatal(err)
			}
			var accepted certificates.Acceptance
			if json.Unmarshal(retainedAcceptance, &accepted) != nil || len(accepted.Refs) != 1 || accepted.Refs[0] != original || accepted.Outcome.Status != certificates.Qualifying {
				t.Fatal("acceptance substituted original proof", accepted)
			}
			oldPDF := map[string][]byte{}
			for key, body := range objects.bodies {
				oldPDF[key] = bytes.Clone(body)
			}
			requestReview := func() {
				t.Helper()
				row, err := source.GetOwnClass(f.ctx, f.session, f.class)
				if err != nil {
					t.Fatal(err)
				}
				_, err = source.RequestReview(f.ctx, f.session, uuid.NewString(), f.class, attendance.ReviewRequest{Expected: attendance.Expected{Revision: row.Revision, ReviewRevision: row.ReviewRevision, SourceManifestSHA256: row.SourceManifestSHA256}, Reason: "TEST ONLY review boundary"})
				if err != nil {
					t.Fatal("actual review", err)
				}
			}
			requestReview()
			if _, err := source.PrepareCertificateFence(f.ctx, originalFence); err == nil {
				t.Fatal("review accepted original selected head")
			}
			if _, _, err := source.ProofEnrollment(f.ctx, f.request.BatchID, f.order.Order.ID); err == nil {
				t.Fatal("pending review supplied a new qualification")
			}
			if verified, err := store.Verify(f.ctx, publicID); err != nil || verified.Status != "valid" {
				t.Fatal("pending review changed old validity", verified, err)
			}
			row, err := source.GetOwnClass(f.ctx, f.session, f.class)
			if err != nil || !row.PendingReview {
				t.Fatal("review head", row, err)
			}
			_, err = source.Correct(f.ctx, f.sa, uuid.NewString(), f.class, attendance.Correction{Expected: attendance.Expected{Revision: row.Revision, ReviewRevision: row.ReviewRevision, SourceManifestSHA256: row.SourceManifestSHA256}, EnrollmentID: row.EnrollmentID, Reason: "TEST ONLY source confirmation", SourceRef: fixture.teachingKey, Change: attendance.CorrectionChange{Kind: "confirm_source"}})
			if err != nil {
				t.Fatal("actual correction", err)
			}
			current, currentFence, err := source.ProofEnrollment(f.ctx, f.request.BatchID, f.order.Order.ID)
			if err != nil || len(current) != 1 || current[0].Revision != original.Revision+1 || current[0].EvaluationID == original.EvaluationID {
				t.Fatal("current corrected proof", current, err)
			}
			if _, err := source.PrepareCertificateFence(f.ctx, currentFence); err != nil {
				t.Fatal("restored current proof", err)
			}
			if resolved, err := source.ResolveFinalAttendance(f.ctx, original); err != nil || resolved != original {
				t.Fatal("correction rewrote original", resolved, err)
			}
			var eventID string
			if err := f.pool.QueryRow(f.ctx, "SELECT id FROM app.attendance_outbox WHERE evaluation_id=$1", current[0].EvaluationID).Scan(&eventID); err != nil {
				t.Fatal(err)
			}
			event, err := source.ResolveFinalChange(f.ctx, eventID)
			if err != nil || event.Event.EvaluationID != current[0].EvaluationID || event.Journal != current[0].Journal {
				t.Fatal("confirmed correction event", event, err)
			}
			if replay, err := source.ResolveFinalChange(f.ctx, eventID); err != nil || replay != event {
				t.Fatal("original event replay", replay, err)
			}

			second := finalize(1)
			run(read(second, "certificate_evaluate", ""))
			evaluation := read(second, "certificate_evaluate", f.order.Order.ID)
			reached := false
			journal.hook = func(e recovery.Evidence) {
				if !reached && e.Kind == "certificate_evaluate" && e.Stage == stage {
					reached = true
					requestReview()
				}
			}
			err = worker.HandleWork(f.ctx, evaluation)
			journal.hook = nil
			if !errors.Is(err, attendance.ErrConflict) || !reached {
				t.Fatal("actual review did not fence receipt wait", reached, err)
			}
			var originalIntent []byte
			var operationState string
			if err := f.pool.QueryRow(f.ctx, "SELECT intent,state FROM app.certificate_operations WHERE task_id=$1 AND kind='evaluate'", evaluation.OperationKey).Scan(&originalIntent, &operationState); err != nil {
				t.Fatal("retained evaluation candidate", err)
			}
			wantState := "prepared"
			if stage == "applied" {
				wantState = "applied"
			}
			var retained struct {
				Candidate struct {
					Acceptance *certificates.Acceptance
				} `json:"candidate"`
			}
			if operationState != wantState || json.Unmarshal(originalIntent, &retained) != nil || retained.Candidate.Acceptance == nil || len(retained.Candidate.Acceptance.Refs) != 1 || retained.Candidate.Acceptance.Refs[0] != current[0] {
				t.Fatal("original candidate or receipt phase changed", operationState)
			}
			if err := store.Archive(f.ctx, evaluation); err == nil {
				t.Fatal("stale evaluation archived")
			}
			if err := worker.HandleWork(f.ctx, evaluation); err == nil {
				t.Fatal("original delivery replay bypassed review")
			}
			var replayIntent []byte
			if err := f.pool.QueryRow(f.ctx, "SELECT intent FROM app.certificate_operations WHERE task_id=$1 AND kind='evaluate'", evaluation.OperationKey).Scan(&replayIntent); err != nil || !bytes.Equal(replayIntent, originalIntent) {
				t.Fatal("held replay replaced original candidate", err)
			}
			var confirmed, issues int
			var status string
			if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_acceptances a JOIN app.certificate_operations o ON o.id=a.id WHERE o.state='confirmed'").Scan(&confirmed); err != nil || confirmed != 1 {
				t.Fatal("stale acceptance confirmed", confirmed, err)
			}
			if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_issues").Scan(&issues); err != nil || issues != 1 {
				t.Fatal("stale issue allocated", issues, err)
			}
			if err := f.pool.QueryRow(f.ctx, "SELECT status FROM app.certificate_status WHERE issue_id=$1", issued.ID).Scan(&status); err != nil || status != "valid" {
				t.Fatal("stale evaluation revoked old certificate", status, err)
			}
			var after []byte
			if err := f.pool.QueryRow(f.ctx, "SELECT body FROM app.certificate_acceptances WHERE finalization_id=$1", first).Scan(&after); err != nil || !bytes.Equal(after, retainedAcceptance) {
				t.Fatal("original acceptance changed", err)
			}
			if renderer.calls != 1 || len(objects.bodies) != len(oldPDF) {
				t.Fatal("new render after review")
			}
			for key, body := range oldPDF {
				if !bytes.Equal(body, objects.bodies[key]) {
					t.Fatal("original PDF changed")
				}
			}
		})
	}
}
