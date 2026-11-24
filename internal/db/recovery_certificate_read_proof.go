package db

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type commandProofPhase string

const (
	commandProofRead       commandProofPhase = "read"
	commandProofTransition commandProofPhase = "transition"
	commandProofConfirm    commandProofPhase = "confirm"
)

// Callbacks perform local SQL only. AnchorIDsTx runs under the security root,
// before all anchors and the recovery, finance, live and certificate guards.
type commandAuthority struct {
	Original    live.Authority
	Session     *identity.Session
	Deadline    time.Time
	AnchorIDsTx func(context.Context, pgx.Tx) ([]string, error)
	Reauthorize func(context.Context, pgx.Tx, commandProofPhase) error
}

type commandProofStore struct {
	live         *LiveStore
	certificates *CertificateStore
}

type commandProof struct {
	store        *commandProofStore
	authority    commandAuthority
	anchors      []string
	security     securityHistory
	financial    financialHistory
	live         liveHistory
	certificates certificateHistory
	membership   [4][]recovery.Evidence
	applied      [4]map[string]bool
	ledger       int
	own          string
	verified     bool
}

type certificateCommandProof struct{ proof commandProof }

func newCommandProofStore(l *LiveStore, c *CertificateStore) (*commandProofStore, error) {
	if l == nil || c == nil || l.pool == nil || l.accounts == nil || l.payments == nil || l.pool != c.pool || l.accounts != c.accounts || l.payments != c.payments || l.accounts.pool != l.pool || l.payments.pool != l.pool || l.payments.accounts != l.accounts {
		return nil, identity.ErrRecoveryUnavailable
	}
	s := &commandProofStore{live: l, certificates: c}
	for i, journal := range s.journals() {
		if journal == nil || !reflect.ValueOf(journal).Comparable() {
			return nil, identity.ErrRecoveryUnavailable
		}
		v := reflect.ValueOf(journal)
		if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil() {
			return nil, identity.ErrRecoveryUnavailable
		}
		for j, other := range s.journals() {
			if j < i && journal == other {
				return nil, identity.ErrRecoveryUnavailable
			}
		}
		if _, ok := journal.(recovery.JournalInventory); !ok {
			return nil, identity.ErrRecoveryUnavailable
		}
	}
	return s, nil
}

func (s *commandProofStore) journals() [4]recovery.EvidenceJournal {
	return [4]recovery.EvidenceJournal{s.live.accounts.journal, s.live.payments.journal, s.live.journal, s.certificates.journal}
}

func commandDeadlineAt(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline.IsZero() || !time.Now().Before(deadline) {
		return identity.ErrRecoveryUnavailable
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return err
	}
	if !now.Before(deadline) || !time.Now().Before(deadline) {
		return identity.ErrRecoveryUnavailable
	}
	return ctx.Err()
}

func commandAnchors(actor string, ids []string) ([]string, error) {
	if !canonicalID(actor) || len(ids) > 500 {
		return nil, identity.ErrRecoveryUnavailable
	}
	ids = append(slices.Clone(ids), actor)
	for _, id := range ids {
		if !canonicalID(id) {
			return nil, identity.ErrRecoveryUnavailable
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (s *commandProofStore) lockCommandAt(ctx context.Context, tx pgx.Tx, a commandAuthority, want []string) ([]string, error) {
	if a.AnchorIDsTx == nil || a.Reauthorize == nil {
		return nil, identity.ErrRecoveryUnavailable
	}
	if err := s.live.accounts.lockGuard(ctx, tx); err != nil {
		return nil, err
	}
	ids, err := a.AnchorIDsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	ids, err = commandAnchors(a.Original.AccountID, ids)
	if err != nil || (want != nil && !slices.Equal(ids, want)) {
		return nil, identity.ErrRecoveryUnavailable
	}
	if err := lockAnchors(ctx, tx, true, ids...); err != nil {
		return nil, err
	}
	if _, _, err := s.live.payments.lock(ctx, tx); err != nil {
		return nil, err
	}
	var revision int64
	if err := tx.QueryRow(ctx, "SELECT app.lock_live_guard()").Scan(&revision); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, "SELECT revision FROM app.certificate_guard WHERE singleton FOR UPDATE").Scan(&revision); err != nil {
		return nil, err
	}
	return ids, commandDeadlineAt(ctx, tx, a.Deadline)
}

func (s *commandProofStore) commandAuthorityAt(ctx context.Context, tx pgx.Tx, a commandAuthority, phase commandProofPhase) error {
	if a.Reauthorize == nil || a.Original.Issuer == "" || a.Original.Subject == "" {
		return identity.ErrRecoveryUnavailable
	}
	if err := a.Reauthorize(ctx, tx, phase); err != nil {
		return err
	}
	return s.commandCurrentAuthorityAt(ctx, tx, a)
}

func (s *commandProofStore) commandCurrentAuthorityAt(ctx context.Context, tx pgx.Tx, a commandAuthority) error {
	if a.Session != nil {
		if a.Session.Account.ID != a.Original.AccountID {
			return identity.ErrForbidden
		}
		_, got, err := s.live.browserActor(ctx, tx, *a.Session)
		if err != nil {
			return err
		}
		if got != a.Original {
			return identity.ErrForbidden
		}
	} else if _, err := s.live.backgroundActor(ctx, tx, a.Original); err != nil {
		return err
	}
	var checked time.Time
	if err := tx.QueryRow(ctx, "SELECT checked_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", a.Original.Issuer, a.Original.Subject).Scan(&checked); err != nil {
		return err
	}
	now := time.Now()
	if checked.After(now) || !now.Before(checked.Add(5*time.Minute)) {
		return identity.ErrSecurityUnavailable
	}
	if err := commandDeadlineAt(ctx, tx, a.Deadline); err != nil {
		return err
	}
	if a.Session != nil && !liveSession(*a.Session, time.Now()) {
		return identity.ErrSessionStale
	}
	return ctx.Err()
}

func commandRawAt(ctx context.Context, tx pgx.Tx) (commandProof, error) {
	var p commandProof
	var err error
	p.security, err = securityHistoryAt(ctx, tx)
	if err != nil {
		return commandProof{}, err
	}
	for _, o := range p.security.Originals {
		if validateCommandSecurityOriginal(o) != nil {
			return commandProof{}, identity.ErrRecoveryUnavailable
		}
	}
	p.financial, err = financialHistoryAt(ctx, tx, "")
	if err != nil {
		return commandProof{}, err
	}
	for _, o := range p.financial.Operations {
		if validateCertificateReadFinancialOriginal(o) != nil {
			return commandProof{}, identity.ErrRecoveryUnavailable
		}
	}
	p.live, err = certificateReadLiveHistoryAt(ctx, tx)
	if err != nil {
		return commandProof{}, err
	}
	p.certificates, err = commandCertificateHistoryAt(ctx, tx)
	if err != nil {
		return commandProof{}, err
	}
	if p.security.Epoch < 1 || p.security.Epoch != p.financial.Epoch || p.security.Epoch != p.live.Epoch || p.security.Epoch != p.certificates.Epoch {
		return commandProof{}, identity.ErrRecoveryUnavailable
	}
	return p, nil
}

func commandOriginals(p commandProof) [4][]commandInventoryOriginal {
	var out [4][]commandInventoryOriginal
	for _, o := range p.security.Originals {
		out[0] = append(out[0], commandInventoryOriginal{o.ID, o.Kind, o.State, o.Intent, securityReceipt(o)})
	}
	for _, o := range p.financial.Operations {
		out[1] = append(out[1], commandInventoryOriginal{o.ID, o.Kind, o.State, o.Intent, financeReceipt(o)})
	}
	for _, o := range p.live.Operations {
		out[2] = append(out[2], commandInventoryOriginal{o.ID, o.Kind, o.State, o.Intent, liveReceipt(o)})
	}
	for _, o := range p.certificates.Operations {
		out[3] = append(out[3], commandInventoryOriginal{o.ID, "certificate_" + o.Kind, o.State, o.Intent, certificateReceipt(o)})
	}
	return out
}

func cloneCommandEvidence(records []recovery.Evidence) []recovery.Evidence {
	out := slices.Clone(records)
	for i := range out {
		out[i].Body = bytes.Clone(out[i].Body)
	}
	return out
}

func sameCommandRaw(a, b commandProof) bool {
	return sameRecoveryHistory(a.security, b.security) && sameRecoveryHistory(a.financial, b.financial) && sameRecoveryHistory(a.live, b.live) && sameRecoveryHistory(a.certificates, b.certificates)
}

func (s *commandProofStore) prepareCommandProof(ctx context.Context, own string, ledger int, a commandAuthority) (commandProof, error) {
	if s == nil || ledger != 3 || !canonicalID(own) || a.Session == nil || a.Deadline.IsZero() || a.AnchorIDsTx == nil || a.Reauthorize == nil {
		return commandProof{}, identity.ErrRecoveryUnavailable
	}
	if a.Session != nil {
		session := *a.Session
		session.RefreshCiphertext = bytes.Clone(session.RefreshCiphertext)
		a.Session = &session
		if !liveSession(session, time.Now()) {
			return commandProof{}, identity.ErrSessionStale
		}
	}
	if maximum := time.Now().Add(30 * time.Second); maximum.Before(a.Deadline) {
		a.Deadline = maximum
	}
	if parent, ok := ctx.Deadline(); ok && parent.Before(a.Deadline) {
		a.Deadline = parent
	}
	ctx, cancel := context.WithDeadline(ctx, a.Deadline)
	defer cancel()
	p, err := withTx(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) (commandProof, error) {
		anchors, err := s.lockCommandAt(ctx, tx, a, nil)
		if err != nil {
			return commandProof{}, err
		}
		p, err := commandRawAt(ctx, tx)
		if err != nil {
			return commandProof{}, err
		}
		a, err = certificateReadAuthorityDeadlineAt(ctx, tx, a)
		if err != nil {
			return commandProof{}, err
		}
		p.store, p.authority, p.anchors, p.own, p.ledger = s, a, anchors, own, ledger
		if !commandSelectedAuthority(p) {
			return commandProof{}, identity.ErrForbidden
		}
		if ledger == 3 {
			for _, o := range p.certificates.Operations {
				if o.ID == own && o.State != "confirmed" && o.PreparedUntil.Before(p.authority.Deadline) {
					p.authority.Deadline = o.PreparedUntil
				}
			}
		}
		return p, nil
	})
	if err != nil {
		return commandProof{}, err
	}
	bounded, stop := context.WithDeadline(ctx, p.authority.Deadline)
	defer stop()
	ctx = bounded
	p, err = verifyCertificateReadJournals(ctx, p, s.journals())
	if err != nil {
		return commandProof{}, err
	}
	p.verified = true
	err = withTxErr(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := s.lockCommandAt(ctx, tx, p.authority, p.anchors); err != nil {
			return err
		}
		return s.checkCommandAt(ctx, tx, p, commandProofRead)
	})
	if err != nil {
		return commandProof{}, err
	}
	if err := certificateReadLifetimeCurrent(ctx, p.authority); err != nil {
		return commandProof{}, err
	}
	return p, nil
}

func verifyCertificateReadJournals(ctx context.Context, p commandProof, journals [4]recovery.EvidenceJournal) (commandProof, error) {
	if p.verified || p.ledger != 3 || p.security.Epoch < 1 {
		return commandProof{}, identity.ErrRecoveryUnavailable
	}
	originals := commandOriginals(p)
	for i, journal := range journals {
		if err := certificateReadLifetimeCurrent(ctx, p.authority); err != nil {
			return commandProof{}, err
		}
		inventory, ok := journal.(recovery.JournalInventory)
		if !ok {
			return commandProof{}, identity.ErrRecoveryUnavailable
		}
		records, err := inventory.ReadInventory(ctx, p.security.Epoch)
		if err != nil {
			return commandProof{}, err
		}
		p.membership[i] = cloneCommandEvidence(records)
		selected := ""
		if i == p.ledger {
			selected = p.own
		}
		p.applied[i], err = commandInventoryMembership(originals[i], p.membership[i], selected)
		if err != nil {
			return commandProof{}, err
		}
		if err := certificateReadLifetimeCurrent(ctx, p.authority); err != nil {
			return commandProof{}, err
		}
		if err := journal.Verify(ctx, p.security.Epoch, cloneCommandEvidence(p.membership[i])); err != nil {
			return commandProof{}, err
		}
		if err := certificateReadLifetimeCurrent(ctx, p.authority); err != nil {
			return commandProof{}, err
		}
	}
	return p, nil
}

// The caller retains lockCommandAt's complete guard set through commit.
func (s *commandProofStore) checkCommandAt(ctx context.Context, tx pgx.Tx, p commandProof, phase commandProofPhase) error {
	if s == nil || !p.verified || p.store != s || p.ledger != 3 || phase != commandProofRead {
		return identity.ErrRecoveryUnavailable
	}
	got, err := commandRawAt(ctx, tx)
	if err != nil {
		return err
	}
	if !sameCommandRaw(p, got) {
		return identity.ErrRecoveryUnavailable
	}
	if err := s.commandAuthorityAt(ctx, tx, p.authority, phase); err != nil {
		return err
	}
	got, err = commandRawAt(ctx, tx)
	if err != nil {
		return err
	}
	if !sameCommandRaw(p, got) {
		return identity.ErrRecoveryUnavailable
	}
	return s.commandCurrentAuthorityAt(ctx, tx, p.authority)
}

func commandSelectedAuthority(p commandProof) bool {
	if p.ledger != 3 || !canonicalID(p.own) {
		return false
	}
	for _, o := range p.certificates.Operations {
		if o.ID == p.own {
			in, err := decodeCommandCertificateIntent(o)
			return err == nil && in.Authority == p.authority.Original
		}
	}
	return false
}

func (s *commandProofStore) prepareCertificateCommandProof(ctx context.Context, own string, a commandAuthority) (certificateCommandProof, error) {
	p, err := s.prepareCommandProof(ctx, own, 3, a)
	return certificateCommandProof{p}, err
}

func (s *commandProofStore) lockCertificateCommandAt(ctx context.Context, tx pgx.Tx, p certificateCommandProof) error {
	if !p.proof.verified || p.proof.store != s || p.proof.ledger != 3 {
		return identity.ErrRecoveryUnavailable
	}
	_, err := s.lockCommandAt(ctx, tx, p.proof.authority, p.proof.anchors)
	return err
}

func (s *commandProofStore) checkCertificateCommandAt(ctx context.Context, tx pgx.Tx, p certificateCommandProof) error {
	if p.proof.ledger != 3 {
		return identity.ErrRecoveryUnavailable
	}
	return s.checkCommandAt(ctx, tx, p.proof, commandProofRead)
}

func (p certificateCommandProof) original(id string) (certificateOperation, bool, error) {
	if !p.proof.verified || p.proof.store == nil || p.proof.ledger != 3 {
		return certificateOperation{}, false, identity.ErrRecoveryUnavailable
	}
	for _, o := range p.proof.certificates.Operations {
		if o.ID == id {
			o.Hash, o.Intent, o.Result = bytes.Clone(o.Hash), bytes.Clone(o.Intent), bytes.Clone(o.Result)
			return o, p.proof.applied[3][id], nil
		}
	}
	return certificateOperation{}, false, ErrNotFound
}

// These raw histories retain local state. Only independently matched confirmed
// originals may supply domain receipts; selected applied originals remain pending.

func (p certificateCommandProof) history() (certificateHistory, error) {
	if !p.proof.verified || p.proof.store == nil || p.proof.ledger != 3 {
		return certificateHistory{}, identity.ErrRecoveryUnavailable
	}
	h := p.proof.certificates
	h.Operations = slices.Clone(h.Operations)
	for i := range h.Operations {
		o := &h.Operations[i]
		o.Hash, o.Intent, o.Result = bytes.Clone(o.Hash), bytes.Clone(o.Intent), bytes.Clone(o.Result)
	}
	return h, nil
}

func certificateReadAuthorityDeadlineAt(ctx context.Context, tx pgx.Tx, a commandAuthority) (commandAuthority, error) {
	var checked time.Time
	if err := tx.QueryRow(ctx, "SELECT checked_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", a.Original.Issuer, a.Original.Subject).Scan(&checked); err != nil {
		return commandAuthority{}, err
	}
	if checked.After(time.Now()) || a.Session == nil {
		return commandAuthority{}, identity.ErrRecoveryUnavailable
	}
	limits := []time.Time{checked.Add(5 * time.Minute), a.Session.AccessExpiresAt, a.Session.AbsoluteExpiresAt, a.Session.IdleExpiresAt}
	if deadline, ok := ctx.Deadline(); ok {
		limits = append(limits, deadline)
	}
	for _, deadline := range limits {
		if deadline.Before(a.Deadline) {
			a.Deadline = deadline
		}
	}
	if err := certificateReadLifetimeCurrent(ctx, a); err != nil {
		return commandAuthority{}, err
	}
	return a, nil
}

func certificateReadLifetimeCurrent(ctx context.Context, a commandAuthority) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Deadline.IsZero() || !time.Now().Before(a.Deadline) {
		return identity.ErrRecoveryUnavailable
	}
	if a.Session == nil || !liveSession(*a.Session, time.Now()) {
		return identity.ErrSessionStale
	}
	return nil
}
