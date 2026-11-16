package db

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) financeOperationAuthority(ctx context.Context, tx pgx.Tx, session identity.Session, o financialOperation, resource finance.Operation) error {
	if resource.ResourceID == nil || !canonicalID(*resource.ResourceID) {
		return checkout.ErrRecovery
	}
	id := *resource.ResourceID
	if o.Kind == "download_grant" && o.ActorID != session.Account.ID {
		return checkout.ErrNotFound
	}
	var bound bool
	switch resource.ResourceKind {
	case "refund":
		switch o.Kind {
		case "refund_request", "refund_decision", "refund_cancel", "refund_dispatch", "refund_reconcile":
		default:
			return checkout.ErrNotFound
		}
		if o.Kind == "refund_request" && id != o.ID {
			return checkout.ErrRecovery
		}
		if _, _, err := s.refundOrder(ctx, tx, session, o.OrderID, false); err != nil {
			return err
		}
		return nil
	case "document":
		switch o.Kind {
		case "document_sync", "document_render", "document_result", "download_grant":
		default:
			return checkout.ErrNotFound
		}
		if _, _, err := s.refundOrder(ctx, tx, session, o.OrderID, false); err != nil {
			return err
		}
		if o.Kind == "document_sync" {
			return nil
		}
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.finance_documents WHERE id=$1 AND order_id=$2)", id, o.OrderID).Scan(&bound); err != nil {
			return err
		}
	case "export":
		if o.ActorID != session.Account.ID {
			return checkout.ErrNotFound
		}
		switch o.Kind {
		case "export_request":
			bound = o.ID == id
		case "export_result", "download_grant":
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.finance_exports WHERE id=$1 AND actor_id=$2)", id, session.Account.ID).Scan(&bound); err != nil {
				return err
			}
		default:
			return checkout.ErrNotFound
		}
	case "reconciliation":
		if o.Kind != "report_request" && o.Kind != "report_result" {
			return checkout.ErrNotFound
		}
		if _, err := s.reportActor(ctx, tx, session, false); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.finance_report_requests WHERE id=$1 AND merchant_context=$2)", id, s.options.MerchantContext).Scan(&bound); err != nil {
			return err
		}
	case "dispute":
		if o.Kind != "dispute_review" && o.Kind != "dispute_access" && o.Kind != "dispute_reconcile" {
			return checkout.ErrNotFound
		}
		if _, err := s.reportActor(ctx, tx, session, false); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.finance_disputes WHERE id=$1 AND merchant_context=$2)", id, s.options.MerchantContext).Scan(&bound); err != nil {
			return err
		}
	default:
		return checkout.ErrNotFound
	}
	if !bound {
		return checkout.ErrNotFound
	}
	return nil
}
