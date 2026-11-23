package db

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestCertificateOriginalWindow(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	valid := certificateIntent{CreatedAt: start.Add(time.Minute), AdmittedAt: start, AdmissionUntil: start.Add(certificates.AdmissionLifetime), PreparedUntil: start.Add(3 * time.Minute)}
	for _, test := range []struct {
		name   string
		change func(*certificateIntent)
	}{
		{"renewed admission", func(i *certificateIntent) { i.AdmissionUntil = i.AdmissionUntil.Add(time.Second) }},
		{"pre-admission", func(i *certificateIntent) { i.CreatedAt = start.Add(-time.Second) }},
		{"expired admission", func(i *certificateIntent) { i.CreatedAt = i.AdmissionUntil }},
		{"renewed preparation", func(i *certificateIntent) { i.PreparedUntil = i.PreparedUntil.Add(time.Second) }},
		{"empty preparation", func(i *certificateIntent) { i.PreparedUntil = i.CreatedAt }},
	} {
		t.Run(test.name, func(t *testing.T) {
			i := valid
			test.change(&i)
			if validCertificateWindow(i) {
				t.Fatal("invalid window accepted")
			}
		})
	}
	if !validCertificateWindow(valid) {
		t.Fatal("original window denied")
	}
}

func TestCertificateRejectedReceiptCannotAuthorizeCandidate(t *testing.T) {
	candidate := certificateJSON(struct{ ID string }{"original"})
	o := certificateOperation{State: "confirmed", Intent: certificateJSON(certificateIntent{Candidate: candidate})}
	o.Result = certificateJSON(certificateResult{Error: "operation_aborted", Receipt: certificates.Receipt{State: "rejected"}, Data: candidate})
	if _, err := certificateConfirmedCandidate(o); err == nil {
		t.Fatal("rejected original became candidate authority")
	}
	o.Result = certificateJSON(certificateResult{Receipt: certificates.Receipt{State: "confirmed"}, Data: candidate})
	if _, err := certificateConfirmedCandidate(o); err != nil {
		t.Fatal("confirmed original candidate", err)
	}
}

func TestDisposableCertificateInheritedAdmission(t *testing.T) {
	f := newCertificateLifecycleFixture(t)
	issued := f.issue(t)
	if issued.FamilyHeadID != issued.ID {
		t.Fatal("current family head", issued)
	}
	review, err := f.cert.Review(f.ctx, f.session, f.batch, certificates.Query{Limit: 20})
	if err != nil || !review.CanManage {
		t.Fatal("current mutation authority", review, err)
	}
	var renewed int
	err = f.owner.QueryRow(f.ctx, `SELECT count(*) FROM app.certificate_tasks t JOIN app.certificate_operations root ON root.id=$1
 WHERE t.batch_id=$2 AND (t.admitted_at<>root.admitted_at OR t.admission_until<>root.admission_until)`, f.finalization.Key, f.batch).Scan(&renewed)
	if err != nil || renewed != 0 {
		t.Fatal("descendant renewed original admission", renewed, err)
	}
	if _, err = f.cert.proof(f.ctx, "", ""); err != nil {
		t.Fatal("deadline receipt binding", err)
	}
}

// This constructs an isolated historical snapshot before replaying its original evidence.
func certificateHistoricalWindow(t *testing.T, ctx context.Context, owner *pgx.Conn, j *liveTestJournal, id string) certificateOperation {
	t.Helper()
	o, err := scanCertificateOperation(owner.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", id))
	if err != nil {
		t.Fatal(err)
	}
	var in certificateIntent
	if certificateDecode(o.Intent, &in) != nil {
		t.Fatal("original intent")
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	in.CreatedAt = now.Add(-3 * time.Minute)
	in.AdmittedAt = in.CreatedAt
	in.AdmissionUntil = in.AdmittedAt.Add(certificates.AdmissionLifetime)
	in.PreparedUntil = in.CreatedAt.Add(certificates.PreparedLifetime)
	o.Intent = certificateJSON(in)
	o.CreatedAt, o.AdmittedAt, o.AdmissionUntil, o.PreparedUntil = in.CreatedAt, in.AdmittedAt, in.AdmissionUntil, in.PreparedUntil
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "ALTER TABLE app.certificate_operations DISABLE TRIGGER certificate_operation_immutable"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "UPDATE app.certificate_operations SET intent=$2,created_at=$3,admitted_at=$4,admission_until=$5,prepared_until=$6 WHERE id=$1", id, o.Intent, o.CreatedAt, o.AdmittedAt, o.AdmissionUntil, o.PreparedUntil); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "ALTER TABLE app.certificate_operations ENABLE TRIGGER certificate_operation_immutable"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	j.mu.Lock()
	if _, ok := j.records[id+"intent"]; ok {
		j.records[id+"intent"] = string(o.Intent)
	}
	if _, ok := j.records[id+"applied"]; ok {
		j.records[id+"applied"] = string(certificateReceipt(o))
	}
	j.mu.Unlock()
	return o
}

func TestDisposableCertificatePreparedAbortRecovery(t *testing.T) {
	f, s, c, _ := newCertificateFinalizationFixture(t)
	j := s.journal.(*liveTestJournal)
	j.fail = "intent"
	if _, err := s.Change(f.ctx, f.session, c); err == nil {
		t.Fatal("missing intent succeeded")
	}
	original := certificateHistoricalWindow(t, f.ctx, f.owner, j, c.Key)
	j.fail = "applied"
	if err := s.ReconcileCertificates(f.ctx); err == nil {
		t.Fatal("missing abort receipt succeeded")
	}
	if _, err := s.Change(f.ctx, f.session, c); err == nil {
		t.Fatal("pending abort applied original candidate")
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_finalizations WHERE id=$1", c.Key).Scan(&count); err != nil || count != 0 {
		t.Fatal("aborted candidate finalized", count, err)
	}
	j.fail = ""
	if err := s.ReconcileCertificates(f.ctx); err != nil {
		t.Fatal("same original abort recovery", err)
	}
	closed, err := scanCertificateOperation(f.owner.QueryRow(f.ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", c.Key))
	if err != nil || closed.State != "confirmed" || !bytes.Equal(original.Intent, closed.Intent) {
		t.Fatal("original abort identity", closed.State, err)
	}
	if _, err = s.Change(f.ctx, f.session, c); !errors.Is(err, certificates.ErrExhausted) {
		t.Fatal("aborted original replay", err)
	}
	if err = s.ReconcileCertificates(f.ctx); err != nil {
		t.Fatal("abort replay", err)
	}
	if _, err = s.proof(f.ctx, "", ""); err != nil {
		t.Fatal("abort independent receipt", err)
	}
	c.Key = uuid.NewString()
	if _, err = s.Change(f.ctx, f.session, c); err != nil {
		t.Fatal("explicit new reviewed command", err)
	}
}

func TestDisposableCertificateAppliedOutcomeNeverRewritten(t *testing.T) {
	f, s, c, _ := newCertificateFinalizationFixture(t)
	j := s.journal.(*liveTestJournal)
	j.fail = "applied"
	if _, err := s.Change(f.ctx, f.session, c); err == nil {
		t.Fatal("missing applied receipt succeeded")
	}
	original := certificateHistoricalWindow(t, f.ctx, f.owner, j, c.Key)
	j.fail = ""
	if err := s.ReconcileCertificates(f.ctx); !errors.Is(err, certificates.ErrExhausted) {
		t.Fatal("applied outcome silently settled", err)
	}
	if _, err := s.Change(f.ctx, f.session, c); !errors.Is(err, certificates.ErrExhausted) {
		t.Fatal("expired original resumed", err)
	}
	current, err := scanCertificateOperation(f.owner.QueryRow(f.ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", c.Key))
	if err != nil || current.State != "applied" || !bytes.Equal(current.Result, original.Result) || !bytes.Equal(current.Intent, original.Intent) {
		t.Fatal("applied outcome rewritten", err)
	}
}
