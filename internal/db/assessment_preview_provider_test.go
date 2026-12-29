package db_test

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type assessmentPreviewProvider struct {
	checkout.Provider
	orders map[string]*assessmentProvider
}

func (p *assessmentPreviewProvider) local(id string) *assessmentProvider {
	if p.orders[id] == nil {
		p.orders[id] = &assessmentProvider{orderID: "order_preview_" + id}
	}
	return p.orders[id]
}
func (p *assessmentPreviewProvider) CreateOrder(ctx context.Context, in payments.CreateOrderRequest) (payments.ProviderOrder, error) {
	return p.local(in.LocalOrderID).CreateOrder(ctx, in)
}
func (p *assessmentPreviewProvider) FindOrdersByReceipt(_ context.Context, in payments.ReceiptQuery) (payments.OrderPage, error) {
	page := payments.OrderPage{Complete: true}
	for _, order := range p.orders {
		if order.order.ID != "" && order.order.Receipt == in.Receipt {
			page.Items = append(page.Items, order.order)
		}
	}
	return page, nil
}
func (p *assessmentPreviewProvider) VerifyCheckout(order, payment, signature string) error {
	return (&assessmentProvider{}).VerifyCheckout(order, payment, signature)
}
func (p *assessmentPreviewProvider) FetchOrder(ctx context.Context, id string) (payments.ProviderOrder, error) {
	for _, order := range p.orders {
		if order.order.ID == id {
			return order.FetchOrder(ctx, id)
		}
	}
	return payments.ProviderOrder{}, checkout.ErrPaymentUnavailable
}
func (p *assessmentPreviewProvider) FetchPayment(ctx context.Context, id string) (payments.ProviderPayment, error) {
	for _, order := range p.orders {
		if order.payment.ID == id {
			return order.FetchPayment(ctx, id)
		}
	}
	return payments.ProviderPayment{}, checkout.ErrPaymentUnavailable
}
func (p *assessmentPreviewProvider) ListOrderPayments(ctx context.Context, id string, page payments.PageQuery) (payments.PaymentPage, error) {
	for _, order := range p.orders {
		if order.order.ID == id {
			if order.payment.ID == "" {
				return payments.PaymentPage{Complete: true}, nil
			}
			return order.ListOrderPayments(ctx, id, page)
		}
	}
	return payments.PaymentPage{}, checkout.ErrPaymentUnavailable
}
func (p *assessmentPreviewProvider) ListPaymentRefunds(ctx context.Context, id string, page payments.PageQuery) (payments.RefundPage, error) {
	for _, order := range p.orders {
		if order.payment.ID == id {
			return order.ListPaymentRefunds(ctx, id, page)
		}
	}
	return payments.RefundPage{}, checkout.ErrPaymentUnavailable
}
