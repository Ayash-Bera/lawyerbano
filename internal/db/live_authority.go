package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

func liveAuthorityAt(ctx context.Context, tx pgx.Tx, id string) (live.Authority, error) {
	authority := live.Authority{AccountID: id}
	var valid bool
	err := tx.QueryRow(ctx, `SELECT a.provider_issuer,a.provider_subject,s.password_reset,
 NOT a.blocked AND a.email_verified AND a.name<>'' AND a.phone<>'' AND a.security_pending IS NULL
 AND s.exists_at_provider AND NOT s.blocked AND s.checked_at<=clock_timestamp() AND s.checked_at>clock_timestamp()-interval '5 minutes'
 FROM app.accounts a JOIN app.identity_security s ON s.issuer=a.provider_issuer AND s.subject=a.provider_subject WHERE a.id=$1`, id).Scan(&authority.Issuer, &authority.Subject, &authority.PasswordReset, &valid)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (!valid || authority.Issuer == "" || authority.Subject == "") {
		return authority, identity.ErrForbidden
	}
	return authority, err
}
func (s *LiveStore) browserActor(ctx context.Context, tx pgx.Tx, session identity.Session, roles ...string) (models.Account, live.Authority, error) {
	if !canonicalID(session.Account.ID) {
		return models.Account{}, live.Authority{}, identity.ErrSessionStale
	}
	if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
		return models.Account{}, live.Authority{}, err
	}
	a, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return a, live.Authority{}, err
	}
	if len(roles) > 0 {
		allowed := false
		for _, role := range roles {
			if a.Role == role {
				allowed = true
			}
		}
		if !allowed {
			return a, live.Authority{}, identity.ErrForbidden
		}
	}
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return a, live.Authority{}, err
	}
	current, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", session.ID))
	if err != nil || pending || !liveSession(current, now) {
		return a, live.Authority{}, identity.ErrSessionStale
	}
	authority, err := liveAuthorityAt(ctx, tx, a.ID)
	return a, authority, err
}
func (s *LiveStore) backgroundActor(ctx context.Context, tx pgx.Tx, want live.Authority, roles ...string) (models.Account, error) {
	if !canonicalID(want.AccountID) {
		return models.Account{}, identity.ErrForbidden
	}
	if err := lockAnchors(ctx, tx, false, want.AccountID); err != nil {
		return models.Account{}, err
	}
	a, err := currentAccount(ctx, tx, want.AccountID)
	if err != nil {
		return a, err
	}
	got, err := liveAuthorityAt(ctx, tx, want.AccountID)
	if err != nil {
		return a, err
	}
	if got != want {
		return a, identity.ErrForbidden
	}
	if len(roles) > 0 {
		for _, role := range roles {
			if a.Role == role {
				return a, nil
			}
		}
		return a, identity.ErrForbidden
	}
	return a, nil
}
