package main

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type financeTaskStore interface {
	BeginPaymentDelivery(context.Context, jobs.Message) (context.Context, error)
	FinanceTask(context.Context, jobs.Message) (db.FinanceTask, error)
	CompletePaymentDelivery(context.Context) error
}

type financeJobHandler struct {
	store           financeTaskStore
	reports, assets bool
	report, export  func(context.Context, string) error
	document        func(context.Context, string, string) error
}

func (h financeJobHandler) Handle(parent context.Context, message jobs.Message) error {
	if h.store == nil {
		return payments.ErrProviderDisabled
	}
	switch message.Kind {
	case "finance_report":
		if !h.reports || h.report == nil {
			return payments.ErrProviderDisabled
		}
	case "document_render":
		if !h.assets || h.document == nil {
			return payments.ErrProviderDisabled
		}
	case "export_csv":
		if !h.assets || h.export == nil {
			return payments.ErrProviderDisabled
		}
	default:
		return jobs.ErrInvalidContract
	}
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	ctx, err := h.store.BeginPaymentDelivery(ctx, message)
	if err != nil {
		return err
	}
	task, err := h.store.FinanceTask(ctx, message)
	if err != nil {
		return err
	}
	if task.ID == "" || task.RequestID != message.OperationKey || (message.Kind != "document_render" && task.ID != task.RequestID) {
		return checkout.ErrConflict
	}
	if !task.Done {
		switch message.Kind {
		case "finance_report":
			err = h.report(ctx, task.ID)
		case "document_render":
			err = h.document(ctx, task.ID, task.RequestID)
		case "export_csv":
			err = h.export(ctx, task.ID)
		}
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.store.CompletePaymentDelivery(ctx)
}

type documentTaskRepository struct {
	finance.DocumentRepository
	id, request string
}

func (r documentTaskRepository) LoadDocumentWork(ctx context.Context, id string) (finance.DocumentWork, error) {
	if id != r.id {
		return finance.DocumentWork{}, checkout.ErrConflict
	}
	w, err := r.DocumentRepository.LoadDocumentWork(ctx, id)
	if err != nil {
		return finance.DocumentWork{}, err
	}
	if w.ID != r.id || w.OperationID != r.request {
		return finance.DocumentWork{}, checkout.ErrConflict
	}
	return w, nil
}

func (r documentTaskRepository) RecordDocumentResult(ctx context.Context, id, request string, result finance.DocumentResult) error {
	if id != r.id || request != r.request {
		return checkout.ErrConflict
	}
	return r.DocumentRepository.RecordDocumentResult(ctx, id, request, result)
}

type exportTaskRepository struct{ *db.PaymentStore }

func (r exportTaskRepository) RecordExportResult(ctx context.Context, id string, result finance.ExportResult) error {
	return r.PaymentStore.RecordExportResult(ctx, id, id, result)
}
