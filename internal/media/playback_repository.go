package media

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

// The store holds current security, finance, recovery and resource locks in the
// established order until the callback and transaction both succeed.
type PlaybackReadStore interface {
	WithPlaybackRead(context.Context, identity.Session, string, string, func(PlaybackReadTx) error) error
}

type PlaybackReadTx interface {
	SourceVerifiedReader
	ReadPlayback(context.Context) (PlaybackSnapshot, error)
}

// These are repository-loaded receipts, never HTTP inputs or legacy ready rows.
type PlaybackPublication struct {
	OperationID, ResultSHA256                    string
	PreparationOperationID, DecodeOperationID    string
	Source                                       SourceVerificationReference
	Input                                        PublicationInput
	PostProbe                                    StreamAsset
	ProbeConfirmedAt, ReadStartedAt, PublishedAt time.Time
	Confirmed                                    bool
}

type PlaybackSnapshot struct {
	Session                                   identity.Session
	Role, BatchID                             string
	Revision, VisibilityRevision              uint64
	RecoveryEpoch, HoldRevision               uint64
	SecurityRevision, FinanceRevision         uint64
	Visible, Removed, Held, PurchaseConfirmed bool
	Enrollment                                entitlements.State
	Access                                    live.LearningAccess
	Source                                    SourceObject
	Publication                               PlaybackPublication
	CheckedAt                                 time.Time
}

type CurrentPlaybackRepository struct {
	config CurrentPlaybackConfig
	store  PlaybackReadStore
	now    func() time.Time
}

type CurrentPlaybackConfig struct {
	Available                    bool
	Environment, StreamAccountID string
}

var _ PlaybackRepository = (*CurrentPlaybackRepository)(nil)

func NewCurrentPlaybackRepository(config CurrentPlaybackConfig, store PlaybackReadStore, now func() time.Time) (*CurrentPlaybackRepository, error) {
	if store == nil || streamNil(store) || now == nil || !identifier(config.Environment, 64) || !opaque(config.StreamAccountID, 256) {
		return nil, ErrValidation
	}
	return &CurrentPlaybackRepository{config: config, store: store, now: now}, nil
}

func (r *CurrentPlaybackRepository) AuthorizePlayback(ctx context.Context, session identity.Session, id string, request PlaybackRequest) (PlaybackWork, error) {
	return r.read(ctx, session, id, request, nil)
}

func (r *CurrentPlaybackRepository) ConfirmPlayback(ctx context.Context, session identity.Session, original PlaybackWork) (PlaybackWork, error) {
	if original.SessionID != session.ID || !hexString(original.AuthorizationSHA256, 64) {
		return PlaybackWork{}, ErrPlayback
	}
	return r.read(ctx, session, original.RecordingID, PlaybackRequest{ExpectedRevision: original.Revision,
		PartID: original.PartID, ExpectedGeneration: original.Generation}, &original)
}

func (r *CurrentPlaybackRepository) read(ctx context.Context, session identity.Session, id string, request PlaybackRequest, original *PlaybackWork) (PlaybackWork, error) {
	if r == nil || !r.config.Available {
		return PlaybackWork{}, ErrUnavailable
	}
	if ctx == nil || !canonicalID(id) || ValidatePlayback(request) != nil {
		return PlaybackWork{}, ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return PlaybackWork{}, err
	}
	start := r.now()
	if !playbackSession(session, start) {
		return PlaybackWork{}, identity.ErrSessionStale
	}
	var out PlaybackWork
	calls := 0
	err := r.store.WithPlaybackRead(ctx, session, id, request.PartID, func(tx PlaybackReadTx) error {
		calls++
		if calls != 1 || tx == nil || streamNil(tx) {
			return ErrRecovery
		}
		first, err := tx.ReadPlayback(ctx)
		if err != nil {
			return err
		}
		before := r.now()
		if err = validatePlaybackSnapshot(first, session, id, request, start, before); err != nil {
			return err
		}
		firstHash, err := playbackAuthorizationDigest(first)
		if err != nil {
			return err
		}
		proof, err := tx.ReadVerifiedSource(ctx, first.Publication.Source)
		if err != nil {
			return err
		}
		current, err := tx.ReadPlayback(ctx)
		if err != nil {
			return err
		}
		now := r.now()
		if err = ctx.Err(); err != nil {
			return err
		}
		if now.Before(before) {
			return ErrRecovery
		}
		if err = validatePlaybackSnapshot(current, session, id, request, before, now); err != nil {
			return err
		}
		if current.Publication.Input.ExpectedAccountID != r.config.StreamAccountID || current.Publication.Input.ExpectedBinding.Environment != r.config.Environment {
			return ErrRecovery
		}
		if err = validateVerifiedSource(proof, current.Publication.Source, current.Source, current.RecoveryEpoch, current.HoldRevision, before, now); err != nil {
			return err
		}
		hash, err := playbackAuthorizationDigest(current)
		if err != nil || hash != firstHash {
			return ErrConflict
		}
		if original != nil && (original.AuthorizationSHA256 != hash || original.UID != current.Publication.Input.Asset.UID ||
			original.VisibilityRevision != current.VisibilityRevision || original.Authority != current.Access.Authority) {
			return ErrPlayback
		}
		out = PlaybackWork{RecordingID: id, PartID: request.PartID, SessionID: session.ID, UID: current.Publication.Input.Asset.UID,
			Revision: current.Revision, Generation: request.ExpectedGeneration, VisibilityRevision: current.VisibilityRevision,
			Authority: current.Access.Authority, CheckedAt: current.CheckedAt,
			AccessExpiresAt: playbackExpiry(current.Session, current.Access.ExpiresAt), AuthorizationSHA256: hash}
		return nil
	})
	completed := r.now()
	if ctx.Err() != nil {
		return PlaybackWork{}, ctx.Err()
	}
	if err != nil {
		return PlaybackWork{}, err
	}
	if calls != 1 || completed.Before(start) || !playbackSession(session, completed) ||
		!out.AccessExpiresAt.After(completed) || out.CheckedAt.Before(start) || out.CheckedAt.After(completed) {
		return PlaybackWork{}, ErrPlayback
	}
	return out, nil
}

func validatePlaybackSnapshot(v PlaybackSnapshot, supplied identity.Session, id string, req PlaybackRequest, earliest, now time.Time) error {
	if !timestamp(now) || now.Before(earliest) || !timestamp(v.CheckedAt) || v.CheckedAt.Before(earliest) || v.CheckedAt.After(now) {
		return ErrRecovery
	}
	s := v.Session
	if !playbackSession(s, now) || s.ID != supplied.ID || s.Account.ID != supplied.Account.ID || s.Generation != supplied.Generation ||
		s.AccessHash != supplied.AccessHash || s.Key != supplied.Key || s.PasswordResetBaseline != supplied.PasswordResetBaseline {
		return identity.ErrSessionStale
	}
	switch v.Role {
	case "student", "instructor", "admin", "super_admin":
	default:
		return identity.ErrForbidden
	}
	if !v.PurchaseConfirmed || v.Held || !v.Visible || v.Removed {
		return identity.ErrForbidden
	}
	if !canonicalID(v.BatchID) || !revision(v.RecoveryEpoch) || !revision(v.HoldRevision) || !revision(v.SecurityRevision) ||
		!revision(v.FinanceRevision) || !revision(v.VisibilityRevision) {
		return ErrRecovery
	}
	if v.Revision != req.ExpectedRevision {
		return ErrConflict
	}
	a := v.Access
	if a.AccountID != s.Account.ID || a.BatchID != v.BatchID || !canonicalID(a.CourseID) || !canonicalID(a.OrderID) ||
		!canonicalID(a.OperationID) || !opaque(a.PaymentID, 256) || !authority(a.Authority) ||
		a.Authority.AccountID != s.Account.ID || a.Authority.Issuer != s.Key.Issuer || a.Authority.Subject != s.Key.Subject ||
		a.Authority.PasswordReset != s.PasswordResetBaseline || !a.CheckedAt.Equal(v.CheckedAt) {
		return identity.ErrForbidden
	}
	decision := entitlements.Resolve(entitlements.Request{Subject: entitlements.Subject{ID: s.Account.ID, Active: true, SessionCurrent: true, ProfileComplete: true},
		Enrollment: entitlements.Enrollment{StudentID: a.AccountID, BatchID: a.BatchID, State: v.Enrollment, PurchaseConfirmedAt: a.PurchaseConfirmedAt},
		Resource:   entitlements.Resource{BatchID: v.BatchID, Published: true, Visible: v.Visible}, Now: now})
	if !decision.Allowed || !decision.ExpiresAt.Equal(a.ExpiresAt) {
		return identity.ErrForbidden
	}
	p := v.Publication
	if !p.Confirmed || !canonicalID(p.OperationID) || !hexString(p.ResultSHA256, 64) || !canonicalID(p.PreparationOperationID) ||
		!canonicalID(p.DecodeOperationID) || !validSourceReference(p.Source) || p.PublishedAt.After(now) ||
		ValidatePostProbeAsset(p.Input, p.PostProbe, p.ProbeConfirmedAt, p.ReadStartedAt, p.PublishedAt) != nil {
		return ErrNotReady
	}
	b := p.Input.ExpectedBinding
	if b.RecordingID != id || b.PartID != req.PartID || b.Generation != req.ExpectedGeneration || !objectBinds(v.Source, b) {
		return ErrConflict
	}
	return nil
}

func playbackAuthorizationDigest(v PlaybackSnapshot) (string, error) {
	// These clocks describe the current read, not a new authority revision.
	v.CheckedAt, v.Access.CheckedAt = time.Time{}, time.Time{}
	v.Session.RefreshCiphertext, v.Session.CSRFToken = nil, ""
	return digest(v)
}
