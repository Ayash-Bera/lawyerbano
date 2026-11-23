package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *OperationalStore) operationalSecurityGuard(ctx context.Context, tx pgx.Tx, proof securityHistory, accountID string) error {
	if err := s.identity.lockGuard(ctx, tx); err != nil {
		return err
	}
	if err := lockAnchors(ctx, tx, false, accountID); err != nil {
		return err
	}
	var epoch int64
	var held bool
	if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil {
		return err
	}
	if held || epoch != proof.Epoch {
		return identity.ErrRecoveryUnavailable
	}
	current, err := securityHistoryAt(ctx, tx)
	if err != nil || !sameRecoveryHistory(proof, current) {
		return identity.ErrRecoveryUnavailable
	}
	return nil
}

type operationalRelease struct {
	session identity.Session
	checked time.Time
}

func (v operationalRelease) current(original identity.Session, now time.Time) error {
	if !liveSession(original, now) || !liveSession(v.session, now) {
		return identity.ErrSessionStale
	}
	if v.checked.IsZero() || v.checked.After(now) || now.Sub(v.checked) >= identity.SecurityFreshness {
		return identity.ErrSecurityUnavailable
	}
	return nil
}

func (s *OperationalStore) AuthorizeOperationalRelease(parent context.Context, original identity.Session) error {
	if s == nil || s.pool == nil || s.identity == nil || s.identity.pool != s.pool || s.identity.journal == nil {
		return identity.ErrRecoveryUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	proof, err := s.identity.history(ctx)
	if err != nil {
		return identity.ErrRecoveryUnavailable
	}
	// Journal verification can wait on external storage, so it precedes SQL locks.
	if err = s.identity.journal.Verify(ctx, proof.Epoch, proof.Records); err != nil {
		return identity.ErrRecoveryUnavailable
	}
	v, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (operationalRelease, error) {
		var out operationalRelease
		if err := s.operationalSecurityGuard(ctx, tx, proof, original.Account.ID); err != nil {
			return out, err
		}
		stored, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1 FOR SHARE OF s,a", original.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return out, identity.ErrSessionStale
		}
		if err != nil {
			return out, err
		}
		if pending {
			return out, identity.ErrRecoveryUnavailable
		}
		if stored.Rotating || original.Rotating || stored.Account.ID != original.Account.ID || stored.Key != original.Key || stored.Generation != original.Generation || stored.AccessHash != original.AccessHash || stored.PasswordResetBaseline != original.PasswordResetBaseline {
			return out, identity.ErrSessionStale
		}
		actor, err := s.identity.currentActor(ctx, tx, original, true)
		if err != nil {
			return out, err
		}
		if actor.Role != "super_admin" || actor.Blocked || !actor.EmailVerified || !actor.ProfileComplete {
			return out, identity.ErrForbidden
		}
		var exists, blocked bool
		var reset string
		var checked *time.Time
		if err := tx.QueryRow(ctx, "SELECT exists_at_provider,blocked,password_reset,checked_at FROM app.identity_security WHERE issuer=$1 AND subject=$2 FOR SHARE", stored.Key.Issuer, stored.Key.Subject).Scan(&exists, &blocked, &reset, &checked); err != nil {
			return out, errors.Join(identity.ErrSecurityUnavailable, err)
		}
		if !exists || blocked || reset != stored.PasswordResetBaseline {
			return out, identity.ErrUnauthenticated
		}
		out.session = stored
		if checked != nil {
			out.checked = *checked
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return out, err
		}
		return out, out.current(original, now)
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return v.current(original, time.Now())
}
