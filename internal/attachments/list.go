package attachments

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type UploadPage struct {
	Uploads    []Upload `json:"uploads"`
	NextCursor *string  `json:"next_cursor"`
}

type UploadListingRepository interface {
	Uploads(context.Context, identity.Session, string, string, int) (UploadPage, error)
}

func (s *Service) Uploads(ctx context.Context, session identity.Session, material, cursor string, limit int) (UploadPage, error) {
	if !s.Available() {
		return UploadPage{}, ErrUnavailable
	}
	repository, ok := s.repository.(UploadListingRepository)
	if !ok || absent(repository) {
		return UploadPage{}, ErrUnavailable
	}
	return repository.Uploads(ctx, session, material, cursor, limit)
}
