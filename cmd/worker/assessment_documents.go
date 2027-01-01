package main

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
)

type assessmentDocumentJobs struct {
	store     *db.AssessmentStore
	financial *db.PaymentStore
	documents *finance.DocumentService
	sender    announcements.Sender
}

func (h assessmentDocumentJobs) Handle(parent context.Context, msg jobs.Message) (bool, error) {
	if msg.Kind != "document_render" || h.store == nil {
		return false, nil
	}
	id, found, err := h.store.AssessmentDocumentTask(parent, msg)
	if err != nil || !found {
		return found, err
	}
	if h.documents == nil {
		return true, assessments.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	ctx, err = h.financial.BeginPaymentDelivery(ctx, msg)
	if err != nil {
		return true, err
	}
	current, found, err := h.store.AssessmentDocumentTask(ctx, msg)
	if err != nil {
		return true, err
	}
	if !found || current != id {
		return true, assessments.ErrConflict
	}
	ready, err := h.store.AssessmentDocumentReady(ctx, id)
	if err != nil {
		return true, err
	}
	if !ready {
		if err = h.documents.Process(ctx, id); err != nil {
			return true, err
		}
		ready, err = h.store.AssessmentDocumentReady(ctx, id)
		if err != nil {
			return true, err
		}
		if !ready {
			return true, assessments.ErrUnavailable
		}
	}
	if h.sender != nil {
		if err = h.store.DeliverAssessmentDocument(ctx, id, h.sender); err != nil {
			return true, err
		}
	}
	return true, h.financial.CompletePaymentDelivery(ctx)
}
