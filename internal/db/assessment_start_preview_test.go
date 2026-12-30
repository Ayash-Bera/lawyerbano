package db_test

import (
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

type assessmentStartCounters struct {
	OrderRows           int    `json:"order_rows"`
	AttemptRows         int    `json:"attempt_rows"`
	StartOperations     int    `json:"start_operations"`
	StartAborts         int    `json:"start_aborts"`
	StartResults        int    `json:"start_results"`
	ProviderCreateCalls int    `json:"provider_create_calls"`
	ProviderOrderRows   int    `json:"provider_order_rows"`
	StartState          string `json:"start_state"`
}
type assessmentStartPreview struct {
	Nonproduction    bool                    `json:"nonproduction"`
	SessionPath      string                  `json:"session_path"`
	IdempotencyKey   string                  `json:"idempotency_key"`
	Request          assessments.Start       `json:"request"`
	Order            assessments.Order       `json:"order"`
	Offer            assessments.Offer       `json:"offer"`
	StartOperationID string                  `json:"start_operation_id"`
	Attempt          *assessments.Attempt    `json:"attempt,omitempty"`
	Counters         assessmentStartCounters `json:"counters"`
}

func seedAssessmentStartPreview(f assessmentFixture, scenario string, provider *assessmentPreviewProvider, service *assessments.Service) (out assessmentStartPreview, err error) {
	out.Nonproduction, out.SessionPath = true, "/__test/session/recovery-"+scenario
	out.Offer = f.offers[0]
	out.IdempotencyKey = uuid.NewString()
	out.StartOperationID = out.IdempotencyKey
	out.Request = assessments.Start{OfferID: out.Offer.ID, Name: "Start recovery learner", Profile: "Nonproduction recovery practice"}
	out.Order, err = service.Create(f.ctx, f.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true})
	if err != nil {
		return
	}
	local := provider.local(out.Order.ID)
	local.payment = payments.ProviderPayment{ID: "payment_preview_" + out.Order.ID, OrderID: local.order.ID, MerchantContext: local.order.MerchantContext, Total: local.order.Total, Captured: true, Status: "captured"}
	out.Order, err = service.ReconcileAccount(f.ctx, f.session, out.Order.ID)
	if err != nil {
		return
	}
	stage := ""
	if scenario == "start-abort" {
		stage = "intent"
	} else if scenario == "start-pending" {
		stage = "applied"
	}
	f.journal.mu.Lock()
	f.journal.failStage, f.journal.failID = stage, out.IdempotencyKey
	f.journal.mu.Unlock()
	a, startErr := f.api.Start(f.ctx, f.session, out.IdempotencyKey, out.Request)
	if scenario != "start-pending" {
		f.journal.mu.Lock()
		f.journal.failStage, f.journal.failID = "", ""
		f.journal.mu.Unlock()
	}
	if stage == "" {
		if startErr != nil {
			return out, startErr
		}
		out.Attempt = &a
		return
	}
	if !errors.Is(startErr, checkout.ErrPending) {
		return out, fmt.Errorf("expected interrupted start: %w", startErr)
	}
	if scenario == "start-pending" {
		// This setup snapshot proves the committed clock without publishing an unverified API result.
		out.Attempt = &assessments.Attempt{}
		err = f.owner.QueryRow(f.ctx, "SELECT id,offer_id,name,profile,status,revision,started_at,deadline_at FROM app.assessment_attempts WHERE id=$1", out.IdempotencyKey).Scan(&out.Attempt.ID, &out.Attempt.OfferID, &out.Attempt.Name, &out.Attempt.Profile, &out.Attempt.Status, &out.Attempt.Revision, &out.Attempt.StartedAt, &out.Attempt.DeadlineAt)
		return
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", out.IdempotencyKey); err != nil {
		return
	}
	err = f.store.ReconcileFinancial(f.ctx)
	return
}

func (p *assessmentStartPreview) refresh(f assessmentFixture, provider *assessmentPreviewProvider) error {
	c := &p.Counters
	if err := f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.assessment_orders WHERE account_id=$1),(SELECT count(*) FROM app.assessment_attempts WHERE account_id=$1),count(*),count(*) FILTER (WHERE state='confirmed' AND convert_from(result_body,'UTF8')::jsonb->>'error'='operation_aborted'),count(*) FILTER (WHERE state='confirmed' AND convert_from(result_body,'UTF8')::jsonb ? 'data') FROM app.financial_operations WHERE kind='assessment_start' AND actor_id=$1`, f.session.Account.ID).Scan(&c.OrderRows, &c.AttemptRows, &c.StartOperations, &c.StartAborts, &c.StartResults); err != nil {
		return err
	}
	local := provider.local(p.Order.ID)
	c.ProviderCreateCalls = local.calls
	if local.order.ID != "" {
		c.ProviderOrderRows = 1
	}
	return f.owner.QueryRow(f.ctx, "SELECT state FROM app.financial_operations WHERE id=$1", p.IdempotencyKey).Scan(&c.StartState)
}
