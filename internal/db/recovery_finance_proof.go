package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type reviewProof struct {
	security  securityHistory
	financial financialHistory
	own       string
	verified  bool
}

type financialAuthorityPhase uint8

const (
	financialReserve financialAuthorityPhase = iota + 1
	financialReplay
	financialApply
	financialFinal
)

type financialAuthority struct {
	Session     identity.Session
	Anchors     []string
	Reauthorize func(context.Context, pgx.Tx, financialAuthorityPhase) error
}

func sameRecoveryHistory(a, b any) bool {
	x, err := json.Marshal(a)
	if err != nil {
		return false
	}
	y, err := json.Marshal(b)
	return err == nil && sha256.Sum256(x) == sha256.Sum256(y)
}

func reviewProofAt(ctx context.Context, tx pgx.Tx, own string) (reviewProof, error) {
	p := reviewProof{own: own}
	var err error
	p.security, err = securityHistoryAt(ctx, tx)
	if err != nil {
		return p, err
	}
	p.financial, err = financialHistoryAt(ctx, tx, own)
	if err != nil || p.security.Epoch != p.financial.Epoch {
		return p, checkout.ErrRecovery
	}
	return p, nil
}

func (s *PaymentStore) prepareReviewProof(ctx context.Context, own string) (reviewProof, error) {
	if s == nil || s.accounts == nil || s.accounts.journal == nil || s.journal == nil || (own != "" && !canonicalID(own)) {
		return reviewProof{}, checkout.ErrRecovery
	}
	p, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (reviewProof, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return reviewProof{}, err
		}
		return reviewProofAt(ctx, tx, own)
	})
	if err != nil {
		return p, err
	}
	if s.accounts.journal.Verify(ctx, p.security.Epoch, p.security.Records) != nil {
		return reviewProof{}, checkout.ErrRecovery
	}
	if err = verifyReviewFinancial(ctx, s.journal, p); err != nil {
		return reviewProof{}, err
	}
	p.verified = true
	err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return err
		}
		return checkReviewProofCurrent(ctx, tx, p)
	})
	if err != nil {
		return reviewProof{}, err
	}
	return p, nil
}

func verifyReviewFinancial(ctx context.Context, journal recovery.EvidenceJournal, p reviewProof) error {
	if journal.Verify(ctx, p.financial.Epoch, p.financial.Records) == nil {
		return nil
	}
	// Only the original owned pending write may still be absent. It remains charged.
	for _, o := range p.financial.Operations {
		if o.ID != p.own || (o.State != "prepared" && o.State != "applied") {
			continue
		}
		stage := "intent"
		if o.State == "applied" {
			stage = "applied"
		}
		records := make([]recovery.Evidence, 0, len(p.financial.Records))
		for _, r := range p.financial.Records {
			if r.OperationID != o.ID || r.Stage != stage {
				records = append(records, r)
			}
		}
		if journal.Verify(ctx, p.financial.Epoch, records) == nil {
			return nil
		}
	}
	return checkout.ErrRecovery
}

// The caller holds security_guard, recovery_barrier and financial_guard in that order.
func checkReviewProofCurrent(ctx context.Context, tx pgx.Tx, want reviewProof) error {
	if !want.verified || want.security.Epoch < 1 || want.security.Epoch != want.financial.Epoch {
		return checkout.ErrRecovery
	}
	got, err := reviewProofAt(ctx, tx, want.own)
	if err != nil || !sameRecoveryHistory(want.security, got.security) || !sameRecoveryHistory(want.financial, got.financial) {
		return checkout.ErrRecovery
	}
	return nil
}

func reviewAnchors(a financialAuthority) ([]string, error) {
	if !canonicalID(a.Session.Account.ID) || a.Reauthorize == nil || len(a.Anchors) > 16 {
		return nil, checkout.ErrValidation
	}
	ids := append(slices.Clone(a.Anchors), a.Session.Account.ID)
	for _, id := range ids {
		if !canonicalID(id) {
			return nil, checkout.ErrValidation
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (s *PaymentStore) checkReviewAuthority(ctx context.Context, tx pgx.Tx, p reviewProof, a financialAuthority, phase financialAuthorityPhase) error {
	if err := checkReviewProofCurrent(ctx, tx, p); err != nil {
		return err
	}
	ids, err := reviewAnchors(a)
	if err != nil {
		return err
	}
	if err = lockAnchors(ctx, tx, false, ids...); err != nil {
		return err
	}
	if _, err = s.accounts.currentActor(ctx, tx, a.Session, false); err != nil {
		return err
	}
	return a.Reauthorize(ctx, tx, phase)
}

func (s *PaymentStore) criticalReview(ctx context.Context, id, kind string, session identity.Session, order string, anchors []string, payload any, reserve func(context.Context, pgx.Tx) error, apply func(context.Context, pgx.Tx) (any, error), reauthorize func(context.Context, pgx.Tx, financialAuthorityPhase) error) (json.RawMessage, error) {
	a := financialAuthority{Session: session, Anchors: slices.Clone(anchors), Reauthorize: reauthorize}
	if _, err := reviewAnchors(a); err != nil || apply == nil {
		return nil, checkout.ErrValidation
	}
	return s.criticalAuthorized(ctx, id, kind, session.Account.ID, order, payload, reserve, apply, &a)
}
