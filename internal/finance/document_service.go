package finance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
)

type DocumentRepository interface {
	LoadDocumentWork(context.Context, string) (DocumentWork, error)
	RecordDocumentResult(context.Context, string, string, DocumentResult) error
}
type DocumentRenderer interface {
	Render(context.Context, []byte) (documentrender.Result, error)
}
type DocumentService struct {
	repository      DocumentRepository
	renderer        DocumentRenderer
	objects         ArtifactStore
	image, manifest string
}

func NewDocumentService(repo DocumentRepository, renderer DocumentRenderer, objects ArtifactStore, image, manifest string) *DocumentService {
	return &DocumentService{repo, renderer, objects, image, manifest}
}
func (s *DocumentService) Process(ctx context.Context, id string) error {
	w, err := s.repository.LoadDocumentWork(ctx, id)
	if err != nil {
		return err
	}
	var snapshot DocumentSnapshot
	if w.ID != id || w.OperationID == "" || w.ImageID != s.image || w.ManifestSHA256 != s.manifest || json.Unmarshal(w.Snapshot, &snapshot) != nil || snapshot.DocumentID != id {
		return checkout.ErrRecovery
	}
	rendered, err := s.renderer.Render(ctx, bytes.Clone(w.Snapshot))
	if err != nil {
		if ctx.Err() != nil {
			if documentRenderCode(err) == "E_CLEANUP_UNCONFIRMED" {
				return &documentrender.Error{Code: "E_CLEANUP_UNCONFIRMED", Cause: errors.Join(documentrender.ErrUnavailable, ctx.Err())}
			}
			return ctx.Err()
		}
		code := documentRenderCode(err)
		recordErr := s.repository.RecordDocumentResult(ctx, id, w.OperationID, DocumentResult{ErrorCode: code})
		if recordErr != nil && code == "E_CLEANUP_UNCONFIRMED" {
			return errors.Join(&documentrender.Error{Code: code, Cause: documentrender.ErrUnavailable}, recordErr)
		}
		return recordErr
	}
	sum := sha256.Sum256(rendered.PDF)
	if rendered.ImageID != w.ImageID || rendered.ManifestSHA256 != w.ManifestSHA256 || len(rendered.PDF) == 0 || len(rendered.PDF) > 10<<20 || sum != rendered.SHA256 {
		return s.repository.RecordDocumentResult(ctx, id, w.OperationID, DocumentResult{ErrorCode: "E_ENVIRONMENT"})
	}
	current, err := s.repository.LoadDocumentWork(ctx, id)
	if err != nil {
		return err
	}
	if current.ID != w.ID || current.OperationID != w.OperationID || current.ImageID != w.ImageID || current.ManifestSHA256 != w.ManifestSHA256 || !bytes.Equal(current.Snapshot, w.Snapshot) {
		return checkout.ErrConflict
	}
	key := "finance/documents/" + id + ".pdf"
	a, err := s.objects.Put(ctx, key, rendered.PDF)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		code := "E_STORAGE"
		if errors.Is(err, ErrArtifactConflict) {
			code = "E_ARTIFACT_CONFLICT"
		}
		return s.repository.RecordDocumentResult(ctx, id, w.OperationID, DocumentResult{ErrorCode: code})
	}
	if a.ObjectKey != key || a.Size != int64(len(rendered.PDF)) || a.SHA256 != hex.EncodeToString(sum[:]) {
		return s.repository.RecordDocumentResult(ctx, id, w.OperationID, DocumentResult{ErrorCode: "E_ARTIFACT_CONFLICT"})
	}
	return s.repository.RecordDocumentResult(ctx, id, w.OperationID, DocumentResult{Artifact: &DocumentArtifact{ObjectKey: a.ObjectKey, SHA256: a.SHA256, Size: a.Size, ImageID: w.ImageID, ManifestSHA256: w.ManifestSHA256}})
}
func documentRenderCode(err error) string {
	var e *documentrender.Error
	if errors.As(err, &e) {
		switch e.Code {
		case "E_ARGUMENTS", "E_JSON", "E_SCHEMA", "E_INPUT_SIZE", "E_GLYPH", "E_ASSET", "E_ENVIRONMENT", "E_PAGE_LIMIT", "E_OUTPUT_SIZE", "E_RESOURCE", "E_RENDER", "E_TEXT_FIDELITY", "E_CLEANUP_UNCONFIRMED":
			return e.Code
		}
	}
	if errors.Is(err, documentrender.ErrLimit) {
		return "E_RESOURCE"
	}
	return "E_ENVIRONMENT"
}
