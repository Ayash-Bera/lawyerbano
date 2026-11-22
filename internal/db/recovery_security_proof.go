package db

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

func (s *IdentityStore) sessionWithProof(ctx context.Context, id string, issued time.Time) (identity.Session, error) {
	return s.sessionWithReauthenticationProof(ctx, id, issued, nil)
}

func (s *IdentityStore) sessionWithReauthenticationProof(ctx context.Context, id string, issued time.Time, binding *identity.ReauthenticationBinding) (identity.Session, error) {
	p, err := s.prepareSecurityProof(ctx, "")
	if err != nil {
		return identity.Session{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (identity.Session, error) {
		if err := s.lockGuard(ctx, tx); err != nil {
			return identity.Session{}, err
		}
		if _, err := securityEpochAt(ctx, tx); err != nil {
			return identity.Session{}, err
		}
		if err := checkSecurityProofCurrent(ctx, tx, p); err != nil {
			return identity.Session{}, err
		}
		var originalAccount string
		if binding != nil {
			originalAccount, err = reauthenticationAt(ctx, tx, binding)
			if err != nil {
				return identity.Session{}, err
			}
		}
		v, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", id))
		if err != nil {
			return v, err
		}
		if binding != nil && (v.Account.ID != originalAccount || v.Key != binding.Key) {
			return identity.Session{}, identity.ErrTransaction
		}
		if err := lockAnchors(ctx, tx, false, v.Account.ID); err != nil {
			return v, err
		}
		v, pending, err = scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", id))
		if err != nil {
			return v, err
		}
		if pending || v.Rotating || !liveSession(v, time.Now()) {
			return identity.Session{}, identity.ErrSessionStale
		}
		if err := currentSecurity(ctx, tx, v); err != nil {
			return identity.Session{}, err
		}
		var floor *time.Time
		if err := tx.QueryRow(ctx, "SELECT password_reset_floor_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", v.Key.Issuer, v.Key.Subject).Scan(&floor); err != nil {
			return identity.Session{}, err
		}
		if !passwordIssuedAfterFloor(issued, floor) {
			return identity.Session{}, identity.ErrUnauthenticated
		}
		return v, nil
	})
}

type securityProof struct {
	history  securityHistory
	own      string
	verified bool
}

func securityEpochAt(ctx context.Context, tx pgx.Tx) (int64, error) {
	var epoch int64
	if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
		return 0, err
	}
	var held bool
	if err := tx.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil {
		return 0, err
	}
	if held {
		return 0, identity.ErrRecoveryUnavailable
	}
	return epoch, nil
}

func (s *IdentityStore) prepareSecurityProof(ctx context.Context, own string) (securityProof, error) {
	if s == nil || s.journal == nil || (own != "" && !canonicalID(own)) {
		return securityProof{}, identity.ErrRecoveryUnavailable
	}
	p := securityProof{own: own}
	var err error
	p.history, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (securityHistory, error) {
		if err := s.lockGuard(ctx, tx); err != nil {
			return securityHistory{}, err
		}
		_, err := securityEpochAt(ctx, tx)
		if err != nil {
			return securityHistory{}, err
		}
		return securityHistoryForOperationAt(ctx, tx, own)
	})
	if err != nil {
		return securityProof{}, err
	}
	if err = verifySecurityProof(ctx, s.journal, p); err != nil {
		return securityProof{}, err
	}
	p.verified = true
	err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockGuard(ctx, tx); err != nil {
			return err
		}
		_, err := securityEpochAt(ctx, tx)
		if err != nil {
			return err
		}
		return checkSecurityProofCurrent(ctx, tx, p)
	})
	if err != nil {
		return securityProof{}, err
	}
	return p, nil
}

func verifySecurityProof(ctx context.Context, j recovery.EvidenceJournal, p securityProof) error {
	if j.Verify(ctx, p.history.Epoch, p.history.Records) == nil {
		return nil
	}
	for _, o := range p.history.Originals {
		if o.ID != p.own || (o.State != "prepared" && o.State != "applied") {
			continue
		}
		stage := "intent"
		if o.State == "applied" {
			stage = "applied"
		}
		var complete []recovery.Evidence
		for _, r := range p.history.Records {
			if r.OperationID != o.ID || r.Stage != stage {
				complete = append(complete, r)
			}
		}
		if j.Verify(ctx, p.history.Epoch, complete) == nil {
			return nil
		}
	}
	return identity.ErrRecoveryUnavailable
}

// The caller holds security_guard then recovery_barrier through its final authority check.
func checkSecurityProofCurrent(ctx context.Context, tx pgx.Tx, p securityProof) error {
	if !p.verified || p.history.Epoch < 1 {
		return identity.ErrRecoveryUnavailable
	}
	h, err := securityHistoryForOperationAt(ctx, tx, p.own)
	if err != nil || !sameRecoveryHistory(h, p.history) {
		return identity.ErrRecoveryUnavailable
	}
	return nil
}
