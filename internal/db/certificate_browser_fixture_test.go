package db

import (
	"context"
	"os"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func CertificateBrowserRecovery(t *testing.T, ctx context.Context, store *CertificateStore) (*CertificateRestoreAdapter, recovery.RestoreContract, certificates.Approval) {
	t.Helper()
	owner, err := certificateRestoreOwnerPool(ctx, os.Getenv("TEST_MIGRATION_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	_, journals := certificateRestoreRecordedJournals(t, ctx, store)
	adapter, request, _, _ := certificateRestoreDrill(t, ctx, owner, journals, CertificateRecoveryAssets{AttendanceCipher: store.attendance.(*AttendanceStore).cipher})
	if err = adapter.QuarantineCertificateRestore(ctx, request); err != nil {
		t.Fatal("browser held restore", err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	if _, err = CheckCertificateRecoveryReady(ctx, store.pool, adapter, request); err != nil {
		t.Fatal("browser recovery readiness", err)
	}
	return adapter, request, store.options.Approval
}
