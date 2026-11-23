package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type certificateExpiryTrace struct {
	match          string
	until          time.Time
	armed, reached bool
}
type certificateExpiryTraceKey struct{}

func (tr *certificateExpiryTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, certificateExpiryTraceKey{}, tr.armed && strings.Contains(data.SQL, tr.match))
}
func (tr *certificateExpiryTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if matched, _ := ctx.Value(certificateExpiryTraceKey{}).(bool); !matched || !tr.armed {
		return
	}
	tr.armed, tr.reached = false, true
	timer := time.NewTimer(time.Until(tr.until.Add(20 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

func TestDisposableCertificateScopedReadExpiry(t *testing.T) {
	for _, method := range []string{"review", "batches"} {
		t.Run(method, func(t *testing.T) {
			f := newCertificateLifecycleFixture(t)
			f.issue(t)
			instructor := scheduleSession(t, f.scheduleFixture, "instructor")
			foreign := scheduleSession(t, f.scheduleFixture, "instructor")
			assign := func(end time.Time) {
				t.Helper()
				course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_create", CourseID: f.course, ExpectedRevision: course.Revision, Reason: "TEST ONLY scope expiry", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "batch", ID: f.batch}, StartsAt: time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond), ExpiresAt: &end}})
				if err != nil {
					t.Fatal(err)
				}
			}
			until := time.Now().Add(2 * time.Second).UTC().Truncate(time.Microsecond)
			assign(until)
			if _, err := f.cert.Review(f.ctx, foreign, f.batch, certificates.Query{Limit: 20}); err == nil {
				t.Fatal("foreign instructor")
			}
			if page, err := f.cert.Review(f.ctx, instructor, f.batch, certificates.Query{Limit: 20}); err != nil || len(page.Certificates.Items) != 1 {
				t.Fatal("assigned positive", page, err)
			}
			if page, err := f.cert.Batches(f.ctx, instructor, certificates.Query{Limit: 20}); err != nil || len(page.Items) != 1 {
				t.Fatal("assigned batches", page, err)
			}
			tr := &certificateExpiryTrace{until: until, armed: true, match: "SELECT i.id FROM app.certificate_issues"}
			if method == "batches" {
				tr.match = "FROM app.instructor_assignments i JOIN"
			}
			config := f.cert.pool.Config()
			config.ConnConfig.Tracer = tr
			pool, err := pgxpool.NewWithConfig(f.ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			f.cert.pool = pool
			if method == "review" {
				page, err := f.cert.Review(f.ctx, instructor, f.batch, certificates.Query{Limit: 20})
				if err == nil || len(page.Certificates.Items) != 0 {
					t.Fatal("expired review exposed", page, err)
				}
			} else {
				page, err := f.cert.Batches(f.ctx, instructor, certificates.Query{Limit: 20})
				if err == nil || len(page.Items) != 0 {
					t.Fatal("expired batches exposed", page, err)
				}
			}
			if !tr.reached {
				t.Fatal("expiry wait not reached")
			}
			if _, err := f.cert.Review(f.ctx, instructor, f.batch, certificates.Query{Limit: 20}); err == nil {
				t.Fatal("expired assignment accepted")
			}
			assign(time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond))
			if _, err := f.cert.Review(f.ctx, instructor, f.batch, certificates.Query{Limit: 20}); err != nil {
				t.Fatal("restored review", err)
			}
			if page, err := f.cert.Batches(f.ctx, instructor, certificates.Query{Limit: 20}); err != nil || len(page.Items) != 1 {
				t.Fatal("restored batches", page, err)
			}
		})
	}
}

type certificateSQLObjects struct {
	bodies   map[string][]byte
	afterGet func()
}

func (o *certificateSQLObjects) Put(_ context.Context, a certificates.Artifact, b []byte) error {
	if old, ok := o.bodies[a.ObjectKey()]; ok && !bytes.Equal(old, b) {
		return certificates.ErrConflict
	}
	o.bodies[a.ObjectKey()] = bytes.Clone(b)
	return nil
}
func (o *certificateSQLObjects) Get(_ context.Context, a certificates.Artifact) ([]byte, error) {
	b, ok := o.bodies[a.ObjectKey()]
	if !ok {
		return nil, certificates.ErrNotFound
	}
	if o.afterGet != nil {
		f := o.afterGet
		o.afterGet = nil
		f()
	}
	return bytes.Clone(b), nil
}

type certificateSQLRenderer struct {
	approval    certificates.Approval
	calls       int
	afterRender func()
}

func (r *certificateSQLRenderer) Render(_ context.Context, b []byte) (documentrender.Result, error) {
	r.calls++
	if r.afterRender != nil {
		f := r.afterRender
		r.afterRender = nil
		f()
	}
	pdf := []byte("%PDF-1.7\nTEST ONLY " + certificateHash(b))
	return documentrender.Result{PDF: pdf, SHA256: sha256.Sum256(pdf), ImageID: r.approval.ImageID, ManifestSHA256: r.approval.ManifestSHA256}, nil
}
func TestDisposableCertificateOriginalCandidateFence(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		for _, next := range []attendance.Status{attendance.Absent, attendance.PendingReview, attendance.Present} {
			t.Run(stage+"/"+string(next), func(t *testing.T) {
				f := newCertificateLifecycleFixture(t)
				var issued certificates.Certificate
				if next == attendance.Present {
					issued = f.issue(t)
					old := f.attendance.refs[f.order][0]
					old.Status = attendance.Absent
					old.AttendedMS = 0
					old.Revision++
					old.EvaluationID = uuid.NewString()
					f.attendance.refs[f.order] = []attendance.FinalAttendanceRef{old}
					f.finalization.Key = uuid.NewString()
					f.finalization.ExpectedRevision = 1
				}
				if _, err := f.cert.Change(f.ctx, f.session, f.finalization); err != nil {
					t.Fatal(err)
				}
				f.run(t, f.finalization.Key)
				task := certificateTaskID(f.finalization.Key, "enrollment", f.order)
				operation := certificateTaskID(task, "operation", "evaluate")
				j := f.cert.journal.(*liveTestJournal)
				changed := false
				j.record = func(e recovery.Evidence) {
					if changed || e.OperationID != operation || e.Stage != stage {
						return
					}
					changed = true
					ref := f.attendance.refs[f.order][0]
					ref.Status = next
					ref.Revision++
					ref.ReviewRevision++
					ref.EvaluationID = uuid.NewString()
					ref.AttendedMS = 100
					if next == attendance.Absent {
						ref.AttendedMS = 0
					}
					f.attendance.refs[f.order] = []attendance.FinalAttendanceRef{ref}
				}
				m := f.read(t, task)
				err := f.worker.HandleWork(f.ctx, m)
				if !changed || err == nil {
					t.Fatal("changed original attendance accepted", changed, err)
				}
				var state string
				if e := f.owner.QueryRow(f.ctx, "SELECT state FROM app.certificate_operations WHERE id=$1", operation).Scan(&state); e != nil || state == "confirmed" {
					t.Fatal("stale original operation confirmed", state, e)
				}
				if issued.ID != "" {
					var status string
					if e := f.owner.QueryRow(f.ctx, "SELECT status FROM app.certificate_status WHERE issue_id=$1", issued.ID).Scan(&status); e != nil || status != "valid" {
						t.Fatal("stale not-qualifying candidate revoked certificate", status, e)
					}
				}
			})
		}
	}
}
func TestDisposableCertificateEvaluationReceiptReplay(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newCertificateLifecycleFixture(t)
			if _, err := f.cert.Change(f.ctx, f.session, f.finalization); err != nil {
				t.Fatal(err)
			}
			f.run(t, f.finalization.Key)
			task := certificateTaskID(f.finalization.Key, "enrollment", f.order)
			operation := certificateTaskID(task, "operation", "evaluate")
			message := f.read(t, task)
			journal := f.cert.journal.(*liveTestJournal)
			journal.fail = stage
			if err := f.worker.HandleWork(f.ctx, message); err == nil {
				t.Fatal("missing independent receipt accepted")
			}
			var before, after []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT intent FROM app.certificate_operations WHERE id=$1", operation).Scan(&before); err != nil {
				t.Fatal(err)
			}
			journal.fail = ""
			if err := f.worker.HandleWork(f.ctx, message); err != nil {
				t.Fatal("original receipt replay", err)
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT intent FROM app.certificate_operations WHERE id=$1 AND state='confirmed'", operation).Scan(&after); err != nil || !bytes.Equal(before, after) {
				t.Fatal("candidate changed on replay", err)
			}
			if err := f.cert.Archive(f.ctx, message); err != nil {
				t.Fatal(err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_issues WHERE operation_id=$1", operation).Scan(&count); err != nil || count != 1 {
				t.Fatal("duplicate allocation", count, err)
			}
		})
	}
}
func TestDisposableCertificateReservationReplayRechecksCurrentIssue(t *testing.T) {
	for _, change := range []string{"unchanged", "revoked", "review"} {
		t.Run(change, func(t *testing.T) {
			f := newCertificateLifecycleFixture(t)
			if _, err := f.cert.Change(f.ctx, f.session, f.finalization); err != nil {
				t.Fatal(err)
			}
			f.run(t, f.finalization.Key)
			eval := certificateTaskID(f.finalization.Key, "enrollment", f.order)
			f.run(t, eval)
			var task string
			if err := f.owner.QueryRow(f.ctx, "SELECT id FROM app.certificate_tasks WHERE source_operation=$1 AND kind='certificate_render'", certificateTaskID(eval, "operation", "evaluate")).Scan(&task); err != nil {
				t.Fatal(err)
			}
			m := f.read(t, task)
			if _, err := f.cert.ClaimWork(f.ctx, m); err != nil {
				t.Fatal(err)
			}
			work, err := f.cert.LoadRender(f.ctx, m)
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := f.renderer.Render(f.ctx, work.Snapshot)
			if err != nil {
				t.Fatal(err)
			}
			artifact := certificates.Artifact{ArtifactIdentity: work.Identity, SHA256: certificateHash(rendered.PDF), Size: int64(len(rendered.PDF))}
			if err = f.cert.ReserveRender(f.ctx, m, work, artifact); err != nil {
				t.Fatal(err)
			}
			f.renderer.afterRender = func() {
				switch change {
				case "revoked":
					page, err := f.cert.List(f.ctx, f.student, certificates.Query{Limit: 20})
					if err != nil || len(page.Items) != 1 {
						t.Fatal(page, err)
					}
					c := page.Items[0]
					_, err = f.cert.Change(f.ctx, f.session, certificates.Change{Key: uuid.NewString(), Kind: "revoke", BatchID: f.batch, FamilyID: c.FamilyID, ExpectedRevision: c.ExpectedRevision, Reason: "TEST ONLY render wait correction", SourceRef: "TEST ONLY source"})
					if err != nil {
						t.Fatal(err)
					}
				case "review":
					ref := f.attendance.refs[f.order][0]
					ref.Status = attendance.PendingReview
					ref.ReviewRevision++
					f.attendance.refs[f.order] = []attendance.FinalAttendanceRef{ref}
				}
			}
			err = f.worker.HandleWork(f.ctx, m)
			if change == "unchanged" {
				if err != nil || len(f.objects.bodies) != 1 {
					t.Fatal("original same-key replay", err, len(f.objects.bodies))
				}
			} else if err == nil || len(f.objects.bodies) != 0 {
				t.Fatal("stale replay wrote object", err, len(f.objects.bodies))
			}
		})
	}
}
func TestDisposableCertificateRejectsStaleStatusProjection(t *testing.T) {
	f := newCertificateLifecycleFixture(t)
	issued := f.issue(t)
	var public, history string
	if err := f.owner.QueryRow(f.ctx, "SELECT i.public_id,s.history_id FROM app.certificate_issues i JOIN app.certificate_status s ON s.issue_id=i.id WHERE i.id=$1", issued.ID).Scan(&public, &history); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cert.Change(f.ctx, f.session, certificates.Change{Key: uuid.NewString(), Kind: "revoke", BatchID: f.batch, FamilyID: issued.FamilyID, ExpectedRevision: issued.ExpectedRevision, Reason: "TEST ONLY confirmed revocation", SourceRef: "TEST ONLY source"}); err != nil {
		t.Fatal(err)
	}
	_, attackErr := f.store.pool.Exec(f.ctx, "UPDATE app.certificate_status SET history_id=$2,status='valid' WHERE issue_id=$1", issued.ID, history)
	verified, err := f.cert.Verify(f.ctx, public)
	if err == nil && verified.Status == "valid" {
		t.Fatal("authentic superseded status accepted", attackErr)
	}
	if _, err = f.cert.Grant(f.ctx, f.student, issued.ID); err == nil {
		t.Fatal("stale status issued grant")
	}
	if attackErr == nil {
		t.Fatal("runtime status rewind allowed")
	}
	var revoked string
	if err = f.owner.QueryRow(f.ctx, "SELECT history_id FROM app.certificate_status WHERE issue_id=$1", issued.ID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	// An owner-only restore fixture changes the projection while retaining every history row and receipt.
	restore := func(id string) {
		t.Helper()
		tx, err := f.owner.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.ctx)
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app.certificate_status DISABLE TRIGGER certificate_status_transition"); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, "UPDATE app.certificate_status s SET history_id=h.id,status=h.status,revision=h.revision FROM app.certificate_status_history h WHERE s.issue_id=$1 AND h.id=$2 AND h.issue_id=s.issue_id", issued.ID, id); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app.certificate_status ENABLE TRIGGER certificate_status_transition"); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	restore(history)
	if got, err := f.cert.Verify(f.ctx, public); err == nil {
		t.Fatal("restored stale projection trusted", got)
	}
	if _, err := f.cert.Grant(f.ctx, f.student, issued.ID); err == nil {
		t.Fatal("restored stale projection granted")
	}
	restore(revoked)
	if got, err := f.cert.Verify(f.ctx, public); err != nil || got.Status != "revoked" {
		t.Fatal("current projection restored", got, err)
	}
}

type certificateLifecycleFixture struct {
	capacityFixture
	cert         *CertificateStore
	attendance   *certificateAttendanceDouble
	objects      *certificateSQLObjects
	renderer     *certificateSQLRenderer
	worker       certificates.Worker
	order        string
	finalization certificates.Change
}

func newCertificateLifecycleFixture(t *testing.T) certificateLifecycleFixture {
	t.Helper()
	f := newCapacityFixture(t)
	order := f.purchase(t, f.student)
	class := uuid.NewString()
	journal := attendance.JournalRef{OperationID: uuid.NewString(), IntentSHA256: strings.Repeat("a", 64), ReceiptSHA256: strings.Repeat("b", 64), SourceEpoch: 1}
	c := attendance.ClassDisposition{Kind: attendance.DispositionHeld, BatchID: f.batch, LogicalClassID: class, ClassID: class, ClassRevision: 1, SourceManifestSHA256: strings.Repeat("c", 64), Journal: journal}
	ref := attendance.FinalAttendanceRef{EvaluationID: uuid.NewString(), Revision: 1, EvaluationSHA256: strings.Repeat("d", 64), BatchID: f.batch, LogicalClassID: class, ClassID: class, EnrollmentID: order.Order.ID, StudentID: f.student.Account.ID, ClassRevision: 1, Status: attendance.Present, AttendedMS: 100, TeachingMS: 100, RequiredMS: 45, PolicyVersion: certificates.EvaluatorVersion, SourceManifestSHA256: c.SourceManifestSHA256, Journal: journal}
	a := &certificateAttendanceDouble{current: true, classes: []attendance.ClassDisposition{c}, fence: attendance.CurrentFence{BatchID: f.batch, VerificationEpoch: 1, Classes: []attendance.ClassFence{{LogicalClassID: class, ClassID: class, ClassRevision: 1, SourceManifestSHA256: c.SourceManifestSHA256, Disposition: attendance.DispositionHeld}}}, refs: map[string][]attendance.FinalAttendanceRef{order.Order.ID: {ref}}}
	approval := certificates.Approval{Version: "TEST ONLY", Operator: "TEST ONLY Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY attendance", CompletionConvention: "approved_calendar_date", ImageID: "sha256:" + strings.Repeat("d", 64), ManifestSHA256: strings.Repeat("e", 64), RetentionPolicy: "TEST ONLY", RecordUntil: time.Now().Add(24 * time.Hour), DocumentUntil: time.Now().Add(12 * time.Hour), PublicUntil: time.Now().Add(12 * time.Hour)}
	s := NewCertificateStore(f.store.pool, f.store.accounts, f.pay, a, &liveTestJournal{records: map[string]string{}}, CertificateOptions{Approval: approval, FilesOrigin: "https://files.example.test", RateKey: []byte(strings.Repeat("r", 32))})
	h, err := certificates.CurriculumHash(f.batch, a.classes)
	if err != nil {
		t.Fatal(err)
	}
	change := certificates.Change{Key: uuid.NewString(), Kind: "finalize", BatchID: f.batch, CurriculumSHA256: h, CompletionDate: "2026-01-01"}
	objects := &certificateSQLObjects{bodies: map[string][]byte{}}
	renderer := &certificateSQLRenderer{approval: approval}
	return certificateLifecycleFixture{capacityFixture: f, cert: s, attendance: a, objects: objects, renderer: renderer, worker: certificates.Worker{Repository: s, Renderer: renderer, Objects: objects}, order: order.Order.ID, finalization: change}
}
func (f certificateLifecycleFixture) read(t *testing.T, task string) jobs.Message {
	t.Helper()
	var m jobs.Message
	var raw []byte
	if err := f.store.pool.QueryRow(f.ctx, "SELECT msg_id,read_count,message FROM app.read_certificate_job($1)", task).Scan(&m.ID, &m.ReadCount, &raw); err != nil {
		t.Fatal("read original task", err)
	}
	var body struct {
		Kind         string `json:"kind"`
		OperationKey string `json:"operation_key"`
	}
	if certificateDecode(raw, &body) != nil {
		t.Fatal("queue body")
	}
	m.Kind = body.Kind
	m.OperationKey = body.OperationKey
	return m
}
func (f certificateLifecycleFixture) run(t *testing.T, task string) {
	t.Helper()
	m := f.read(t, task)
	if err := f.worker.HandleWork(f.ctx, m); err != nil {
		t.Fatal("work", m.Kind, task, err)
	}
	if err := f.cert.Archive(f.ctx, m); err != nil {
		t.Fatal("archive", m.Kind, err)
	}
}
func (f certificateLifecycleFixture) issue(t *testing.T) certificates.Certificate {
	t.Helper()
	if _, err := f.cert.Change(f.ctx, f.session, f.finalization); err != nil {
		t.Fatal("finalization", err)
	}
	f.run(t, f.finalization.Key)
	evaluation := certificateTaskID(f.finalization.Key, "enrollment", f.order)
	f.run(t, evaluation)
	var render string
	if err := f.owner.QueryRow(f.ctx, "SELECT id FROM app.certificate_tasks WHERE source_operation=$1 AND kind='certificate_render'", certificateTaskID(evaluation, "operation", "evaluate")).Scan(&render); err != nil {
		t.Fatal(err)
	}
	f.run(t, render)
	page, err := f.cert.List(f.ctx, f.student, certificates.Query{Limit: 20})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("issued list", page, err)
	}
	return page.Items[0]
}
func TestDisposableCertificateIssueDownloadRevokeReissue(t *testing.T) {
	f := newCertificateLifecycleFixture(t)
	issued := f.issue(t)
	if issued.Status != "valid" || !issued.Download || f.renderer.calls != 1 {
		t.Fatal(issued, f.renderer.calls)
	}
	var public string
	if err := f.owner.QueryRow(f.ctx, "SELECT public_id FROM app.certificate_issues WHERE id=$1", issued.ID).Scan(&public); err != nil {
		t.Fatal(err)
	}
	if v, err := f.cert.Verify(f.ctx, public); err != nil || v.Status != "valid" {
		t.Fatal(v, err)
	}
	if _, err := f.cert.Get(f.ctx, f.session, issued.ID); !errors.Is(err, certificates.ErrNotFound) {
		t.Fatal("foreign owner", err)
	}
	before := map[string][]byte{}
	for k, b := range f.objects.bodies {
		before[k] = bytes.Clone(b)
	}
	grant, err := f.cert.Grant(f.ctx, f.student, issued.ID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(grant.URL)
	token := path.Base(u.Path)
	download := certificates.DownloadService{Repository: f.cert, Objects: f.objects}
	if got, err := download.Redeem(f.ctx, token); err != nil || !strings.HasSuffix(got.Filename, ".pdf") {
		t.Fatal("owned download", got.Filename, err)
	}
	if _, err := download.Redeem(f.ctx, token); err == nil {
		t.Fatal("replayed grant")
	}
	for _, attack := range []struct {
		name, expression string
		value            any
	}{
		{"foreign student", "$2::uuid", f.session.Account.ID},
		{"foreign session", "student_id", f.session.ID},
	} {
		student, session := "student_id", "session_id"
		if attack.name == "foreign student" {
			student = attack.expression
		} else {
			session = "$2::uuid"
		}
		_, err := f.owner.Exec(f.ctx, `INSERT INTO app.certificate_grants(token_hash,issue_id,student_id,session_id,authority_revision,session_generation,purpose,artifact_hash,status_history_id,expires_at,created_at,family_id) SELECT $1,issue_id,`+student+`,`+session+`,authority_revision,session_generation,purpose,artifact_hash,status_history_id,clock_timestamp()+interval '30 seconds',clock_timestamp(),family_id FROM app.certificate_grants LIMIT 1`, hashBytes([]byte(uuid.NewString())), attack.value)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23503" {
			t.Fatal(attack.name, err)
		}
	}
	revoke := certificates.Change{Key: uuid.NewString(), Kind: "revoke", BatchID: f.batch, FamilyID: issued.FamilyID, ExpectedRevision: issued.ExpectedRevision, Reason: "TEST ONLY confirmed correction", SourceRef: "TEST ONLY source"}
	receipt, err := f.cert.Change(f.ctx, f.session, revoke)
	if err != nil {
		t.Fatal("revoke", err)
	}
	if again, err := f.cert.Change(f.ctx, f.session, revoke); err != nil || again != receipt {
		t.Fatal("revoke replay", again, err)
	}
	if v, err := f.cert.Verify(f.ctx, public); err != nil || v.Status != "revoked" {
		t.Fatal(v, err)
	}
	if _, err := f.cert.Grant(f.ctx, f.student, issued.ID); err == nil {
		t.Fatal("revoked download")
	}
	reissue := certificates.Change{Key: uuid.NewString(), Kind: "correct_name", BatchID: f.batch, FamilyID: issued.FamilyID, ExpectedRevision: receipt.Revision, Reason: "TEST ONLY name correction", SourceRef: "TEST ONLY source", Name: "TEST ONLY Corrected Name"}
	if _, err = f.cert.Change(f.ctx, f.session, reissue); err != nil {
		t.Fatal("replacement request", err)
	}
	evaluation := certificateTaskID(reissue.Key, "replacement", issued.FamilyID)
	f.run(t, evaluation)
	var render string
	if err = f.owner.QueryRow(f.ctx, "SELECT id FROM app.certificate_tasks WHERE source_operation=$1 AND kind='certificate_render'", certificateTaskID(evaluation, "operation", "evaluate")).Scan(&render); err != nil {
		t.Fatal(err)
	}
	f.run(t, render)
	page, err := f.cert.List(f.ctx, f.student, certificates.Query{Limit: 20})
	if err != nil || len(page.Items) != 2 {
		t.Fatal(page, err)
	}
	active := 0
	for _, c := range page.Items {
		if c.Status == "valid" {
			active++
			if c.PreviousID != issued.ID || c.Serial == issued.Serial || c.Name != reissue.Name {
				t.Fatal("replacement identity", c)
			}
		}
	}
	if active != 1 || f.renderer.calls != 2 {
		t.Fatal(active, f.renderer.calls)
	}
	for k, b := range before {
		if !bytes.Equal(f.objects.bodies[k], b) {
			t.Fatal("original PDF changed")
		}
	}
	history, err := f.cert.History(f.ctx, f.session, f.batch, issued.FamilyID, certificates.Query{Limit: 20})
	if err != nil || len(history.Items) != 6 {
		t.Fatal("history", history, err)
	}
	if _, err = f.cert.History(f.ctx, f.student, f.batch, issued.FamilyID, certificates.Query{Limit: 20}); err == nil {
		t.Fatal("learner audit history")
	}
	progress, err := f.cert.Progress(f.ctx, f.student, "", certificates.Query{Limit: 20})
	if err != nil || len(progress.Items) != 1 || progress.Items[0].Status != "qualifying" {
		t.Fatal("progress", progress, err)
	}
}
func TestDisposableCertificateGrantRevocationDuringFetch(t *testing.T) {
	f := newCertificateLifecycleFixture(t)
	issued := f.issue(t)
	grant, err := f.cert.Grant(f.ctx, f.student, issued.ID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(grant.URL)
	f.objects.afterGet = func() {
		_, err := f.cert.Change(f.ctx, f.session, certificates.Change{Key: uuid.NewString(), Kind: "revoke", BatchID: f.batch, FamilyID: issued.FamilyID, ExpectedRevision: issued.ExpectedRevision, Reason: "TEST ONLY correction during fetch", SourceRef: "TEST ONLY source"})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = (certificates.DownloadService{Repository: f.cert, Objects: f.objects}).Redeem(f.ctx, path.Base(u.Path)); err == nil {
		t.Fatal("revoked PDF exposed after fetch")
	}
}
func TestDisposableCertificateOriginalLeaseAndNoRenewal(t *testing.T) {
	f, s, c, _ := newCertificateFinalizationFixture(t)
	if _, err := s.Change(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	var m jobs.Message
	var body []byte
	if err := f.store.pool.QueryRow(f.ctx, "SELECT msg_id,read_count,message FROM app.read_certificate_job($1)", c.Key).Scan(&m.ID, &m.ReadCount, &body); err != nil {
		t.Fatal(err)
	}
	m.Kind = "certificate_evaluate"
	m.OperationKey = c.Key
	first, err := s.ClaimWork(f.ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.ClaimWork(f.ctx, m)
	if err != nil || !first.Equal(again) {
		t.Fatal("deadline renewed", first, again, err)
	}
	changed := m
	changed.ReadCount++
	if _, err = s.ClaimWork(f.ctx, changed); err == nil {
		t.Fatal("wrong delivery")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimWork(f.ctx, m); err == nil {
		t.Fatal("stale lease")
	}
	if err = s.Archive(f.ctx, m); err == nil {
		t.Fatal("stale archive")
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", m.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("original delivery removed", count, err)
	}
}
