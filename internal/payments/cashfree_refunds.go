package payments

import (
	"context"
	"net/http"
)

type CashfreeOrderRefunds struct {
	provider *Cashfree
	orderID  string
}

var _ RefundProvider = (*CashfreeOrderRefunds)(nil)

func (p *Cashfree) RefundsForOrder(orderID string) *CashfreeOrderRefunds {
	return &CashfreeOrderRefunds{provider: p, orderID: orderID}
}

func (p *Cashfree) decodeRefund(obj map[string]any, orderID string) (RefundDetails, error) {
	r := RefundDetails{Receipt: str(obj, "refund_id"), MerchantContext: p.merchant}
	r.Refund = ProviderRefund{ID: cashfreeID(obj["cf_refund_id"]), PaymentID: cashfreeID(obj["cf_payment_id"]), Binding: p.binding()}
	if (str(obj, "entity") != "refund" && str(obj, "entity") != "Refund") || !cashfreeOrderID.MatchString(orderID) || str(obj, "order_id") != orderID || r.Refund.ID == "" || r.Refund.PaymentID == "" || len(r.Receipt) < 3 || len(r.Receipt) > 40 || !receiptPattern.MatchString(r.Receipt) {
		return RefundDetails{}, ErrInvalidProviderResponse
	}
	var err error
	r.Refund.Total, err = cashfreeMoney(obj, "refund_amount", "refund_currency")
	if err != nil {
		return RefundDetails{}, err
	}
	r.Refund.CreatedAt, err = cashfreeTime(obj, "created_at")
	if err != nil {
		return RefundDetails{}, err
	}
	switch str(obj, "refund_status") {
	case "SUCCESS":
		r.Refund.Status = "processed"
	case "PENDING", "PENDING_APPROVAL", "ONHOLD":
		r.Refund.Status = "pending"
	case "CANCELLED", "REJECTED":
		r.Refund.Status = "failed"
	default:
		return RefundDetails{}, ErrInvalidProviderResponse
	}
	return r, nil
}

func (p *Cashfree) refunds(ctx context.Context, orderID string) ([]RefundDetails, error) {
	if !cashfreeOrderID.MatchString(orderID) {
		return nil, unsent(ErrInvalidProviderRequest)
	}
	raw, status, err := p.call(ctx, http.MethodGet, "/orders/"+orderID+"/refunds", "", nil)
	if err != nil {
		return nil, err
	}
	objects, err := cashfreeArray(raw)
	if err != nil {
		return nil, responseError(status, false, err)
	}
	items := make([]RefundDetails, 0, len(objects))
	seen := map[string]bool{}
	receipts := map[string]bool{}
	for _, obj := range objects {
		r, e := p.decodeRefund(obj, orderID)
		if e != nil || seen[r.Refund.ID] || receipts[r.Receipt] {
			return nil, responseError(status, false, ErrInvalidProviderResponse)
		}
		seen[r.Refund.ID] = true
		receipts[r.Receipt] = true
		items = append(items, r)
	}
	return items, nil
}

func (p *Cashfree) ListOrderPaymentRefunds(ctx context.Context, orderID, paymentID string, page PageQuery) (RefundPage, error) {
	if !validPage(page) || page.Skip != 0 || !cashfreeNumericID.MatchString(paymentID) {
		return RefundPage{}, unsent(ErrInvalidProviderRequest)
	}
	items, err := p.refunds(ctx, orderID)
	if err != nil {
		return RefundPage{}, err
	}
	result := RefundPage{Items: []ProviderRefund{}, Complete: true}
	for _, r := range items {
		if r.Refund.PaymentID == paymentID {
			result.Items = append(result.Items, r.Refund)
		}
	}
	return result, nil
}

func (s *CashfreeOrderRefunds) ListRefunds(ctx context.Context, paymentID string, page PageQuery) (RefundDetailPage, error) {
	if !validPage(page) || page.Skip != 0 || !cashfreeNumericID.MatchString(paymentID) {
		return RefundDetailPage{}, unsent(ErrInvalidProviderRequest)
	}
	items, err := s.provider.refunds(ctx, s.orderID)
	if err != nil {
		return RefundDetailPage{}, err
	}
	result := RefundDetailPage{Items: []RefundDetails{}, Complete: true}
	for _, r := range items {
		if r.Refund.PaymentID == paymentID {
			result.Items = append(result.Items, r)
		}
	}
	return result, nil
}

func (s *CashfreeOrderRefunds) FetchRefund(ctx context.Context, paymentID, refundID string) (RefundDetails, error) {
	if !cashfreeNumericID.MatchString(paymentID) || !cashfreeNumericID.MatchString(refundID) {
		return RefundDetails{}, unsent(ErrInvalidProviderRequest)
	}
	// The shared contract stores cf_refund_id; Cashfree's single-read path uses refund_id instead.
	items, err := s.provider.refunds(ctx, s.orderID)
	if err != nil {
		return RefundDetails{}, err
	}
	for _, r := range items {
		if r.Refund.ID == refundID {
			if r.Refund.PaymentID != paymentID {
				return RefundDetails{}, responseError(200, false, ErrInvalidProviderResponse)
			}
			return r, nil
		}
	}
	return RefundDetails{}, &ProviderError{Kind: Rejected, HTTPStatus: 404, Code: "refund_not_found", Cause: ErrInvalidProviderResponse}
}

func (s *CashfreeOrderRefunds) CreateRefund(ctx context.Context, r RefundRequest) (RefundDetails, error) {
	if !cashfreeOrderID.MatchString(s.orderID) || !cashfreeNumericID.MatchString(r.PaymentID) || !canonicalRefundUUID(r.IdempotencyKey) || r.Receipt != r.IdempotencyKey || !validRefundAmount(r.Total) {
		return RefundDetails{}, unsent(ErrInvalidProviderRequest)
	}
	order, err := s.provider.FetchOrder(ctx, s.orderID)
	if err != nil {
		return RefundDetails{}, err
	}
	payments, err := s.provider.ListOrderPayments(ctx, s.orderID, PageQuery{Count: 100})
	if err != nil {
		return RefundDetails{}, err
	}
	var captured *ProviderPayment
	for i := range payments.Items {
		v := &payments.Items[i]
		if v.Captured {
			if captured != nil {
				return RefundDetails{}, unsent(ErrInvalidProviderResponse)
			}
			captured = v
		}
	}
	if order.Status != "paid" || captured == nil || captured.ID != r.PaymentID || captured.Total != order.Total || r.Total.Currency != captured.Total.Currency || r.Total.AmountPaise > captured.Total.AmountPaise {
		return RefundDetails{}, unsent(ErrInvalidProviderRequest)
	}
	prior, err := s.provider.refunds(ctx, s.orderID)
	if err != nil {
		return RefundDetails{}, err
	}
	var committed int64
	for _, v := range prior {
		if v.Receipt == r.Receipt {
			if v.Refund.PaymentID != r.PaymentID || v.Refund.Total != r.Total {
				return RefundDetails{}, unsent(ErrInvalidProviderResponse)
			}
			return v, nil
		}
		if v.Refund.PaymentID == r.PaymentID && v.Refund.Status != "failed" {
			if v.Refund.Total.AmountPaise > captured.Total.AmountPaise-committed {
				return RefundDetails{}, unsent(ErrInvalidProviderResponse)
			}
			committed += v.Refund.Total.AmountPaise
		}
	}
	if r.Total.AmountPaise > captured.Total.AmountPaise-committed {
		return RefundDetails{}, unsent(ErrInvalidProviderRequest)
	}
	body := map[string]any{"refund_id": r.Receipt, "refund_amount": cashfreeRupees(r.Total.AmountPaise), "refund_speed": "STANDARD"}
	raw, status, err := s.provider.call(ctx, http.MethodPost, "/orders/"+s.orderID+"/refunds", r.IdempotencyKey, body)
	if err != nil {
		return RefundDetails{}, err
	}
	value, err := cashfreeJSON(raw)
	if err != nil {
		return RefundDetails{}, responseError(status, true, err)
	}
	if a, ok := value.([]any); ok && len(a) == 1 {
		value = a[0]
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return RefundDetails{}, responseError(status, true, ErrInvalidProviderResponse)
	}
	result, err := s.provider.decodeRefund(obj, s.orderID)
	if err != nil || result.Receipt != r.Receipt || result.Refund.PaymentID != r.PaymentID || result.Refund.Total != r.Total {
		return RefundDetails{}, responseError(status, true, ErrInvalidProviderResponse)
	}
	return result, nil
}
