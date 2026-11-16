package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

type downloadTarget struct {
	Kind, ID, OrderID, SourceOperationID string
	Revision                             uint64
	Artifact                             finance.Artifact
}
type downloadRecord struct {
	Target           downloadTarget
	ActorID, AuditID string
	CreatedAt        time.Time
	Grant            finance.DownloadGrant
}

func (s *PaymentStore) downloadTarget(ctx context.Context, tx pgx.Tx, session identity.Session, kind, id string, proof securityHistory) (downloadTarget, error) {
	t := downloadTarget{Kind: kind, ID: id}
	if _, err := s.exportBrowser(ctx, tx, session); err != nil {
		return t, err
	}
	if err := exportSecurityCurrent(ctx, tx, proof); err != nil {
		return t, err
	}
	if kind == "document" {
		d, confirmed, err := loadDocument(ctx, tx, id, true)
		if err != nil {
			return t, err
		}
		if _, _, err = s.refundOrder(ctx, tx, session, d.OrderID, false); err != nil {
			return t, err
		}
		if !confirmed || d.OperationStatus != "confirmed" || d.Status != "ready" || d.SHA256 == nil {
			return t, checkout.ErrUnavailable
		}
		t.OrderID, t.Revision = d.OrderID, d.Revision
		var a finance.DocumentArtifact
		var result, applied []byte
		err = tx.QueryRow(ctx, `SELECT a.object_key,a.sha256,a.image_id,a.manifest_sha256,a.size,a.result_operation_id,r.result,f.result_body FROM app.document_artifacts a JOIN app.document_render_results r ON r.operation_id=a.result_operation_id AND r.document_id=a.document_id JOIN app.financial_operations f ON f.id=r.operation_id JOIN app.finance_documents d ON d.id=a.document_id WHERE a.document_id=$1 AND f.state='confirmed' AND d.change_operation_id=f.id`, id).Scan(&a.ObjectKey, &a.SHA256, &a.ImageID, &a.ManifestSHA256, &a.Size, &t.SourceOperationID, &result, &applied)
		if err != nil {
			return t, checkout.ErrUnavailable
		}
		want, _ := json.Marshal(finance.DocumentResult{Artifact: &a})
		var receipt financialResult
		var data struct {
			Result *finance.DocumentResult `json:"result"`
		}
		if !bytes.Equal(want, result) || finance.ValidateDocumentResult(id, finance.DocumentResult{Artifact: &a}) != nil || json.Unmarshal(applied, &receipt) != nil || receipt.Error != "" || json.Unmarshal(receipt.Data, &data) != nil || data.Result == nil || data.Result.Artifact == nil || *data.Result.Artifact != a || data.Result.ErrorCode != "" {
			return t, checkout.ErrRecovery
		}
		t.Artifact = finance.Artifact{ObjectKey: a.ObjectKey, SHA256: a.SHA256, Size: a.Size}
	} else if kind == "export" {
		v, err := loadExport(ctx, tx, id)
		if err != nil {
			return t, err
		}
		if v.created.ActorID != session.Account.ID {
			return t, checkout.ErrNotFound
		}
		if err = s.exportWorkAuthority(ctx, tx, v.created, proof); err != nil {
			return t, err
		}
		if err = requireCurrentExport(ctx, tx, id, session.Account.ID, v.created.Request); err != nil {
			return t, err
		}
		var now time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return t, err
		}
		if v.view(now).Status != "ready" || v.result == nil || v.result.Result.Artifact == nil {
			return t, checkout.ErrUnavailable
		}
		a := v.result.Result.Artifact
		t.SourceOperationID = v.lastID
		t.Artifact = finance.Artifact{ObjectKey: a.ObjectKey, SHA256: a.SHA256, Size: a.Size}
	} else {
		return t, checkout.ErrValidation
	}
	_, err := s.exportBrowser(ctx, tx, session)
	return t, err
}

func (s *PaymentStore) CreateDocumentDownload(ctx context.Context, session identity.Session, id, key string, in finance.RevisionRequest) (finance.DownloadGrant, error) {
	if in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 {
		return finance.DownloadGrant{}, checkout.ErrValidation
	}
	return s.createDownload(ctx, session, "document", id, key, in.ExpectedRevision)
}
func (s *PaymentStore) CreateExportDownload(ctx context.Context, session identity.Session, id, key string) (finance.DownloadGrant, error) {
	return s.createDownload(ctx, session, "export", id, key, 0)
}
func (s *PaymentStore) createDownload(ctx context.Context, session identity.Session, kind, id, key string, revision uint64) (finance.DownloadGrant, error) {
	if !canonicalID(id) || !canonicalID(key) {
		return finance.DownloadGrant{}, checkout.ErrValidation
	}
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return finance.DownloadGrant{}, err
	}
	fence, err := s.verifyDocumentFence(ctx, key, true, true)
	if err != nil {
		return finance.DownloadGrant{}, err
	}
	target, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (downloadTarget, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return downloadTarget{}, err
		}
		if err := checkDocumentFence(ctx, tx, fence, true); err != nil {
			return downloadTarget{}, err
		}
		return s.downloadTarget(ctx, tx, session, kind, id, proof)
	})
	if err != nil {
		return finance.DownloadGrant{}, err
	}
	if target.Revision != revision {
		return finance.DownloadGrant{}, checkout.ErrConflict
	}
	check := func(ctx context.Context, tx pgx.Tx) error {
		v, e := s.downloadTarget(ctx, tx, session, kind, id, proof)
		if e != nil {
			return e
		}
		if v != target {
			return checkout.ErrConflict
		}
		return nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if e := check(ctx, tx); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,$2,$3)`, key, kind, id)
		return e
	}
	_, err = s.documentCritical(ctx, key, "download_grant", session.Account.ID, target.OrderID, target, reserve, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if e := check(ctx, tx); e != nil {
			return nil, e
		}
		var now time.Time
		if e := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return nil, e
		}
		audit, e := reportAudit(ctx, tx, session.Account.ID, id, key, "download_grant", revision, "")
		if e != nil {
			return nil, e
		}
		grant := finance.DownloadGrant{DownloadID: key, ExpiresAt: now.UTC().Add(finance.DownloadLifetime), ContentPath: "/v1/downloads/" + key}
		_, e = tx.Exec(ctx, `INSERT INTO app.finance_downloads(id,actor_id,resource_kind,resource_id,source_operation_id,resource_revision,object_key,sha256,size,created_at,expires_at,audit_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, key, session.Account.ID, kind, id, target.SourceOperationID, revision, target.Artifact.ObjectKey, target.Artifact.SHA256, target.Artifact.Size, now, grant.ExpiresAt, audit)
		if e == nil {
			e = check(ctx, tx)
		}
		return downloadRecord{Target: target, ActorID: session.Account.ID, AuditID: audit, CreatedAt: now.UTC(), Grant: grant}, e
	})
	if err != nil {
		return finance.DownloadGrant{}, err
	}
	w, err := s.readDownload(ctx, session, key, false)
	return w.Grant, err
}

func (s *PaymentStore) DownloadWork(ctx context.Context, session identity.Session, id string) (finance.DownloadWork, error) {
	return s.readDownload(ctx, session, id, true)
}
func (s *PaymentStore) readDownload(ctx context.Context, session identity.Session, id string, checkExpiry bool) (finance.DownloadWork, error) {
	if !canonicalID(id) {
		return finance.DownloadWork{}, checkout.ErrValidation
	}
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return finance.DownloadWork{}, err
	}
	h, err := s.verifiedHistory(ctx)
	if err != nil {
		return finance.DownloadWork{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.DownloadWork, error) {
		out := finance.DownloadWork{}
		epoch, revision, e := s.lock(ctx, tx)
		if e != nil {
			return out, e
		}
		if epoch != h.Epoch || revision != h.Revision {
			return out, checkout.ErrRecovery
		}
		if _, e = s.exportBrowser(ctx, tx, session); e != nil {
			return out, e
		}
		var row downloadRecord
		var raw []byte
		var state string
		e = tx.QueryRow(ctx, `SELECT g.resource_kind,g.resource_id,coalesce(o.order_id::text,''),g.source_operation_id,g.resource_revision,g.object_key,g.sha256,g.size,g.actor_id,g.audit_id,g.created_at,g.expires_at,o.state,o.result_body FROM app.finance_downloads g JOIN app.financial_operations o ON o.id=g.id AND o.actor_id=g.actor_id AND o.kind='download_grant' JOIN app.finance_operation_resources r ON r.operation_id=g.id AND r.resource_kind=g.resource_kind AND r.resource_id=g.resource_id WHERE g.id=$1 AND g.actor_id=$2`, id, session.Account.ID).Scan(&row.Target.Kind, &row.Target.ID, &row.Target.OrderID, &row.Target.SourceOperationID, &row.Target.Revision, &row.Target.Artifact.ObjectKey, &row.Target.Artifact.SHA256, &row.Target.Artifact.Size, &row.ActorID, &row.AuditID, &row.CreatedAt, &row.Grant.ExpiresAt, &state, &raw)
		if errors.Is(e, pgx.ErrNoRows) {
			return out, checkout.ErrNotFound
		}
		if e != nil {
			return out, e
		}
		if state != "confirmed" {
			return out, checkout.ErrPending
		}
		row.Grant.DownloadID = id
		row.Grant.ContentPath = "/v1/downloads/" + id
		var receipt financialResult
		var recorded downloadRecord
		if json.Unmarshal(raw, &receipt) != nil || receipt.Error != "" || json.Unmarshal(receipt.Data, &recorded) != nil || recorded.Target != row.Target || recorded.ActorID != row.ActorID || recorded.AuditID != row.AuditID || !recorded.CreatedAt.Equal(row.CreatedAt) || recorded.Grant.DownloadID != id || recorded.Grant.ContentPath != row.Grant.ContentPath || !recorded.Grant.ExpiresAt.Equal(row.Grant.ExpiresAt) {
			return out, checkout.ErrRecovery
		}
		current, e := s.downloadTarget(ctx, tx, session, row.Target.Kind, row.Target.ID, proof)
		if e != nil {
			return out, e
		}
		if current != row.Target {
			return out, checkout.ErrConflict
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return out, e
		}
		if checkExpiry && !now.Before(row.Grant.ExpiresAt) {
			return out, finance.ErrDownloadExpired
		}
		out = finance.DownloadWork{Grant: row.Grant, ResourceKind: row.Target.Kind, ResourceID: row.Target.ID, Artifact: row.Target.Artifact}
		return out, nil
	})
}
