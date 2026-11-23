package certificates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
)

const AttemptLifetime = 150 * time.Second
const QueueVisibility = 180 * time.Second
const AdmissionLifetime = 30 * time.Minute
const PreparedLifetime = 2 * time.Minute

type DocumentSnapshot struct {
	SchemaVersion   int       `json:"schema_version"`
	Kind            string    `json:"kind"`
	DocumentID      string    `json:"document_id"`
	TemplateID      string    `json:"template_id"`
	TemplateVersion int       `json:"template_version"`
	Locale          string    `json:"locale"`
	Serial          string    `json:"serial"`
	IssuedAt        time.Time `json:"issued_at"`
	Name            string    `json:"name"`
	Course          string    `json:"course"`
	Batch           string    `json:"batch"`
	CompletionDate  string    `json:"completion_date"`
	AttendanceBasis string    `json:"attendance_basis"`
	Operator        string    `json:"operator"`
	Signatory       string    `json:"signatory"`
	ContentVersion  string    `json:"content_version"`
}
type RenderWork struct {
	TaskID   string
	Identity ArtifactIdentity
	Snapshot []byte
	Reserved *Artifact
}
type Renderer interface {
	Render(context.Context, []byte) (documentrender.Result, error)
}
type WorkRepository interface {
	ClaimWork(context.Context, jobs.Message) (time.Time, error)
	LoadRender(context.Context, jobs.Message) (RenderWork, error)
	ReserveRender(context.Context, jobs.Message, RenderWork, Artifact) error
	CompleteRender(context.Context, jobs.Message, RenderWork, Artifact) error
	EvaluateTask(context.Context, jobs.Message) error
}
type Worker struct {
	Repository WorkRepository
	Renderer   Renderer
	Objects    ObjectStore
}

func (w Worker) HandleWork(parent context.Context, msg jobs.Message) error {
	if w.Repository == nil || msg.ID < 1 || msg.ReadCount < 1 || msg.ReadCount > jobs.MaxDeliveries || !validID(msg.OperationKey) {
		return ErrUnavailable
	}
	deadline, err := w.Repository.ClaimWork(parent, msg)
	if err != nil {
		return err
	}
	if deadline.IsZero() || !deadline.After(time.Now()) || deadline.After(time.Now().Add(AttemptLifetime)) {
		return ErrStale
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	if msg.Kind == "certificate_evaluate" {
		return w.Repository.EvaluateTask(ctx, msg)
	}
	if msg.Kind != "certificate_render" || w.Renderer == nil || w.Objects == nil {
		return ErrUnavailable
	}
	work, err := w.Repository.LoadRender(ctx, msg)
	if err != nil {
		return err
	}
	var snap DocumentSnapshot
	if work.TaskID != msg.OperationKey || work.Identity.Validate() != nil || json.Unmarshal(work.Snapshot, &snap) != nil || snap.Kind != "certificate" || snap.DocumentID != work.Identity.IssueID || digest(work.Snapshot) != work.Identity.SnapshotSHA256 {
		return ErrRecovery
	}
	if work.Reserved != nil {
		if work.Reserved.ArtifactIdentity != work.Identity || work.Reserved.Validate() != nil {
			return ErrRecovery
		}
		body, readErr := w.Objects.Get(ctx, *work.Reserved)
		if err = readErr; err == nil {
			if int64(len(body)) != work.Reserved.Size || digest(body) != work.Reserved.SHA256 {
				return ErrConflict
			}
			return w.Repository.CompleteRender(ctx, msg, work, *work.Reserved)
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	result, err := w.Renderer.Render(ctx, bytes.Clone(work.Snapshot))
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if result.ImageID != work.Identity.ImageID || result.ManifestSHA256 != work.Identity.ManifestSHA256 || len(result.PDF) == 0 || len(result.PDF) > MaxPDFBytes || sha256.Sum256(result.PDF) != result.SHA256 {
		return ErrRecovery
	}
	artifact := Artifact{ArtifactIdentity: work.Identity, SHA256: digest(result.PDF), Size: int64(len(result.PDF))}
	if work.Reserved != nil && *work.Reserved != artifact {
		return ErrConflict
	}
	// The digest is durable before the first external write, including ambiguous writes.
	if err = w.Repository.ReserveRender(ctx, msg, work, artifact); err != nil {
		return err
	}
	if err = w.Objects.Put(ctx, artifact, result.PDF); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return w.Repository.CompleteRender(ctx, msg, work, artifact)
}

type GrantAccess struct {
	TokenHash [32]byte
	Artifact  Artifact
	StatusID  string
	Filename  string
}
type DownloadRepository interface {
	ConsumeGrant(context.Context, [32]byte) (GrantAccess, error)
	CheckDownload(context.Context, GrantAccess) error
}
type DownloadService struct {
	Repository DownloadRepository
	Objects    ObjectStore
}

func (s DownloadService) Redeem(parent context.Context, token string) (Download, error) {
	if s.Repository == nil || s.Objects == nil {
		return Download{}, ErrUnavailable
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != token {
		return Download{}, ErrNotFound
	}
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	hash := sha256.Sum256([]byte(token))
	access, err := s.Repository.ConsumeGrant(ctx, hash)
	if err != nil {
		return Download{}, err
	}
	if access.TokenHash != hash || access.Artifact.Validate() != nil {
		return Download{}, ErrRecovery
	}
	body, err := s.Objects.Get(ctx, access.Artifact)
	if err != nil {
		return Download{}, err
	}
	if int64(len(body)) != access.Artifact.Size || digest(body) != access.Artifact.SHA256 {
		return Download{}, ErrConflict
	}
	if err = s.Repository.CheckDownload(ctx, access); err != nil {
		return Download{}, err
	}
	if err = ctx.Err(); err != nil {
		return Download{}, err
	}
	return Download{PDF: body, Filename: access.Filename}, nil
}
