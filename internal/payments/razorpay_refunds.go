package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	razorpay "github.com/razorpay/razorpay-go"
)

var _ RefundProvider = (*Razorpay)(nil)

// RefundPayload returns the exact SDK body to persist before any dispatch.
func RefundPayload(r RefundRequest) ([]byte, error) {
	if !validID(r.PaymentID, "pay_") || !canonicalRefundUUID(r.IdempotencyKey) || !canonicalRefundUUID(r.Receipt) || !validRefundAmount(r.Total) || int64(int(r.Total.AmountPaise)) != r.Total.AmountPaise {
		return nil, ErrInvalidProviderRequest
	}
	return json.Marshal(refundBody(r))
}

func canonicalRefundUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func refundBody(r RefundRequest) map[string]interface{} {
	return map[string]interface{}{"amount": r.Total.AmountPaise, "receipt": r.Receipt, "speed": "normal"}
}

// Rejected describes this request only; it cannot disprove an earlier dispatch.
func (p *Razorpay) CreateRefund(ctx context.Context, r RefundRequest) (RefundDetails, error) {
	if _, err := RefundPayload(r); err != nil {
		return RefundDetails{}, unsent(err)
	}
	obj, status, err := p.call(ctx, true, func(c *razorpay.Client) (map[string]interface{}, error) {
		return c.Payment.Refund(r.PaymentID, int(r.Total.AmountPaise), refundBody(r), map[string]string{"X-Refund-Idempotency": r.IdempotencyKey})
	})
	if err != nil {
		var providerErr *ProviderError
		if status == http.StatusConflict && errors.As(err, &providerErr) {
			copy := *providerErr
			copy.Kind = OutcomeUnknown
			return RefundDetails{}, &copy
		}
		return RefundDetails{}, err
	}
	result, err := decodeRefundDetails(obj, p.merchant)
	if err != nil || result.Refund.PaymentID != r.PaymentID || result.Refund.Total != r.Total || result.Receipt != r.Receipt || str(obj, "speed_requested") != "normal" {
		return RefundDetails{}, responseError(status, true, ErrInvalidProviderResponse)
	}
	return result, nil
}

func (p *Razorpay) FetchRefund(ctx context.Context, paymentID, refundID string) (RefundDetails, error) {
	if !validID(paymentID, "pay_") || !validID(refundID, "rfnd_") {
		return RefundDetails{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) {
		return c.Payment.FetchRefund(paymentID, refundID, nil, nil)
	})
	if err != nil {
		return RefundDetails{}, err
	}
	result, err := decodeRefundDetails(obj, p.merchant)
	if err != nil || result.Refund.PaymentID != paymentID || result.Refund.ID != refundID {
		return RefundDetails{}, responseError(status, false, ErrInvalidProviderResponse)
	}
	return result, nil
}

func (p *Razorpay) ListRefunds(ctx context.Context, paymentID string, page PageQuery) (RefundDetailPage, error) {
	if !validID(paymentID, "pay_") || !validPage(page) {
		return RefundDetailPage{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) {
		return c.Payment.FetchMultipleRefund(paymentID, pageParams(page), nil)
	})
	if err != nil {
		return RefundDetailPage{}, err
	}
	items, complete, err := decodePage(obj, page)
	if err != nil {
		return RefundDetailPage{}, responseError(status, false, err)
	}
	result := RefundDetailPage{Complete: complete, HasMore: !complete, NextSkip: page.Skip + len(items), Items: make([]RefundDetails, 0, len(items))}
	for _, item := range items {
		refund, err := decodeRefundDetails(item, p.merchant)
		if err != nil || refund.Refund.PaymentID != paymentID {
			return RefundDetailPage{}, responseError(status, false, ErrInvalidProviderResponse)
		}
		result.Items = append(result.Items, refund)
	}
	return result, nil
}

func decodeRefundDetails(obj map[string]interface{}, merchant string) (RefundDetails, error) {
	refund, err := decodeRefund(obj)
	if err != nil {
		return RefundDetails{}, err
	}
	receipt := ""
	if raw := obj["receipt"]; raw != nil {
		var ok bool
		receipt, ok = raw.(string)
		if !ok {
			return RefundDetails{}, ErrInvalidProviderResponse
		}
	}
	return RefundDetails{Refund: refund, Receipt: receipt, MerchantContext: merchant}, nil
}
