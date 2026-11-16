package checkout

import (
	"context"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type refundObserver interface {
	ObserveRefunds(context.Context, string, payments.VerifiedObservation, []payments.RefundDetails) error
}

func refundDetails(ctx context.Context, provider payments.RefundProvider, payment payments.ProviderPayment) ([]payments.RefundDetails, int64, bool, error) {
	items := []payments.RefundDetails{}
	seen := map[string]bool{}
	skip := 0
	var sum int64
	for pageIndex := 0; pageIndex < 100; pageIndex++ {
		if err := ctx.Err(); err != nil {
			return items, sum, false, err
		}
		page, err := provider.ListRefunds(ctx, payment.ID, payments.PageQuery{Count: 100, Skip: skip})
		if err != nil {
			return items, sum, false, err
		}
		if page.Complete == page.HasMore || len(page.Items) > 100 || page.NextSkip != skip+len(page.Items) {
			return items, sum, false, ErrPaymentUnavailable
		}
		for _, detail := range page.Items {
			r := detail.Refund
			if r.ID == "" || seen[r.ID] || r.PaymentID != payment.ID || detail.MerchantContext != payment.MerchantContext || r.Total.Currency != payment.Total.Currency || r.Total.AmountPaise <= 0 || r.Total.AmountPaise > payment.Total.AmountPaise || (r.Status != "pending" && r.Status != "processed" && r.Status != "failed") {
				return items, sum, false, ErrPaymentUnavailable
			}
			if len(items) >= 100 {
				return items, sum, false, ErrPaymentUnavailable
			}
			candidate := append(items, detail)
			body, err := json.Marshal(candidate)
			if err != nil || len(body) > 64<<10 {
				return items, sum, false, ErrPaymentUnavailable
			}
			if r.Status == "processed" {
				if r.Total.AmountPaise > payment.Total.AmountPaise-sum {
					return items, sum, false, ErrPaymentUnavailable
				}
				sum += r.Total.AmountPaise
			}
			seen[r.ID] = true
			items = candidate
		}
		if page.Complete {
			return items, sum, true, nil
		}
		if len(page.Items) == 0 {
			return items, sum, false, ErrPaymentUnavailable
		}
		skip = page.NextSkip
	}
	return items, sum, false, ErrPaymentUnavailable
}
