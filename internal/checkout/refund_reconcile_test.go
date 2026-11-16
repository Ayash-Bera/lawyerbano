package checkout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type detailedRepository struct {
	*serviceRepository
	details       []payments.RefundDetails
	completeCalls int
}

func (r *detailedRepository) ObserveRefunds(_ context.Context, _ string, v payments.VerifiedObservation, details []payments.RefundDetails) error {
	r.completeCalls++
	r.observations = append(r.observations, v)
	r.details = details
	return nil
}

type detailedProvider struct {
	*serviceProvider
	payments.RefundProvider
	pages   []payments.RefundDetailPage
	queries []int
}

func (p *detailedProvider) ListRefunds(_ context.Context, _ string, query payments.PageQuery) (payments.RefundDetailPage, error) {
	p.queries = append(p.queries, query.Skip)
	if len(p.pages) == 0 {
		return payments.RefundDetailPage{}, errors.New("fixture interrupted")
	}
	page := p.pages[0]
	p.pages = p.pages[1:]
	return page, nil
}

func TestRefundReconciliationCarriesOriginalReceiptsOnlyAfterCompleteTraversal(t *testing.T) {
	for _, scenario := range []string{"complete", "interrupted", "foreign", "duplicate", "broken terminal cursor"} {
		t.Run(scenario, func(t *testing.T) {
			raw, base, order := dispatchFixture()
			raw.order.Order.ProviderOrderID = &order.ID
			base.order = order
			base.fetchPayment = func() payments.ProviderPayment {
				return payments.ProviderPayment{ID: "pay_local", OrderID: order.ID, MerchantContext: order.MerchantContext, Total: order.Total, Status: "captured", Captured: true, AmountRefundedPaise: 100}
			}
			r := &detailedRepository{serviceRepository: raw}
			a := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_processed", PaymentID: "pay_local", Status: "processed", Total: payments.Money{AmountPaise: 100, Currency: "INR"}}, Receipt: "original-case", MerchantContext: order.MerchantContext}
			b := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_pending", PaymentID: "pay_local", Status: "pending", Total: payments.Money{AmountPaise: 200, Currency: "INR"}}, Receipt: "second-case", MerchantContext: order.MerchantContext}
			p := &detailedProvider{serviceProvider: base, pages: []payments.RefundDetailPage{{Items: []payments.RefundDetails{a}, HasMore: true, NextSkip: 1}, {Items: []payments.RefundDetails{b}, Complete: true, NextSkip: 2}}}
			switch scenario {
			case "interrupted":
				p.pages = p.pages[:1]
			case "foreign":
				p.pages[1].Items[0].MerchantContext = "acc_foreign:test"
			case "duplicate":
				p.pages[1].Items[0] = a
			case "broken terminal cursor":
				p.pages[1].NextSkip = 100
			}
			s := NewService(r, p)
			_, err := s.Verify(context.Background(), identity.Session{}, "local", Verification{OrderID: order.ID, PaymentID: "pay_local", Signature: "fixture"})
			if scenario == "complete" {
				if err != nil || r.completeCalls != 1 || len(r.details) != 2 || r.details[0].Receipt != "original-case" || r.observations[0].ProcessedRefundPaise != 100 || !r.observations[0].RefundsComplete {
					t.Fatal("complete receipt evidence missing", r.completeCalls, r.details, r.observations, err)
				}
			} else if !errors.Is(err, ErrPaymentUnavailable) || r.completeCalls != 0 || len(r.observations) != 1 || r.observations[0].RefundsComplete {
				t.Fatal("partial evidence treated complete", r.completeCalls, r.observations, err)
			}
			if len(p.queries) != 2 || p.queries[0] != 0 || p.queries[1] != 1 {
				t.Fatal("noncontiguous traversal", p.queries)
			}
			if len(r.observations) > 0 && r.observations[0].CaptureTiming.CapturedBy.After(time.Now()) {
				t.Fatal("invalid capture clock")
			}
		})
	}
}
