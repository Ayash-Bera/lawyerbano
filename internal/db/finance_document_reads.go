package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func loadDocument(ctx context.Context, tx pgx.Tx, id string, lock bool) (finance.Document, bool, error) {
	var d finance.Document
	var confirmed bool
	var last string
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF d"
	}
	err := tx.QueryRow(ctx, `SELECT d.id,d.order_id,d.kind,a.number,a.financial_period,d.status,a.issued_at,d.original_document_id,x.sha256,d.revision,d.last_operation_id,(c.state='confirmed' AND s.state='confirmed'),l.state FROM app.finance_documents d JOIN app.financial_operations c ON c.id=d.change_operation_id JOIN app.financial_operations l ON l.id=d.last_operation_id JOIN app.financial_operations s ON s.id=d.source_operation_id LEFT JOIN app.document_allocations a ON a.document_id=d.id LEFT JOIN app.document_artifacts x ON x.document_id=d.id WHERE d.id=$1`+suffix, id).Scan(&d.ID, &d.OrderID, &d.Kind, &d.Number, &d.FinancialPeriod, &d.Status, &d.IssuedAt, &d.OriginalDocumentID, &d.SHA256, &d.Revision, &d.LastOperationID, &confirmed, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false, checkout.ErrNotFound
	}
	if err != nil {
		return d, false, err
	}
	d.OperationStatus = "pending"
	if confirmed && last == "confirmed" {
		d.OperationStatus = "confirmed"
	}
	if !confirmed && (d.Status == "ready" || d.Status == "held") {
		d.Status = "render_pending"
	}
	if d.Status != "ready" || d.OperationStatus != "confirmed" {
		d.SHA256 = nil
	}
	return d, confirmed, nil
}

func (s *PaymentStore) documentActions(ctx context.Context, tx pgx.Tx, session identity.Session, d *finance.Document, current bool) error {
	a, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return err
	}
	if !current || d.OperationStatus != "confirmed" {
		return nil
	}
	d.AllowedActions.Download = d.Status == "ready" && d.SHA256 != nil
	if a.Role != "super_admin" || !a.EmailVerified || !a.ProfileComplete {
		return nil
	}
	if d.Status == "render_pending" && d.LastOperationID != nil {
		d.AllowedActions.Render = documentRenderPredecessor(ctx, tx, d.ID, d.OrderID, *d.LastOperationID, d.Revision) == nil
		return nil
	}
	if d.Status != "held" && d.Status != "awaiting_approval" {
		return nil
	}
	if d.Number != nil {
		d.AllowedActions.Render = true
		return nil
	}
	v, err := documentSourceAt(ctx, tx, d.ID, false)
	if err != nil {
		return nil
	}
	approval, err := loadDocumentApproval(ctx, tx, v)
	if err != nil {
		return nil
	}
	var valid bool
	err = tx.QueryRow(ctx, `SELECT merchant_context=$2 AND kind=$3 AND valid_from<=clock_timestamp() AND clock_timestamp()<valid_until AND next_sequence<9223372036854775807 FROM app.document_series WHERE id=$1`, approval.SeriesID, v.Order.Snapshot.MerchantContext, v.Kind).Scan(&valid)
	if err != nil {
		return err
	}
	if v.OriginalID != nil {
		original, confirmed, e := loadDocument(ctx, tx, *v.OriginalID, false)
		if e != nil || !confirmed || original.Status != "ready" || original.OperationStatus != "confirmed" {
			valid = false
		}
	}
	d.AllowedActions.Render = valid
	return nil
}

func (s *PaymentStore) Document(ctx context.Context, session identity.Session, id string) (finance.Document, error) {
	if !canonicalID(id) {
		return finance.Document{}, checkout.ErrValidation
	}
	if err := s.accounts.CheckHistory(ctx); err != nil {
		return finance.Document{}, err
	}
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Document, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return finance.Document{}, err
		}
		d, _, err := loadDocument(ctx, tx, id, false)
		if err != nil {
			return d, err
		}
		if _, _, err = s.refundOrder(ctx, tx, session, d.OrderID, false); err != nil {
			return finance.Document{}, err
		}
		current, err := financialReadCurrent(ctx, tx, h, historyErr == nil)
		if err != nil {
			return d, err
		}
		err = s.documentActions(ctx, tx, session, &d, current)
		return d, err
	})
}

func (s *PaymentStore) documentList(ctx context.Context, session identity.Session, order string, limit int, after string, staff bool) (finance.DocumentPage, error) {
	if limit < 1 || limit > 100 || (after != "" && !canonicalID(after)) || (!staff && !canonicalID(order)) {
		return finance.DocumentPage{}, checkout.ErrValidation
	}
	if err := s.accounts.CheckHistory(ctx); err != nil {
		return finance.DocumentPage{}, err
	}
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.DocumentPage, error) {
		page := finance.DocumentPage{Documents: []finance.Document{}}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return page, err
		}
		if staff {
			if _, err := s.accounts.currentActor(ctx, tx, session, true); err != nil {
				return page, err
			}
		} else {
			if _, _, err := s.refundOrder(ctx, tx, session, order, false); err != nil {
				return page, err
			}
		}
		rows, err := tx.Query(ctx, `SELECT id::text FROM app.finance_documents WHERE ($1='' OR order_id=nullif($1,'')::uuid) AND ($2='' OR id>nullif($2,'')::uuid) ORDER BY id LIMIT $3`, order, after, limit+1)
		if err != nil {
			return page, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return page, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			cursor := ids[limit-1]
			page.NextCursor = &cursor
		}
		current, err := financialReadCurrent(ctx, tx, h, historyErr == nil)
		if err != nil {
			return page, err
		}
		for _, id := range ids {
			d, _, err := loadDocument(ctx, tx, id, false)
			if err != nil {
				return page, err
			}
			if err = s.documentActions(ctx, tx, session, &d, current); err != nil {
				return page, err
			}
			page.Documents = append(page.Documents, d)
		}
		return page, nil
	})
}

func (s *PaymentStore) Documents(ctx context.Context, session identity.Session, order string, limit int, after string) (finance.DocumentPage, error) {
	return s.documentList(ctx, session, order, limit, after, false)
}
func (s *PaymentStore) StaffDocuments(ctx context.Context, session identity.Session, limit int, after string) (finance.DocumentPage, error) {
	return s.documentList(ctx, session, "", limit, after, true)
}

func (s *PaymentStore) documentOperation(ctx context.Context, session identity.Session, id string) (finance.Operation, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Operation, error) {
		out := finance.Operation{OperationID: id, Status: "pending", ResourceKind: "document"}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return out, err
		}
		o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
		if err != nil {
			return out, err
		}
		if _, _, err = s.refundOrder(ctx, tx, session, o.OrderID, false); err != nil {
			return out, err
		}
		if err = tx.QueryRow(ctx, "SELECT resource_id FROM app.finance_operation_resources WHERE operation_id=$1 AND resource_kind='document'", id).Scan(&out.ResourceID); err != nil {
			return out, err
		}
		if o.State == "confirmed" {
			var result financialResult
			if json.Unmarshal(o.Result, &result) != nil {
				return out, checkout.ErrRecovery
			}
			out.Status = "confirmed"
			if result.Error != "" {
				out.Status = "rejected"
				out.ErrorCode = &result.Error
			}
		}
		return out, nil
	})
}

func (s *PaymentStore) DocumentArtifact(ctx context.Context, session identity.Session, id string) (finance.DocumentArtifact, error) {
	if !canonicalID(id) {
		return finance.DocumentArtifact{}, checkout.ErrValidation
	}
	fence, err := s.verifyDocumentFence(ctx, "", false, true)
	if err != nil {
		return finance.DocumentArtifact{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.DocumentArtifact, error) {
		var a finance.DocumentArtifact
		if _, _, err := s.lock(ctx, tx); err != nil {
			return a, err
		}
		if err := checkDocumentFence(ctx, tx, fence, true); err != nil {
			return a, err
		}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return a, err
		}
		d, confirmed, err := loadDocument(ctx, tx, id, false)
		if err != nil {
			return a, err
		}
		if _, _, err = s.refundOrder(ctx, tx, session, d.OrderID, false); err != nil {
			return a, err
		}
		if !confirmed || d.OperationStatus != "confirmed" || d.Status != "ready" || d.SHA256 == nil {
			return a, checkout.ErrUnavailable
		}
		var result, applied []byte
		err = tx.QueryRow(ctx, `SELECT a.object_key,a.sha256,a.image_id,a.manifest_sha256,a.size,r.result,f.result_body FROM app.document_artifacts a JOIN app.document_render_results r ON r.operation_id=a.result_operation_id AND r.document_id=a.document_id JOIN app.financial_operations f ON f.id=r.operation_id JOIN app.finance_documents d ON d.id=a.document_id WHERE a.document_id=$1 AND f.state='confirmed' AND d.change_operation_id=f.id`, id).Scan(&a.ObjectKey, &a.SHA256, &a.ImageID, &a.ManifestSHA256, &a.Size, &result, &applied)
		if err != nil {
			return a, checkout.ErrUnavailable
		}
		want, _ := json.Marshal(finance.DocumentResult{Artifact: &a})
		var receipt financialResult
		var data struct {
			Result *finance.DocumentResult `json:"result"`
		}
		if !bytes.Equal(want, result) || finance.ValidateDocumentResult(id, finance.DocumentResult{Artifact: &a}) != nil || json.Unmarshal(applied, &receipt) != nil || receipt.Error != "" || json.Unmarshal(receipt.Data, &data) != nil || data.Result == nil || data.Result.Artifact == nil || *data.Result.Artifact != a || data.Result.ErrorCode != "" {
			return a, checkout.ErrRecovery
		}
		return a, nil
	})
}
