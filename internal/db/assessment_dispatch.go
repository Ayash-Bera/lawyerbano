package db

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AssessmentStore) AuthorizePayment(ctx context.Context, session identity.Session, id string) (out assessments.PaymentWork, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		if e := s.payments.student(ctx, tx, session, true); e != nil {
			return e
		}
		v, e := s.orderAt(ctx, tx, id)
		if e != nil {
			return e
		}
		if v.Created.AccountID != session.Account.ID {
			return assessments.ErrNotFound
		}
		if v.State.Dispatch != "unknown" || v.State.Status != "pending" || v.State.ProviderOrderID != "" {
			return assessments.ErrConflict
		}
		if !v.View.ServerNow.Before(v.Created.ExpiresAt) {
			return checkout.ErrQuoteExpired
		}
		c, e := s.choiceAt(ctx, tx, v.Created.Choice.ID, true)
		if e != nil {
			return e
		}
		if !sameRecoveryHistory(c, v.Created.Choice) {
			return checkout.ErrOfferChanged
		}
		out = assessmentWork(v)
		return nil
	})
	return
}
func (s *AssessmentStore) ReleaseUnsent(ctx context.Context, id string) error {
	return s.paymentChange(ctx, id, "assessment_unsent", struct{ ID string }{id}, func(_ context.Context, _ pgx.Tx, v assessmentStoredOrder) (assessmentOrderState, error) {
		if v.State.Dispatch != "unknown" || v.State.ProviderOrderID != "" || v.State.PaymentID != "" || v.State.Status != "pending" {
			return v.State, assessments.ErrConflict
		}
		v.State.Dispatch = "prepared"
		return v.State, nil
	})
}
