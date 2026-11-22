package db

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const sessionSelect = `SELECT s.id,s.account_id,a.blocked,a.email_verified,(a.name<>'' AND a.phone<>''),a.provider_issuer,a.provider_subject,s.generation,s.access_hash,s.refresh_ciphertext,s.csrf_token,s.access_expires_at,s.absolute_expires_at,s.idle_expires_at,s.password_reset_baseline,s.revoked,(s.rotation_id IS NOT NULL),(s.security_pending IS NOT NULL OR a.security_pending IS NOT NULL) FROM app.identity_sessions s JOIN app.accounts a ON a.id=s.account_id `

func scanSession(row pgx.Row) (identity.Session, bool, error) {
	var s identity.Session
	var hash []byte
	var pending bool
	err := row.Scan(&s.ID, &s.Account.ID, &s.Account.Disabled, &s.Account.EmailVerified, &s.Account.ProfileComplete, &s.Key.Issuer, &s.Key.Subject, &s.Generation, &hash, &s.RefreshCiphertext, &s.CSRFToken, &s.AccessExpiresAt, &s.AbsoluteExpiresAt, &s.IdleExpiresAt, &s.PasswordResetBaseline, &s.Revoked, &s.Rotating, &pending)
	copy(s.AccessHash[:], hash)
	return s, pending, err
}
func liveSession(s identity.Session, now time.Time) bool {
	return !s.Revoked && !s.Account.Disabled && now.Before(s.AccessExpiresAt) && now.Before(s.AbsoluteExpiresAt) && now.Before(s.IdleExpiresAt)
}
func currentSecurity(ctx context.Context, tx pgx.Tx, session identity.Session) error {
	var exists, blocked bool
	var reset string
	var checked, floor *time.Time
	if err := tx.QueryRow(ctx, "SELECT exists_at_provider,blocked,password_reset,checked_at,password_reset_floor_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", session.Key.Issuer, session.Key.Subject).Scan(&exists, &blocked, &reset, &checked, &floor); err != nil {
		return errors.Join(identity.ErrSecurityUnavailable, err)
	}
	now := time.Now()
	verifiedFloor, err := passwordFloorProjectionAt(ctx, tx, session.Key)
	if err != nil {
		return err
	}
	if (floor == nil) != (verifiedFloor == nil) || floor != nil && !floor.Equal(*verifiedFloor) {
		return identity.ErrRecoveryUnavailable
	}
	if checked == nil || checked.After(now) || now.Sub(*checked) >= identity.SecurityFreshness {
		return identity.ErrSecurityUnavailable
	}
	if !exists || blocked || reset != session.PasswordResetBaseline || !passwordFloorAllows(reset, floor) {
		return identity.ErrUnauthenticated
	}
	return nil
}
func (s *IdentityStore) session(ctx context.Context, id string) (identity.Session, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (identity.Session, error) {
		v, p, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", id))
		if errors.Is(err, pgx.ErrNoRows) {
			return v, identity.ErrSessionStale
		}
		if err == nil && p {
			return v, identity.ErrRecoveryUnavailable
		}
		return v, err
	})
}
func (s *IdentityStore) SessionByToken(ctx context.Context, hash identity.Digest) (identity.Session, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (identity.Session, error) {
		localSelect := strings.Replace(sessionSelect, "(s.security_pending IS NOT NULL OR a.security_pending IS NOT NULL)", "(s.security_pending IS NOT NULL)", 1)
		v, p, err := scanSession(tx.QueryRow(ctx, localSelect+" WHERE s.access_hash=$1", hash[:]))
		if errors.Is(err, pgx.ErrNoRows) {
			return v, identity.ErrSessionStale
		}
		if err != nil {
			return v, err
		}
		if p {
			return v, identity.ErrRecoveryUnavailable
		}
		if !liveSession(v, time.Now()) || v.Rotating {
			return v, identity.ErrSessionStale
		}
		return v, nil
	})
}
func (s *IdentityStore) CreateSession(ctx context.Context, in identity.LoginSession) (identity.Session, error) {
	email := strings.ToLower(strings.TrimSpace(in.Profile.Email))
	if email == "" || in.Profile.Key != in.Session.Key || in.Session.Generation != 1 || in.Session.RefreshCiphertext == nil || !passwordIssuedAfterFloor(in.AccessIssuedAt, nil) {
		return identity.Session{}, identity.ErrForbidden
	}
	payload := map[string]any{"issuer": in.Profile.Key.Issuer, "subject": in.Profile.Key.Subject, "email": email, "email_verified": in.Profile.EmailVerified, "session_id": in.Session.ID, "security_revision": in.SecurityRevision, "access_hash": fmt.Sprintf("%x", in.Session.AccessHash), "credential_sha256": fmt.Sprintf("%x", sha256.Sum256(in.Session.RefreshCiphertext)), "absolute_expires_at": in.Session.AbsoluteExpiresAt}
	if !in.AccessIssuedAt.IsZero() {
		payload["access_issued_at"] = in.AccessIssuedAt
	}
	if in.Reauthentication != nil {
		binding := *in.Reauthentication
		in.Reauthentication = &binding
		if !validReauthentication(&binding) || binding.Key != in.Profile.Key {
			return identity.Session{}, identity.ErrTransaction
		}
		payload["reauthentication"] = binding
	}
	authorize := func(ctx context.Context, tx pgx.Tx) error {
		if in.Reauthentication != nil {
			_, err := reauthenticationForOperationAt(ctx, tx, in.Reauthentication, in.Session.ID)
			return err
		}
		return nil
	}
	_, err := s.criticalWithAuthority(ctx, in.Session.ID, "session_create", "", "", payload, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		var accountID string
		var disabled bool
		var pending *string
		err := tx.QueryRow(ctx, "SELECT id,blocked,security_pending FROM app.accounts WHERE provider_issuer=$1 AND provider_subject=$2", in.Profile.Key.Issuer, in.Profile.Key.Subject).Scan(&accountID, &disabled, &pending)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return operationResult{}, err
		}
		if err == nil {
			if err := lockAnchors(ctx, tx, true, accountID); err != nil {
				return operationResult{}, err
			}
			if disabled || pending != nil {
				return operationResult{}, identity.ErrForbidden
			}
		}
		var blocked, exists bool
		var epoch string
		var revision uint64
		var checked, floor *time.Time
		if err := tx.QueryRow(ctx, `SELECT exists_at_provider,blocked,password_reset,revision,checked_at,password_reset_floor_at FROM app.identity_security WHERE issuer=$1 AND subject=$2 FOR UPDATE`, in.Profile.Key.Issuer, in.Profile.Key.Subject).Scan(&exists, &blocked, &epoch, &revision, &checked, &floor); err != nil {
			return operationResult{}, err
		}
		if !exists || blocked || revision != in.SecurityRevision || epoch != in.Session.PasswordResetBaseline || checked == nil || checked.After(time.Now()) || time.Since(*checked) >= identity.SecurityFreshness || !passwordFloorAllows(epoch, floor) || !passwordIssuedAfterFloor(in.AccessIssuedAt, floor) {
			return operationResult{}, identity.ErrForbidden
		}
		var conflict bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.accounts WHERE lower(email)=$1 AND id<>coalesce(nullif($2,'')::uuid,'00000000-0000-0000-0000-000000000000'::uuid))", email, accountID).Scan(&conflict); err != nil {
			return operationResult{}, err
		}
		if conflict {
			return operationResult{}, identity.ErrEmailConflict
		}
		if accountID == "" {
			accountID = uuid.NewString()
			if _, err := tx.Exec(ctx, `INSERT INTO app.accounts(id,provider_issuer,provider_subject,role,email,email_verified,security_pending) VALUES($1,$2,$3,'student',$4,$5,$6)`, accountID, in.Profile.Key.Issuer, in.Profile.Key.Subject, email, in.Profile.EmailVerified, in.Session.ID); err != nil {
				var pe *pgconn.PgError
				if errors.As(err, &pe) && pe.Code == "23505" {
					return operationResult{}, identity.ErrEmailConflict
				}
				return operationResult{}, err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO app.authorization_anchors(account_id) VALUES($1)", accountID); err != nil {
				return operationResult{}, err
			}
		} else {
			if _, err := tx.Exec(ctx, "UPDATE app.accounts SET email=$2,email_verified=$3,security_pending=$4 WHERE id=$1", accountID, email, in.Profile.EmailVerified, in.Session.ID); err != nil {
				return operationResult{}, err
			}
		}
		v := in.Session
		if err := currentSecurity(ctx, tx, v); err != nil {
			return operationResult{}, err
		}
		if !v.AccessExpiresAt.After(time.Now()) || v.AccessExpiresAt.After(v.AbsoluteExpiresAt) || !v.IdleExpiresAt.After(time.Now()) {
			return operationResult{}, identity.ErrSessionStale
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.identity_sessions(id,account_id,generation,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at,password_reset_baseline,security_pending) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, v.ID, accountID, v.Generation, v.AccessHash[:], v.RefreshCiphertext, v.CSRFToken, v.AccessExpiresAt, v.AbsoluteExpiresAt, v.IdleExpiresAt, v.PasswordResetBaseline, in.Session.ID)
		return operationResult{AccountID: accountID, SessionID: v.ID, Generation: 1}, err
	}, authorize)
	if err != nil {
		return identity.Session{}, err
	}
	return s.sessionWithReauthenticationProof(ctx, in.Session.ID, in.AccessIssuedAt, in.Reauthentication)
}
func (s *IdentityStore) TouchSession(ctx context.Context, id string, generation uint64, now time.Time) (identity.Session, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (identity.Session, error) {
		v, p, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", id))
		if err != nil {
			return v, err
		}
		if err := lockAnchors(ctx, tx, false, v.Account.ID); err != nil {
			return v, err
		}
		v, p, err = scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1 FOR UPDATE OF s", id))
		if err != nil {
			return v, err
		}
		if p || v.Rotating || v.Generation != generation || !liveSession(v, time.Now()) {
			return v, identity.ErrSessionStale
		}
		if err := currentSecurity(ctx, tx, v); err != nil {
			return v, err
		}
		v.IdleExpiresAt = now.Add(identity.IdleLifetime)
		if v.AbsoluteExpiresAt.Before(v.IdleExpiresAt) {
			v.IdleExpiresAt = v.AbsoluteExpiresAt
		}
		_, err = tx.Exec(ctx, "UPDATE app.identity_sessions SET idle_expires_at=$2 WHERE id=$1", id, v.IdleExpiresAt)
		return v, err
	})
}
func (s *IdentityStore) RevokeSession(ctx context.Context, id string, generation uint64) error {
	err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1 AND generation=$2", id, generation)
		return err
	})
	if err != nil {
		return err
	}
	opID := uuid.NewSHA1(uuid.NameSpaceOID, []byte(id+fmt.Sprint(generation)+"logout")).String()
	_, err = s.critical(ctx, opID, "session_revoke", "", "", map[string]any{"session_id": id, "generation": generation}, func(context.Context, pgx.Tx) (operationResult, error) {
		return operationResult{SessionID: id, Generation: generation}, nil
	})
	return err
}
func (s *IdentityStore) BeginRotation(ctx context.Context, id string, generation uint64, hash identity.Digest, now time.Time) (identity.Rotation, error) {
	opID := uuid.NewString()
	var current identity.Session
	_, err := s.critical(ctx, opID, "rotation_claim", "", "", map[string]any{"session_id": id, "generation": generation}, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		v, p, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", id))
		if err != nil {
			return operationResult{}, err
		}
		if err := lockAnchors(ctx, tx, true, v.Account.ID); err != nil {
			return operationResult{}, err
		}
		v, p, err = scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1 FOR UPDATE OF s", id))
		if err != nil {
			return operationResult{}, err
		}
		if p || !liveSession(v, time.Now()) || v.Generation != generation || v.AccessHash != hash || v.Rotating {
			return operationResult{}, identity.ErrSessionStale
		}
		if err := currentSecurity(ctx, tx, v); err != nil {
			return operationResult{}, err
		}
		_, err = tx.Exec(ctx, "UPDATE app.identity_sessions SET rotation_id=$2,security_pending=$2 WHERE id=$1", id, opID)
		current = v
		return operationResult{AccountID: v.Account.ID, SessionID: id, Generation: generation}, err
	})
	if err != nil {
		return identity.Rotation{}, err
	}
	return identity.Rotation{ID: opID, Session: current}, nil
}
func (s *IdentityStore) FinishRotation(ctx context.Context, r identity.Rotation, t identity.SessionTokens) (identity.Session, error) {
	if !passwordIssuedAfterFloor(t.AccessIssuedAt, nil) {
		return identity.Session{}, identity.ErrUnauthenticated
	}
	opID := uuid.NewSHA1(uuid.NameSpaceOID, []byte(r.ID+"finish")).String()
	payload := map[string]any{"rotation_id": r.ID, "session_id": r.Session.ID, "generation": r.Session.Generation + 1, "access_hash": fmt.Sprintf("%x", t.AccessHash), "credential_sha256": fmt.Sprintf("%x", sha256.Sum256(t.RefreshCiphertext))}
	if !t.AccessIssuedAt.IsZero() {
		payload["access_issued_at"] = t.AccessIssuedAt
	}
	_, err := s.critical(ctx, opID, "rotation_finish", "", r.Session.Account.ID, payload, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		v, p, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1 FOR UPDATE OF s", r.Session.ID))
		if err != nil {
			return operationResult{}, err
		}
		var rotation *string
		if err := tx.QueryRow(ctx, "SELECT rotation_id FROM app.identity_sessions WHERE id=$1", v.ID).Scan(&rotation); err != nil {
			return operationResult{}, err
		}
		if p || !liveSession(v, time.Now()) || !v.Rotating || rotation == nil || *rotation != r.ID || v.Generation != r.Session.Generation || !t.AccessExpiresAt.After(time.Now()) || t.AccessExpiresAt.After(v.AbsoluteExpiresAt) {
			return operationResult{}, identity.ErrSessionStale
		}
		if err := currentSecurity(ctx, tx, v); err != nil {
			return operationResult{}, err
		}
		var floor *time.Time
		if err := tx.QueryRow(ctx, "SELECT password_reset_floor_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", v.Key.Issuer, v.Key.Subject).Scan(&floor); err != nil {
			return operationResult{}, err
		}
		if !passwordIssuedAfterFloor(t.AccessIssuedAt, floor) {
			return operationResult{}, identity.ErrUnauthenticated
		}
		if _, err := tx.Exec(ctx, "INSERT INTO app.retired_session_tokens(token_hash,expires_at) VALUES($1,$2) ON CONFLICT DO NOTHING", v.AccessHash[:], v.AbsoluteExpiresAt); err != nil {
			return operationResult{}, err
		}
		idle := v.IdleExpiresAt
		_, err = tx.Exec(ctx, `UPDATE app.identity_sessions SET generation=generation+1,access_hash=$2,refresh_ciphertext=$3,csrf_token=$4,access_expires_at=$5,idle_expires_at=$6,rotation_id=NULL,security_pending=$7 WHERE id=$1`, v.ID, t.AccessHash[:], t.RefreshCiphertext, t.CSRFToken, t.AccessExpiresAt, idle, opID)
		return operationResult{AccountID: v.Account.ID, SessionID: v.ID, Generation: v.Generation + 1}, err
	})
	if err != nil {
		return identity.Session{}, err
	}
	return s.sessionWithProof(ctx, r.Session.ID, t.AccessIssuedAt)
}
func (s *IdentityStore) AbortRotation(ctx context.Context, r identity.Rotation) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1 AND generation=$2 AND rotation_id=$3", r.Session.ID, r.Session.Generation, r.ID)
		return err
	})
}
