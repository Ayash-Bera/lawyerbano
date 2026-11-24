package media

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type PlaybackRepository interface {
	AuthorizePlayback(context.Context, identity.Session, string, PlaybackRequest) (PlaybackWork, error)
	ConfirmPlayback(context.Context, identity.Session, PlaybackWork) (PlaybackWork, error)
}

type PlaybackConfig struct {
	Available      bool
	CustomerOrigin string
}

type PlaybackService struct {
	repository PlaybackRepository
	signer     PlaybackSigner
	config     PlaybackConfig
	now        func() time.Time
}

func NewPlaybackService(config PlaybackConfig, repository PlaybackRepository, signer PlaybackSigner, now func() time.Time) (*PlaybackService, error) {
	if now == nil || !streamCustomerOrigin(config.CustomerOrigin) || repository == nil || signer == nil || streamNil(repository) || streamNil(signer) {
		return nil, ErrValidation
	}
	return &PlaybackService{repository, signer, config, now}, nil
}

func (s *PlaybackService) Grant(ctx context.Context, session identity.Session, recording string, request PlaybackRequest) (PlaybackGrant, error) {
	if s == nil || !s.config.Available {
		return PlaybackGrant{}, ErrUnavailable
	}
	if ctx == nil || !canonicalID(recording) || ValidatePlayback(request) != nil {
		return PlaybackGrant{}, ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return PlaybackGrant{}, err
	}
	start := s.now()
	if !playbackSession(session, start) {
		return PlaybackGrant{}, ErrPlayback
	}
	work, err := s.repository.AuthorizePlayback(ctx, session, recording, request)
	if err != nil {
		return PlaybackGrant{}, err
	}
	now := s.now()
	if ctx.Err() != nil {
		return PlaybackGrant{}, ctx.Err()
	}
	if now.Before(start) || !playbackSession(session, now) || !validPlaybackWork(work, session, recording, request, start, now) {
		return PlaybackGrant{}, ErrPlayback
	}
	window, err := PlaybackTimes(now, playbackExpiry(session, work.AccessExpiresAt))
	if err != nil {
		return PlaybackGrant{}, err
	}
	token, err := s.signer.Sign(ctx, work.UID, window.ExpiresAt)
	if err != nil {
		return PlaybackGrant{}, err
	}
	if ctx.Err() != nil {
		return PlaybackGrant{}, ctx.Err()
	}
	signedAt := s.now()
	if signedAt.Before(now) || !playbackSession(session, signedAt) || token.UID != work.UID || !playbackToken(token.Value) || !timestamp(token.ExpiresAt) ||
		!token.ExpiresAt.After(signedAt) || token.ExpiresAt.After(window.ExpiresAt) || !token.ExpiresAt.Equal(token.ExpiresAt.Truncate(time.Second)) {
		return PlaybackGrant{}, ErrPlayback
	}
	confirmed, err := s.repository.ConfirmPlayback(ctx, session, work)
	if err != nil {
		return PlaybackGrant{}, err
	}
	completed := s.now()
	if ctx.Err() != nil {
		return PlaybackGrant{}, ctx.Err()
	}
	if completed.Before(signedAt) || !playbackSession(session, completed) || !validPlaybackWork(confirmed, session, recording, request, signedAt, completed) ||
		confirmed.UID != work.UID || confirmed.VisibilityRevision != work.VisibilityRevision || confirmed.Authority != work.Authority || confirmed.AuthorizationSHA256 != work.AuthorizationSHA256 ||
		!token.ExpiresAt.After(completed) || token.ExpiresAt.After(playbackExpiry(session, confirmed.AccessExpiresAt)) {
		return PlaybackGrant{}, ErrPlayback
	}
	renewal, err := PlaybackTimes(completed, token.ExpiresAt)
	if err != nil {
		return PlaybackGrant{}, err
	}
	return PlaybackGrant{RecordingID: recording, PartID: request.PartID, RecordingRevision: confirmed.Revision,
		Generation: confirmed.Generation, PlayerURL: s.config.CustomerOrigin + "/" + token.Value + "/iframe",
		IssuedAt: window.IssuedAt, ExpiresAt: token.ExpiresAt, RenewAfter: renewal.RenewAfter, ServerNow: completed.UTC()}, nil
}

func validPlaybackWork(w PlaybackWork, session identity.Session, recording string, request PlaybackRequest, earliest, now time.Time) bool {
	return w.RecordingID == recording && w.PartID == request.PartID && w.SessionID == session.ID &&
		w.Revision == request.ExpectedRevision && w.Generation == request.ExpectedGeneration && revision(w.VisibilityRevision) &&
		hexString(w.UID, 32) && authority(w.Authority) && w.Authority.AccountID == session.Account.ID &&
		w.Authority.Issuer == session.Key.Issuer && w.Authority.Subject == session.Key.Subject && w.Authority.PasswordReset == session.PasswordResetBaseline &&
		timestamp(w.CheckedAt) && !w.CheckedAt.Before(earliest) && !w.CheckedAt.After(now) &&
		timestamp(w.AccessExpiresAt) && w.AccessExpiresAt.After(now)
}

func playbackSession(s identity.Session, now time.Time) bool {
	return timestamp(now) && canonicalID(s.ID) && canonicalID(s.Account.ID) && revision(s.Generation) &&
		!s.Revoked && !s.Rotating && !s.Account.Disabled && s.Account.EmailVerified && s.Account.ProfileComplete &&
		s.AccessExpiresAt.After(now) && s.AbsoluteExpiresAt.After(now) && s.IdleExpiresAt.After(now)
}

func playbackExpiry(s identity.Session, access time.Time) time.Time {
	for _, end := range []time.Time{s.AccessExpiresAt, s.AbsoluteExpiresAt, s.IdleExpiresAt} {
		if end.Before(access) {
			access = end
		}
	}
	return access
}

func playbackToken(value string) bool {
	if len(value) > 8192 {
		return false
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		decoded, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil || len(decoded) == 0 || base64.RawURLEncoding.EncodeToString(decoded) != part {
			return false
		}
	}
	return true
}
