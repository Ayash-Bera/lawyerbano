package certificateruntime

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

var ErrReleaseUnapproved = errors.New("certificate release has not been approved")

type Readiness struct {
	counted  db.CertificateCountedReadiness
	recovery db.CertificateRecoveryReadiness
}

func (v Readiness) validate(r *Runtime) error {
	if r == nil || r.pool == nil || r.store == nil || v.counted.ValidateFor(r.store) != nil || v.recovery.ValidateFor(r.pool) != nil || v.counted.Epoch() != v.recovery.Epoch() || v.counted.Revision() != v.recovery.CertificateRevision() {
		return ErrCoverageUnavailable
	}
	return nil
}

func (v Readiness) Epoch() int64         { return v.counted.Epoch() }
func (v Readiness) CheckpointID() string { return v.recovery.CheckpointID() }

// Readiness checks compatibility and held restore evidence without releasing the target.
func (r *Runtime) CheckReadiness(parent context.Context) (Readiness, error) {
	var empty Readiness
	if parent == nil || r == nil || r.pool == nil || r.store == nil || r.recovery.ValidateConfiguration() != nil {
		return empty, ErrCoverageUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, recovery.RestoreBudget)
	defer cancel()
	counted, err := r.store.CheckCountedReadiness(ctx)
	if err != nil {
		return empty, errors.Join(ErrCoverageUnavailable, err)
	}
	coverage, err := db.CheckCertificateRecoveryReady(ctx, r.pool, r.recovery, r.restore)
	if err != nil {
		return empty, errors.Join(ErrCoverageUnavailable, err)
	}
	result := Readiness{counted: counted, recovery: coverage}
	if err = result.validate(r); err != nil || ctx.Err() != nil {
		return empty, errors.Join(ErrCoverageUnavailable, err, ctx.Err())
	}
	return result, nil
}

func (r *Runtime) Activate(ctx context.Context) error {
	if r == nil || r.store == nil {
		return certificates.ErrUnavailable
	}
	r.activationMu.Lock()
	defer r.activationMu.Unlock()
	r.activation.Store(nil)
	if !r.release {
		return ErrReleaseUnapproved
	}
	ready, err := r.CheckReadiness(ctx)
	if err != nil {
		return err
	}
	r.activation.Store(&ready)
	return nil
}

func (r *Runtime) Deactivate() {
	if r == nil {
		return
	}
	r.activationMu.Lock()
	defer r.activationMu.Unlock()
	r.activation.Store(nil)
}
