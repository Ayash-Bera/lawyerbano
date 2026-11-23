package db

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/jackc/pgx/v5"
)

func validCertificateWindow(i certificateIntent) bool {
	return !i.CreatedAt.IsZero() && !i.AdmittedAt.IsZero() &&
		!i.CreatedAt.Before(i.AdmittedAt) && i.CreatedAt.Before(i.AdmissionUntil) &&
		i.AdmissionUntil.Equal(i.AdmittedAt.Add(certificates.AdmissionLifetime)) &&
		i.PreparedUntil.After(i.CreatedAt) && !i.PreparedUntil.After(i.CreatedAt.Add(certificates.PreparedLifetime)) &&
		!i.PreparedUntil.After(i.AdmissionUntil)
}

func prepareCertificateWindow(ctx context.Context, tx pgx.Tx, i *certificateIntent) error {
	now, err := certificateTime(ctx, tx)
	if err != nil {
		return err
	}
	i.CreatedAt, i.AdmittedAt = now, now
	i.AdmissionUntil = now.Add(certificates.AdmissionLifetime)
	i.PreparedUntil = now.Add(certificates.PreparedLifetime)
	if i.TaskID != "" {
		t, err := loadCertificateTask(ctx, tx, i.TaskID)
		if err != nil {
			return err
		}
		i.AdmittedAt, i.AdmissionUntil = t.AdmittedAt, t.AdmissionUntil
		if t.Deadline.IsZero() {
			return certificates.ErrStale
		}
		if t.Deadline.Before(i.PreparedUntil) {
			i.PreparedUntil = t.Deadline
		}
	}
	if i.AdmissionUntil.Before(i.PreparedUntil) {
		i.PreparedUntil = i.AdmissionUntil
	}
	if !validCertificateWindow(*i) {
		return certificates.ErrExhausted
	}
	return nil
}

func checkCertificateWindowAt(ctx context.Context, tx pgx.Tx, until time.Time) error {
	if until.IsZero() {
		return nil
	}
	var current bool
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()<$1", until).Scan(&current); err != nil {
		return err
	}
	if !current {
		return certificates.ErrExhausted
	}
	return ctx.Err()
}
