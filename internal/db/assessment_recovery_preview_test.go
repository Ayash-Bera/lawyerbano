package db_test

import (
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

type assessmentRecoveryCounters struct {
	OrderRows            int    `json:"order_rows"`
	AttemptRows          int    `json:"attempt_rows"`
	ProviderCreateCalls  int    `json:"provider_create_calls"`
	ProviderOrderRows    int    `json:"provider_order_rows"`
	CompletionAborts     int    `json:"completion_aborts"`
	CompletionResults    int    `json:"completion_results"`
	CompletedAttemptRows int    `json:"completed_attempt_rows"`
	AttemptStatus        string `json:"attempt_status,omitempty"`
	DispatchState        string `json:"dispatch_state"`
}

type assessmentRecoveryPreview struct {
	Nonproduction      bool                       `json:"nonproduction"`
	SessionPath        string                     `json:"session_path"`
	IdempotencyKey     string                     `json:"idempotency_key"`
	Request            assessments.CreateOrder    `json:"request"`
	Order              assessments.Order          `json:"order"`
	Offer              assessments.Offer          `json:"offer"`
	Attempt            *assessments.Attempt       `json:"attempt,omitempty"`
	AbortedOperationID string                     `json:"aborted_operation_id,omitempty"`
	Counters           assessmentRecoveryCounters `json:"counters"`
}

func seedAssessmentRecoveryPreview(f assessmentFixture, scenario string, provider *assessmentPreviewProvider, service *assessments.Service) (out assessmentRecoveryPreview, err error) {
	out.Nonproduction = true
	out.SessionPath = "/__test/session/recovery-" + scenario
	out.Offer = f.offers[0]
	choice := f.choice
	if scenario == "expiry" {
		out.Offer.ID, out.Offer.Version, out.Offer.DurationSeconds = uuid.NewString(), 2, 30
		out.Offer.Title = "NONPRODUCTION expiry recovery practice"
		choice = assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION expiry recovery", Kind: "single", Currency: "INR", TotalPaise: 300, Terms: "Disposable recovery fixture, no real purchase", Nonproduction: true, Items: []assessments.Item{{OfferID: out.Offer.ID, Title: out.Offer.Title, AmountPaise: 300}}}
		if err = f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Offer: &out.Offer}); err != nil {
			return
		}
		if err = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: out.Offer.ID, Published: true, ApprovalRef: "nonproduction expiry recovery"}); err != nil {
			return
		}
		if err = f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &choice}); err != nil {
			return
		}
		if err = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: choice.ID, Published: true, ApprovalRef: "nonproduction expiry recovery"}); err != nil {
			return
		}
	}
	out.Request = assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true}
	out.IdempotencyKey = uuid.NewString()
	if scenario == "legacy-checkout" {
		out.Request.AttemptID, out.Order, err = db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, out.Offer.ID, choice.ID)
		if err != nil {
			return
		}
		out.IdempotencyKey = out.Order.ID
		provider.local(out.Order.ID).unsent = true
		out.Order, err = service.Create(f.ctx, f.session, out.IdempotencyKey, out.Request)
		if !errors.Is(err, checkout.ErrPaymentUnavailable) {
			return out, fmt.Errorf("expected original unsent dispatch: %w", err)
		}
		err = nil
		return
	}
	out.Order, err = service.Create(f.ctx, f.session, out.IdempotencyKey, out.Request)
	if err != nil {
		return
	}
	local := provider.local(out.Order.ID)
	local.payment = payments.ProviderPayment{ID: "payment_preview_" + out.Order.ID, OrderID: local.order.ID, MerchantContext: local.order.MerchantContext, Total: local.order.Total, Captured: true, Status: "captured"}
	out.Order, err = service.ReconcileAccount(f.ctx, f.session, out.Order.ID)
	if err != nil {
		return
	}
	a, err := f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: out.Offer.ID, Name: "Recovery practice learner"})
	if err != nil {
		return out, err
	}
	a, err = f.api.Save(f.ctx, f.session, a.ID, assessments.Save{Revision: a.Revision, Answers: []assessments.Answer{{QuestionID: "q1", OptionID: "a"}, {QuestionID: "q2", OptionID: "a"}, {QuestionID: "q3", OptionID: "a"}}})
	if err != nil {
		return out, err
	}
	out.Attempt = &a
	f.journal.mu.Lock()
	f.journal.failStage = "intent"
	f.journal.mu.Unlock()
	_, interrupted := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: a.Revision})
	f.journal.mu.Lock()
	f.journal.failStage = ""
	f.journal.mu.Unlock()
	if !errors.Is(interrupted, checkout.ErrPending) {
		return out, fmt.Errorf("expected interrupted completion: %w", interrupted)
	}
	if err = f.owner.QueryRow(f.ctx, `SELECT id::text FROM app.financial_operations WHERE kind='assessment_bind' AND state='prepared' AND convert_from(intent_body,'UTF8')::jsonb#>>'{request,ID}'=$1`, a.ID).Scan(&out.AbortedOperationID); err != nil {
		return
	}
	// Age only the interrupted financial intent; the immutable attempt clock stays real.
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", out.AbortedOperationID); err != nil {
		return
	}
	if err = f.store.ReconcileFinancial(f.ctx); err != nil {
		return
	}
	var confirmed bool
	if err = f.owner.QueryRow(f.ctx, `SELECT state='confirmed' AND convert_from(result_body,'UTF8')::jsonb='{"error":"operation_aborted"}'::jsonb FROM app.financial_operations WHERE id=$1`, out.AbortedOperationID).Scan(&confirmed); err == nil && !confirmed {
		err = errors.New("completion abort was not confirmed")
	}
	return
}

func (p *assessmentRecoveryPreview) refresh(f assessmentFixture, provider *assessmentPreviewProvider) error {
	var err error
	p.Order, err = f.api.Order(f.ctx, f.session, p.Order.ID)
	if err != nil {
		return err
	}
	c := &p.Counters
	if err = f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.assessment_orders WHERE account_id=$1),(SELECT count(*) FROM app.assessment_attempts WHERE account_id=$1),(SELECT dispatch_state FROM app.assessment_orders WHERE id=$2)`, f.session.Account.ID, p.Order.ID).Scan(&c.OrderRows, &c.AttemptRows, &c.DispatchState); err != nil {
		return err
	}
	local := provider.local(p.Order.ID)
	c.ProviderCreateCalls = local.calls
	if local.order.ID != "" {
		c.ProviderOrderRows = 1
	}
	if p.Attempt != nil {
		if err = f.owner.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE state='confirmed' AND convert_from(result_body,'UTF8')::jsonb->>'error'='operation_aborted'),count(*) FILTER (WHERE state='confirmed' AND convert_from(result_body,'UTF8')::jsonb ? 'data') FROM app.financial_operations WHERE kind='assessment_bind' AND convert_from(intent_body,'UTF8')::jsonb#>>'{request,ID}'=$1`, p.Attempt.ID).Scan(&c.CompletionAborts, &c.CompletionResults); err != nil {
			return err
		}
		return f.owner.QueryRow(f.ctx, "SELECT status,CASE WHEN result IS NULL THEN 0 ELSE 1 END FROM app.assessment_attempts WHERE id=$1", p.Attempt.ID).Scan(&c.AttemptStatus, &c.CompletedAttemptRows)
	}
	return nil
}
