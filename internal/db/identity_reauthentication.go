package db

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func validReauthentication(b *identity.ReauthenticationBinding) bool {
	return b != nil && canonicalID(b.SessionID) && b.Generation > 0 && b.Generation <= math.MaxInt64 && len(b.Key.Issuer) > 0 && len(b.Key.Issuer) <= 512 && len(b.Key.Subject) > 0 && len(b.Key.Subject) <= 255
}

func reauthenticationAt(ctx context.Context, tx pgx.Tx, b *identity.ReauthenticationBinding) (string, error) {
	return reauthenticationForOperationAt(ctx, tx, b, "")
}

func reauthenticationForOperationAt(ctx context.Context, tx pgx.Tx, b *identity.ReauthenticationBinding, own string) (string, error) {
	if !validReauthentication(b) {
		return "", identity.ErrTransaction
	}
	v, _, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", b.SessionID))
	if err != nil {
		return "", identity.ErrSessionStale
	}
	if err := lockAnchors(ctx, tx, false, v.Account.ID); err != nil {
		return "", err
	}
	query := sessionSelect
	args := []any{b.SessionID}
	if own != "" {
		if !canonicalID(own) || own == b.SessionID {
			return "", identity.ErrTransaction
		}
		query = strings.Replace(query, "(s.security_pending IS NOT NULL OR a.security_pending IS NOT NULL)", "(s.security_pending IS NOT NULL OR (a.security_pending IS NOT NULL AND a.security_pending<>$2::uuid))", 1)
		args = append(args, own)
	}
	v, pending, err := scanSession(tx.QueryRow(ctx, query+" WHERE s.id=$1 FOR SHARE OF s", args...))
	if err != nil || pending || v.Rotating || !liveSession(v, time.Now()) || v.Generation != b.Generation || v.Key != b.Key {
		return "", identity.ErrSessionStale
	}
	if err := currentSecurity(ctx, tx, v); err != nil {
		return "", err
	}
	return v.Account.ID, nil
}
