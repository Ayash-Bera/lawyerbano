package db

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
)

func (r *MediaRepository) AuthorizePlayback(ctx context.Context, session identity.Session, id string, request media.PlaybackRequest) (media.PlaybackWork, error) {
	if !canonicalID(id) || media.ValidatePlayback(request) != nil {
		return media.PlaybackWork{}, media.ErrValidation
	}
	if err := r.input(ctx, session); err != nil {
		return media.PlaybackWork{}, err
	}
	// A legacy asset/probe projection cannot substitute for a publication receipt.
	return media.PlaybackWork{}, media.ErrUnavailable
}

func (r *MediaRepository) ConfirmPlayback(ctx context.Context, session identity.Session, work media.PlaybackWork) (media.PlaybackWork, error) {
	if !canonicalID(work.RecordingID) || !canonicalID(work.PartID) || work.SessionID != session.ID {
		return media.PlaybackWork{}, media.ErrValidation
	}
	if err := r.input(ctx, session); err != nil {
		return media.PlaybackWork{}, err
	}
	return media.PlaybackWork{}, media.ErrUnavailable
}
