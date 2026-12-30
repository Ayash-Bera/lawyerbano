package payments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
)

func (p *Cashfree) VerifyCashfreeWebhook(raw []byte, signature, timestamp string) (VerifiedWebhook, error) {
	if !p.config.Enabled {
		return VerifiedWebhook{}, ErrProviderDisabled
	}
	if len(raw) == 0 || int64(len(raw)) > p.config.MaxResponseBytes || !cashfreeTimestamp(timestamp) || len(signature) != 44 {
		return VerifiedWebhook{}, ErrInvalidSignature
	}
	provided, err := base64.StdEncoding.Strict().DecodeString(signature)
	if err != nil || len(provided) != sha256.Size {
		return VerifiedWebhook{}, ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(p.config.ClientSecret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write(raw)
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return VerifiedWebhook{}, ErrInvalidSignature
	}
	obj, err := cashfreeObject(raw)
	if err != nil {
		return VerifiedWebhook{}, err
	}
	v := VerifiedWebhook{AccountID: p.config.MerchantAccountID, Binding: p.binding(), BodySHA256: sha256.Sum256(raw)}
	v.CreatedAt, err = cashfreeTime(obj, "event_time")
	if err != nil {
		return VerifiedWebhook{}, err
	}
	data, ok := obj["data"].(map[string]any)
	if !ok {
		return VerifiedWebhook{}, ErrInvalidProviderResponse
	}
	switch str(obj, "type") {
	case "PAYMENT_SUCCESS_WEBHOOK", "PAYMENT_FAILED_WEBHOOK", "PAYMENT_USER_DROPPED_WEBHOOK":
		order, ok := data["order"].(map[string]any)
		payment, okPayment := data["payment"].(map[string]any)
		if !ok || !okPayment || !cashfreeOrderID.MatchString(str(order, "order_id")) {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
		v.OrderID = str(order, "order_id")
		pay, e := p.decodePayment(payment, v.OrderID, true)
		if e != nil {
			return VerifiedWebhook{}, e
		}
		total, e := cashfreeMoney(order, "order_amount", "order_currency")
		if e != nil || total != pay.Total {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
		switch str(obj, "type") {
		case "PAYMENT_SUCCESS_WEBHOOK":
			if str(payment, "payment_status") != "SUCCESS" {
				return VerifiedWebhook{}, ErrInvalidProviderResponse
			}
			v.Type = "payment.captured"
		case "PAYMENT_FAILED_WEBHOOK":
			if str(payment, "payment_status") != "FAILED" {
				return VerifiedWebhook{}, ErrInvalidProviderResponse
			}
			v.Type = "payment.failed"
		case "PAYMENT_USER_DROPPED_WEBHOOK":
			if str(payment, "payment_status") != "USER_DROPPED" {
				return VerifiedWebhook{}, ErrInvalidProviderResponse
			}
			v.Type = "payment.failed"
		}
		v.Payment = &pay
	case "REFUND_STATUS_WEBHOOK":
		refund, ok := data["refund"].(map[string]any)
		if !ok {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
		v.OrderID = str(refund, "order_id")
		r, e := p.decodeRefund(refund, v.OrderID)
		if e != nil {
			return VerifiedWebhook{}, e
		}
		v.Refund = &r.Refund
		switch r.Refund.Status {
		case "processed":
			v.Type = "refund.processed"
		case "failed":
			v.Type = "refund.failed"
		case "pending":
			v.Type = "refund.created"
		}
	default:
		return VerifiedWebhook{}, ErrUnsupportedWebhook
	}
	id := ""
	if v.Payment != nil {
		id = v.Payment.ID
	} else {
		id = v.Refund.ID
	}
	semantic := sha256.Sum256([]byte(v.Type + "\x00" + id))
	v.EventID = "cf_" + hex.EncodeToString(semantic[:])
	return v, nil
}
