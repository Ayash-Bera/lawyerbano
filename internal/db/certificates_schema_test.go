package db

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableCertificateSchema(t *testing.T) {
	f := newLiveTestFixture(t)
	for _, table := range []string{"certificate_operations", "certificate_finalizations", "certificate_acceptances", "certificate_issues", "certificate_status_history", "certificate_artifacts", "certificate_render_digests", "certificate_tasks", "certificate_grants", "certificate_families"} {
		var rls, forced bool
		if err := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&rls, &forced); err != nil || !rls || !forced {
			t.Fatal(table, rls, forced, err)
		}
		if _, err := f.store.pool.Exec(f.ctx, "SELECT count(*) FROM app."+table); err != nil {
			t.Fatal(table, err)
		}
		if _, err := f.store.pool.Exec(f.ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime delete allowed", table)
		}
	}
	for _, table := range []string{"certificate_finalizations", "certificate_acceptances", "certificate_issues", "certificate_status_history", "certificate_artifacts", "certificate_render_digests", "certificate_tasks"} {
		column := "id"
		if table == "certificate_artifacts" || table == "certificate_render_digests" {
			column = "issue_id"
		}
		if _, err := f.store.pool.Exec(f.ctx, "UPDATE app."+table+" SET "+column+"="+column); err == nil {
			t.Fatal("runtime update allowed", table)
		}
	}
	down, err := migrations.ReadFile("migrations/000037_certificates.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	countedDown, err := migrations.ReadFile("migrations/000050_certificate_counted.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	countedUp, err := migrations.ReadFile("migrations/000050_certificate_counted.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(countedDown)); err != nil {
		t.Fatal("050 down before 037", err)
	}
	up, err := migrations.ReadFile("migrations/000037_certificates.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(down)); err != nil {
		t.Fatal("037 down", err)
	}
	if _, err = f.owner.Exec(f.ctx, string(up)); err != nil {
		t.Fatal("037 up again", err)
	}
	if _, err = f.owner.Exec(f.ctx, string(countedUp)); err != nil {
		t.Fatal("050 up after 037", err)
	}
}

type certificateAttendanceDouble struct {
	classes []attendance.ClassDisposition
	fence   attendance.CurrentFence
	current bool
	refs    map[string][]attendance.FinalAttendanceRef
}

func (a *certificateAttendanceDouble) ProofFinalization(context.Context, string) ([]attendance.ClassDisposition, attendance.CurrentFence, error) {
	return a.classes, a.fence, nil
}
func (a *certificateAttendanceDouble) ProofEnrollment(_ context.Context, batch, order string) ([]attendance.FinalAttendanceRef, attendance.CurrentFence, error) {
	refs, ok := a.refs[order]
	if !ok || !a.current || batch != a.fence.BatchID {
		return nil, attendance.CurrentFence{}, certificates.ErrUnavailable
	}
	fence := a.fence
	fence.Classes = append([]attendance.ClassFence(nil), a.fence.Classes...)
	for n := range fence.Classes {
		fence.Classes[n].Heads = nil
		for _, r := range refs {
			if r.LogicalClassID == fence.Classes[n].LogicalClassID {
				fence.Classes[n].Heads = []attendance.HeadFence{{EnrollmentID: order, EvaluationID: r.EvaluationID, EvaluationSHA256: r.EvaluationSHA256, Revision: r.Revision, ReviewRevision: r.ReviewRevision}}
			}
		}
	}
	return refs, fence, nil
}
func (a *certificateAttendanceDouble) ResolveFinalAttendance(_ context.Context, ref attendance.FinalAttendanceRef) (attendance.FinalAttendanceRef, error) {
	for _, r := range a.refs[ref.EnrollmentID] {
		if r == ref {
			return r, nil
		}
	}
	return attendance.FinalAttendanceRef{}, certificates.ErrUnavailable
}
func (a *certificateAttendanceDouble) PrepareCertificateFence(_ context.Context, fence attendance.CurrentFence) (func(context.Context, pgx.Tx) error, error) {
	if !a.current {
		return nil, certificates.ErrStale
	}
	want := certificateJSON(fence)
	return func(context.Context, pgx.Tx) error {
		if !a.current {
			return certificates.ErrStale
		}
		var original attendance.CurrentFence
		if certificateDecode(want, &original) != nil {
			return certificates.ErrRecovery
		}
		current := a.fence
		current.CurriculumRevision = original.CurriculumRevision
		current.CurriculumSHA256 = original.CurriculumSHA256
		current.Classes = append([]attendance.ClassFence(nil), a.fence.Classes...)
		if len(current.Classes) != len(original.Classes) {
			return certificates.ErrStale
		}
		for n, c := range original.Classes {
			current.Classes[n].Heads = nil
			for _, head := range c.Heads {
				for _, ref := range a.refs[head.EnrollmentID] {
					if ref.LogicalClassID == c.LogicalClassID {
						current.Classes[n].Heads = append(current.Classes[n].Heads, attendance.HeadFence{EnrollmentID: ref.EnrollmentID, EvaluationID: ref.EvaluationID, EvaluationSHA256: ref.EvaluationSHA256, Revision: ref.Revision, ReviewRevision: ref.ReviewRevision, PendingReview: ref.Status == attendance.PendingReview})
					}
				}
			}
		}
		if !bytes.Equal(certificateJSON(current), want) {
			return certificates.ErrStale
		}
		return nil
	}, nil
}
func newCertificateFinalizationFixture(t *testing.T) (liveTestFixture, *CertificateStore, certificates.Change, *certificateAttendanceDouble) {
	f := newLiveTestFixture(t)
	course, batch, class := uuid.NewString(), uuid.NewString(), uuid.NewString()
	_, err := f.owner.Exec(f.ctx, `INSERT INTO app.courses(id,slug,title,summary,description) VALUES($1,$2,'TEST ONLY Course','TEST ONLY','TEST ONLY')`, course, "test-"+course)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.owner.Exec(f.ctx, `INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at,price_paise) VALUES($1,$2,'TEST ONLY Batch',clock_timestamp()+interval '2 days',clock_timestamp()-interval '1 day',clock_timestamp()+interval '1 day',100)`, batch, course)
	if err != nil {
		t.Fatal(err)
	}
	j := attendance.JournalRef{OperationID: uuid.NewString(), IntentSHA256: strings.Repeat("a", 64), ReceiptSHA256: strings.Repeat("b", 64), SourceEpoch: 1}
	c := attendance.ClassDisposition{Kind: attendance.DispositionHeld, BatchID: batch, LogicalClassID: class, ClassID: class, ClassRevision: 1, SourceManifestSHA256: strings.Repeat("c", 64), Journal: j}
	a := &certificateAttendanceDouble{classes: []attendance.ClassDisposition{c}, fence: attendance.CurrentFence{BatchID: batch, VerificationEpoch: 1, Classes: []attendance.ClassFence{{LogicalClassID: class, ClassID: class, ClassRevision: 1, SourceManifestSHA256: c.SourceManifestSHA256, Disposition: attendance.DispositionHeld}}}, current: true}
	journal := &liveTestJournal{records: map[string]string{}}
	approval := certificates.Approval{Version: "TEST ONLY", Operator: "TEST ONLY Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY attendance wording", CompletionConvention: "approved_calendar_date", ImageID: "sha256:" + strings.Repeat("d", 64), ManifestSHA256: strings.Repeat("e", 64), RetentionPolicy: "TEST ONLY", RecordUntil: time.Now().Add(24 * time.Hour), DocumentUntil: time.Now().Add(12 * time.Hour), PublicUntil: time.Now().Add(12 * time.Hour)}
	store := NewCertificateStore(f.store.pool, f.store.accounts, nil, a, journal, CertificateOptions{Approval: approval, FilesOrigin: "https://files.example.test", RateKey: []byte(strings.Repeat("r", 32))})
	hash, err := certificates.CurriculumHash(batch, a.classes)
	if err != nil {
		t.Fatal(err)
	}
	change := certificates.Change{Key: uuid.NewString(), Kind: "finalize", BatchID: batch, CurriculumSHA256: hash, CompletionDate: "2026-01-01"}
	return f, store, change, a
}
func TestDisposableCertificateFinalizationReplay(t *testing.T) {
	f, s, c, a := newCertificateFinalizationFixture(t)
	first, err := s.Change(f.ctx, f.session, c)
	if err != nil {
		t.Fatal("finalize", err)
	}
	if first.State != "confirmed" || first.ResourceID != c.Key || first.Revision != 1 {
		t.Fatal(first)
	}
	a.current = false
	replay, err := s.Change(f.ctx, f.session, c)
	if err != nil || replay != first {
		t.Fatal("confirmed original replay after newer evidence", replay, err)
	}
	changed := c
	changed.CompletionDate = "2026-01-02"
	if _, err = s.Change(f.ctx, f.session, changed); err == nil {
		t.Fatal("changed key payload accepted")
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_finalizations WHERE batch_id=$1", c.BatchID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.certificate_finalizations SET snapshot=snapshot WHERE id=$1", c.Key); err == nil {
		t.Fatal("owner rewrote immutable finalization")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.certificate_operations SET result=result WHERE id=$1", c.Key); err == nil {
		t.Fatal("owner rewrote confirmed receipt")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.certificate_tasks SET admission_until=admission_until+interval '1 second' WHERE id=$1", c.Key); err == nil {
		t.Fatal("task allowance renewed")
	}
}
func TestDisposableCertificateOriginalReceiptRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f, s, c, _ := newCertificateFinalizationFixture(t)
			journal := s.journal.(*liveTestJournal)
			journal.fail = stage
			if _, err := s.Change(f.ctx, f.session, c); err == nil {
				t.Fatal("missing independent receipt succeeded")
			}
			journal.fail = ""
			if _, err := s.Change(f.ctx, f.session, c); err != nil {
				t.Fatal("same key reconciliation", err)
			}
			if _, err := s.proof(f.ctx, "", ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}
