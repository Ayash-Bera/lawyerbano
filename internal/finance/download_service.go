package finance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

type DownloadRepository interface {
	DownloadWork(context.Context, identity.Session, string) (DownloadWork, error)
}
type DownloadService struct {
	repository DownloadRepository
	objects    ArtifactStore
}

func NewDownloadService(repository DownloadRepository, objects ArtifactStore) *DownloadService {
	return &DownloadService{repository, objects}
}
func (s *DownloadService) Download(ctx context.Context, session identity.Session, id string) (DownloadContent, error) {
	w, err := s.repository.DownloadWork(ctx, session, id)
	if err != nil {
		return DownloadContent{}, err
	}
	u, err := uuid.Parse(w.ResourceID)
	if err != nil || u == uuid.Nil || u.String() != w.ResourceID || w.Grant.DownloadID != id || w.Grant.ContentPath != "/v1/downloads/"+id {
		return DownloadContent{}, checkout.ErrRecovery
	}
	mime, suffix := "application/pdf", ".pdf"
	if w.ResourceKind == "export" {
		mime, suffix = "text/csv", ".csv"
	} else if w.ResourceKind != "document" {
		return DownloadContent{}, checkout.ErrRecovery
	}
	if w.Artifact.ObjectKey != "finance/"+w.ResourceKind+"s/"+w.ResourceID+suffix {
		return DownloadContent{}, checkout.ErrRecovery
	}
	body, err := s.objects.Get(ctx, w.Artifact)
	if err != nil {
		return DownloadContent{}, err
	}
	hash := sha256.Sum256(body)
	if int64(len(body)) != w.Artifact.Size || hex.EncodeToString(hash[:]) != w.Artifact.SHA256 {
		return DownloadContent{}, ErrArtifactConflict
	}
	current, err := s.repository.DownloadWork(ctx, session, id)
	if err != nil {
		return DownloadContent{}, err
	}
	if current != w {
		return DownloadContent{}, checkout.ErrConflict
	}
	if err = ctx.Err(); err != nil {
		return DownloadContent{}, err
	}
	return DownloadContent{Body: body, MIME: mime, Filename: w.ResourceID + suffix}, nil
}
