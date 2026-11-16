package db

import (
	"context"
	"slices"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type paymentReviewCase struct {
	ID, OrderID, Code, PaymentID, WinningOrderID, WinningPaymentID, ObservationID string
	OpenedAt                                                                      time.Time
}

func paymentReviews(ctx context.Context, tx pgx.Tx, v checkout.StoredOrder, observationID string, observation payments.VerifiedObservation, decision payments.DecisionContext, transition *payments.Transition) ([]paymentReviewCase, error) {
	if slices.Contains(transition.ReviewReasons, payments.DuplicatePurchase) {
		winnerOrder, winnerPayment := v.Order.ID, v.State.Financial.CapturedPaymentID
		if existing := decision.ExistingStudentBatchPurchase; existing != nil {
			winnerOrder, winnerPayment = existing.LocalOrderID, existing.PaymentID
		}
		if winnerPayment == "" {
			return nil, checkout.ErrRecovery
		}
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("duplicate:"+v.Order.ID+":"+observation.Payment.ID)).String()
		if _, err := tx.Exec(ctx, `INSERT INTO app.payment_review_cases(id,order_id,code,payment_id,winning_order_id,winning_payment_id,observation_id,opened_at) VALUES($1,$2,'duplicate_purchase',$3,$4,$5,$6,$7) ON CONFLICT(order_id,code,payment_id) DO NOTHING`, id, v.Order.ID, observation.Payment.ID, winnerOrder, winnerPayment, observationID, decision.CommitTime); err != nil {
			return nil, err
		}
	}
	// An older unsuccessful attempt cannot replace the winning capture's review state.
	if v.State.Financial.Captured && len(transition.ReviewReasons) == 1 && transition.ReviewReasons[0] == payments.NotCaptured {
		transition.ReviewReasons = make([]payments.ReviewReason, len(v.Order.ReviewReasons))
		for i, reason := range v.Order.ReviewReasons {
			transition.ReviewReasons[i] = payments.ReviewReason(reason)
		}
	}
	rows, err := tx.Query(ctx, `SELECT id,order_id,code,payment_id,winning_order_id,winning_payment_id,observation_id,opened_at FROM app.payment_review_cases WHERE order_id=$1 ORDER BY id LIMIT 501`, v.Order.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cases := []paymentReviewCase{}
	for rows.Next() {
		if len(cases) >= 500 {
			return nil, checkout.ErrRecovery
		}
		var c paymentReviewCase
		if err := rows.Scan(&c.ID, &c.OrderID, &c.Code, &c.PaymentID, &c.WinningOrderID, &c.WinningPaymentID, &c.ObservationID, &c.OpenedAt); err != nil {
			return nil, err
		}
		cases = append(cases, c)
		reason := payments.ReviewReason(c.Code)
		if !slices.Contains(transition.ReviewReasons, reason) {
			transition.ReviewReasons = append(transition.ReviewReasons, reason)
		}
	}
	return cases, rows.Err()
}
