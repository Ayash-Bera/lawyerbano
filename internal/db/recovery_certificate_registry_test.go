package db_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func (j *testEvidence) ReadInventory(ctx context.Context, epoch int64) ([]recovery.Evidence, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if epoch != 1 {
		return nil, recovery.ErrHeld
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	result := []recovery.Evidence{}
	for key, body := range j.records {
		if len(key) < 37 {
			return nil, recovery.ErrHeld
		}
		id, stage := key[:36], key[36:]
		var header struct{ Kind string }
		if json.Unmarshal([]byte(j.records[id+"intent"]), &header) != nil || header.Kind == "" {
			return nil, recovery.ErrHeld
		}
		kind := header.Kind
		switch kind {
		case "finalize", "evaluate", "render", "render_reserve", "revoke", "reissue", "correct_name", "command_close", "command_fence":
			kind = "certificate_" + kind
		}
		result = append(result, recovery.Evidence{OperationID: id, Kind: kind, Stage: stage, Body: []byte(body)})
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].OperationID+result[i].Stage < result[j].OperationID+result[j].Stage
	})
	return result, nil
}
func certificateRecoveryActualFixture(t *testing.T) (attendancePipelineFixture, *db.CertificateStore, certificates.Change, *certificateBuilderObjects) {
	t.Helper()
	fixture := newAttendancePipelineFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	fixture.f.ctx = ctx
	f, source := fixture.f, fixture.store
	if _, err := source.Reconcile(f.ctx, f.sa, uuid.NewString(), f.class, attendance.ReconcileRequest{ExpectedClassRevision: 1, Reason: "TEST ONLY retained recovery proof"}); err != nil {
		t.Fatal(err)
	}
	queue := db.NewAttendanceQueue(source)
	message, err := queue.Next(f.ctx)
	if err != nil || message == nil {
		t.Fatal("attendance task", err)
	}
	worker := attendance.Worker{Repository: source, Reports: fixture.reports}
	if err = worker.HandleWork(f.ctx, *message); err != nil {
		t.Fatal("attendance publication", err)
	}
	if err = queue.Archive(f.ctx, *message); err != nil {
		t.Fatal(err)
	}
	classes, _, err := source.ProofFinalization(f.ctx, f.request.BatchID)
	if err != nil {
		t.Fatal("finalization proof", err)
	}
	curriculum, err := certificates.CurriculumHash(f.request.BatchID, classes)
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().UTC().Add(24 * time.Hour)
	approval := certificates.Approval{Version: "TEST ONLY", Operator: "TEST ONLY Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY attendance", CompletionConvention: "approved_calendar_date", ImageID: "sha256:" + strings.Repeat("d", 64), ManifestSHA256: strings.Repeat("e", 64), RetentionPolicy: "TEST ONLY", RecordUntil: until, DocumentUntil: until, PublicUntil: until}
	cipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{36}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store, err := db.NewCertificateBackend(f.pool, f.accounts, f.financeFixture.store, f.store, cipher, &testEvidence{records: map[string]string{}}, db.CertificateOptions{Approval: approval, FilesOrigin: "https://files.example.test", RateKey: bytes.Repeat([]byte{18}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	change := certificates.Change{Key: uuid.NewString(), Kind: "finalize", BatchID: f.request.BatchID, CurriculumSHA256: curriculum, CompletionDate: "2026-01-01"}
	objects := &certificateBuilderObjects{bodies: map[string][]byte{}}
	t.Cleanup(func() {
		if _, err := f.owner.Exec(context.Background(), "TRUNCATE app.certificate_operations CASCADE"); err != nil {
			t.Error(err)
		}
	})
	return fixture, store, change, objects
}
func certificateRecoveryCommand(change certificates.Change) certificates.CommandRequest {
	body := fmt.Sprintf("{%q:0,%q:%q,%q:%q}", "expected_revision", "curriculum_sha256", change.CurriculumSHA256, "completion_date", change.CompletionDate)
	return certificates.CommandRequest{Change: change, Generation: 1, Body: body}
}
func TestDisposableCertificateRecoveryCountedRestore(t *testing.T) {
	fixture, store, change, _ := certificateRecoveryActualFixture(t)
	db.CertificateRecoveryCountedRestoreTest(t, fixture.f.ctx, store, fixture.f.sa, certificateRecoveryCommand(change))
}
func TestDisposableCertificateRecoveryHeldRestore(t *testing.T) {
	fixture, store, change, objects := certificateRecoveryActualFixture(t)
	f := fixture.f
	if _, err := store.ChangeCommand(f.ctx, f.sa, certificateRecoveryCommand(change)); err != nil {
		t.Fatal("counted finalization", err)
	}
	until := time.Now().UTC().Add(24 * time.Hour)
	approval := certificates.Approval{ImageID: "sha256:" + strings.Repeat("d", 64), ManifestSHA256: strings.Repeat("e", 64), RecordUntil: until}
	worker := certificates.Worker{Repository: store, Renderer: &certificateBuilderRenderer{approval: approval}, Objects: objects}
	for n := 0; n < 3; n++ {
		message, err := store.Next(f.ctx)
		if err != nil || message == nil {
			t.Fatal("certificate task", n, err)
		}
		if err = worker.HandleWork(f.ctx, *message); err != nil {
			t.Fatal("certificate worker", n, err)
		}
		if err = store.Archive(f.ctx, *message); err != nil {
			t.Fatal("certificate archive", err)
		}
	}
	page, err := store.List(f.ctx, f.session, certificates.Query{Limit: 20})
	if err != nil || len(page.Items) != 1 {
		t.Fatal("issued certificate", err)
	}
	if _, err = store.Grant(f.ctx, f.session, page.Items[0].ID); err != nil {
		t.Fatal("retained grant", err)
	}
	db.CertificateRecoveryHeldRestoreTest(t, f.ctx, store, f.sa, change.Key, objects)
}
