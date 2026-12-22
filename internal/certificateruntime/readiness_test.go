package certificateruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
)

func TestCertificateReleaseRequiresExplicitCompleteEvidence(t *testing.T) {
	c, d := constructorFixture(t)
	r, err := New(c, d)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Activate(context.Background()); !errors.Is(err, ErrReleaseUnapproved) {
		t.Fatal("unapproved activation", err)
	}
	d.ReleaseApproved = true
	r, err = New(c, d)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Activate(context.Background()); !errors.Is(err, ErrCoverageUnavailable) || r.API() != nil {
		t.Fatal("approval replaced recovery evidence", err)
	}
	if _, err = r.CheckReadiness(nil); !errors.Is(err, ErrCoverageUnavailable) {
		t.Fatal("missing context accepted", err)
	}
	if err = (Readiness{}).validate(r); !errors.Is(err, ErrCoverageUnavailable) {
		t.Fatal("zero readiness accepted", err)
	}
	r.activation.Store(&Readiness{})
	if err = r.ActivationError(); !errors.Is(err, ErrCoverageUnavailable) || r.API() != nil {
		t.Fatal("zero readiness exposed runtime", err)
	}
	if worker, err := r.Worker(nil); !errors.Is(err, ErrCoverageUnavailable) || worker.Queue != nil || worker.Handle != nil {
		t.Fatal("incomplete readiness exposed queue")
	}
	if err = r.Reconcile(context.Background()); !errors.Is(err, ErrCoverageUnavailable) {
		t.Fatal("incomplete readiness reached reconciliation", err)
	}
	if err = (*Runtime)(nil).Activate(context.Background()); !errors.Is(err, certificates.ErrUnavailable) {
		t.Fatal("missing runtime", err)
	}
}

func TestCertificateRecoveryAdapterCannotBeZeroValue(t *testing.T) {
	c, d := constructorFixture(t)
	d.ReleaseApproved = true
	d.Recovery = &db.CertificateRestoreAdapter{}
	r, err := New(c, d)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Activate(context.Background()); !errors.Is(err, ErrCoverageUnavailable) || r.API() != nil {
		t.Fatal("empty recovery adapter activated runtime", err)
	}
}
