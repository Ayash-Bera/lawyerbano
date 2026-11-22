package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *IdentityStore) EnsureSecurity(ctx context.Context, key identity.Key, now time.Time, maxAge time.Duration, fetch func(context.Context) (identity.SecurityState, error)) (identity.SecuritySnapshot, error) {
	if s.journal == nil {
		return identity.SecuritySnapshot{}, identity.ErrRecoveryUnavailable
	}
	leaseID := uuid.NewString()
	claimed := false
	snapshot, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (identity.SecuritySnapshot, error) {
		if err := s.lockGuard(ctx, tx); err != nil {
			return identity.SecuritySnapshot{}, err
		}
		if _, err := securityEpochAt(ctx, tx); err != nil {
			return identity.SecuritySnapshot{}, err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO app.identity_security(issuer,subject) VALUES($1,$2) ON CONFLICT DO NOTHING", key.Issuer, key.Subject); err != nil {
			return identity.SecuritySnapshot{}, err
		}
		var v identity.SecuritySnapshot
		var checked, until, floor *time.Time
		var lease *string
		if err := tx.QueryRow(ctx, `SELECT exists_at_provider,blocked,password_reset,checked_at,revision,lease_id,lease_until,password_reset_floor_at FROM app.identity_security WHERE issuer=$1 AND subject=$2 FOR UPDATE`, key.Issuer, key.Subject).Scan(&v.Exists, &v.Blocked, &v.PasswordReset, &checked, &v.Revision, &lease, &until, &floor); err != nil {
			return v, err
		}
		if _, err := passwordFloorProjectionAt(ctx, tx, key); err != nil {
			return v, err
		}
		if checked != nil {
			v.CheckedAt = *checked
			if !now.Before(*checked) && now.Sub(*checked) < maxAge && passwordFloorAllows(v.PasswordReset, floor) {
				return v, nil
			}
		}
		if lease != nil && until != nil && now.Before(*until) {
			return v, identity.ErrSecurityUnavailable
		}
		_, err := tx.Exec(ctx, "UPDATE app.identity_security SET lease_id=$3,lease_until=$4 WHERE issuer=$1 AND subject=$2", key.Issuer, key.Subject, leaseID, now.Add(30*time.Second))
		claimed = err == nil
		return v, err
	})
	if err != nil || !claimed {
		return snapshot, err
	}
	fresh, err := fetch(ctx)
	if err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		cleanupErr := withTxErr(cleanup, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE app.identity_security SET lease_id=NULL,lease_until=NULL WHERE issuer=$1 AND subject=$2 AND lease_id=$3", key.Issuer, key.Subject, leaseID)
			return err
		})
		return identity.SecuritySnapshot{}, errors.Join(identity.ErrSecurityUnavailable, cleanupErr)
	}
	_, err = s.critical(ctx, leaseID, "security_snapshot", "", "", map[string]any{"issuer": key.Issuer, "subject": key.Subject, "revision": snapshot.Revision + 1, "state": fresh, "checked_at": now}, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		var accountID string
		err := tx.QueryRow(ctx, "SELECT id FROM app.accounts WHERE provider_issuer=$1 AND provider_subject=$2", key.Issuer, key.Subject).Scan(&accountID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return operationResult{}, err
		}
		if accountID != "" {
			if err := lockAnchors(ctx, tx, true, accountID); err != nil {
				return operationResult{}, err
			}
		}
		var currentRevision uint64
		var lease *string
		var until, floor *time.Time
		if err := tx.QueryRow(ctx, "SELECT revision,lease_id,lease_until,password_reset_floor_at FROM app.identity_security WHERE issuer=$1 AND subject=$2 FOR UPDATE", key.Issuer, key.Subject).Scan(&currentRevision, &lease, &until, &floor); err != nil {
			return operationResult{}, err
		}
		if currentRevision != snapshot.Revision || lease == nil || *lease != leaseID || until == nil || !time.Now().Before(*until) {
			return operationResult{}, identity.ErrSessionStale
		}
		if !passwordFloorAllows(fresh.PasswordReset, floor) {
			return operationResult{}, identity.ErrSecurityUnavailable
		}
		if _, err := tx.Exec(ctx, `UPDATE app.identity_security SET exists_at_provider=$3,blocked=$4,password_reset=$5,checked_at=$6,revision=revision+1,lease_id=NULL,lease_until=NULL WHERE issuer=$1 AND subject=$2`, key.Issuer, key.Subject, fresh.Exists, fresh.Blocked, fresh.PasswordReset, now); err != nil {
			return operationResult{}, err
		}
		if accountID != "" {
			if _, err := tx.Exec(ctx, `UPDATE app.identity_sessions SET revoked=true WHERE account_id=$1 AND (NOT $2 OR $3 OR password_reset_baseline<>$4)`, accountID, fresh.Exists, fresh.Blocked, fresh.PasswordReset); err != nil {
				return operationResult{}, err
			}
			if _, err := tx.Exec(ctx, "UPDATE app.accounts SET security_pending=$2 WHERE id=$1", accountID, leaseID); err != nil {
				return operationResult{}, err
			}
		}
		return operationResult{AccountID: accountID, Revision: currentRevision + 1}, nil
	})
	if err != nil {
		return identity.SecuritySnapshot{}, err
	}
	return identity.SecuritySnapshot{SecurityState: fresh, CheckedAt: now, Revision: snapshot.Revision + 1}, nil
}
