package payments

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var cashfreePhone = regexp.MustCompile(`^[1-9][0-9]{9,14}$`)
var cashfreeCustomerID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,50}$`)

var _ Provider = (*Cashfree)(nil)

func (p *Cashfree) binding() *GatewayBinding {
	return &GatewayBinding{Provider: "cashfree", APIVersion: p.config.APIVersion, Environment: p.config.Environment, MerchantContext: p.merchant}
}

func (p *Cashfree) CreateOrder(ctx context.Context, r CreateOrderRequest) (ProviderOrder, error) {
	if !p.config.Enabled {
		return ProviderOrder{}, unsent(ErrProviderDisabled)
	}
	if !validMoney(r.Total) || r.Total.AmountPaise < 100 || !cashfreeOrderID.MatchString(r.Receipt) || !canonicalRefundUUID(r.LocalOrderID) || r.Receipt != "a_"+strings.ReplaceAll(r.LocalOrderID, "-", "") || r.IdempotencyKey != r.LocalOrderID || !canonicalRefundUUID(r.IdempotencyKey) || r.QuoteID == "" || len(r.QuoteID) > 100 || r.Customer == nil || !cashfreeCustomerID.MatchString(r.Customer.ID) || !cashfreePhone.MatchString(r.Customer.Phone) || len(r.Customer.Name) > 200 || len(r.Customer.Email) > 320 || strings.ContainsAny(r.Customer.Name+r.Customer.Email, "\r\n\x00") || r.ExpiresAt.IsZero() {
		return ProviderOrder{}, unsent(ErrInvalidProviderRequest)
	}
	customer := map[string]any{"customer_id": r.Customer.ID, "customer_phone": r.Customer.Phone}
	if r.Customer.Name != "" {
		customer["customer_name"] = r.Customer.Name
	}
	if r.Customer.Email != "" {
		customer["customer_email"] = r.Customer.Email
	}
	body := map[string]any{
		"order_id": r.Receipt, "order_amount": cashfreeRupees(r.Total.AmountPaise), "order_currency": r.Total.Currency,
		"customer_details": customer, "order_expiry_time": r.ExpiresAt.UTC().Format(time.RFC3339),
		"order_meta": map[string]string{"return_url": strings.ReplaceAll(p.config.ReturnURL, "{local_order_id}", r.LocalOrderID)},
		"order_tags": map[string]string{"local_order_id": r.LocalOrderID, "quote_id": r.QuoteID},
	}
	raw, status, err := p.call(ctx, http.MethodPost, "/orders", r.IdempotencyKey, body)
	if err != nil {
		return ProviderOrder{}, err
	}
	o, err := p.decodeOrder(raw)
	if err != nil || o.ID != r.Receipt || o.Total != r.Total {
		return ProviderOrder{}, responseError(status, true, ErrInvalidProviderResponse)
	}
	identity := o.CheckoutIdentity
	if identity == nil || identity.LocalOrderID != r.LocalOrderID || identity.QuoteID != r.QuoteID || identity.CustomerID != r.Customer.ID || identity.CustomerPhone != r.Customer.Phone || !identity.ExpiresAt.Equal(r.ExpiresAt.Truncate(time.Second)) {
		return ProviderOrder{}, responseError(status, true, ErrInvalidProviderResponse)
	}
	return o, nil
}

func (p *Cashfree) decodeOrder(raw []byte) (ProviderOrder, error) {
	obj, err := cashfreeObject(raw)
	if err != nil {
		return ProviderOrder{}, err
	}
	o := ProviderOrder{ID: str(obj, "order_id"), MerchantContext: p.merchant, Binding: p.binding(), PaymentSessionID: str(obj, "payment_session_id")}
	o.Receipt = o.ID
	if str(obj, "entity") != "order" || !cashfreeOrderID.MatchString(o.ID) || cashfreeID(obj["cf_order_id"]) == "" || len(o.PaymentSessionID) > 4096 || strings.ContainsAny(o.PaymentSessionID, "\r\n\x00") {
		return ProviderOrder{}, ErrInvalidProviderResponse
	}
	tags, ok := obj["order_tags"].(map[string]any)
	if !ok || !canonicalRefundUUID(str(tags, "local_order_id")) || o.ID != "a_"+strings.ReplaceAll(str(tags, "local_order_id"), "-", "") || str(tags, "quote_id") == "" || len(str(tags, "quote_id")) > 100 {
		return ProviderOrder{}, ErrInvalidProviderResponse
	}
	customer, ok := obj["customer_details"].(map[string]any)
	if !ok || !cashfreeCustomerID.MatchString(str(customer, "customer_id")) || !cashfreePhone.MatchString(str(customer, "customer_phone")) {
		return ProviderOrder{}, ErrInvalidProviderResponse
	}
	expires, err := cashfreeTime(obj, "order_expiry_time")
	if err != nil {
		return ProviderOrder{}, err
	}
	o.CheckoutIdentity = &CheckoutIdentity{
		LocalOrderID: str(tags, "local_order_id"), QuoteID: str(tags, "quote_id"),
		CustomerID: str(customer, "customer_id"), CustomerPhone: str(customer, "customer_phone"), ExpiresAt: expires,
	}
	o.Total, err = cashfreeMoney(obj, "order_amount", "order_currency")
	if err != nil {
		return ProviderOrder{}, err
	}
	o.CreatedAt, err = cashfreeTime(obj, "created_at")
	if err != nil {
		return ProviderOrder{}, err
	}
	switch str(obj, "order_status") {
	case "ACTIVE":
		o.Status = "created"
		o.AmountDuePaise = o.Total.AmountPaise
		if o.PaymentSessionID == "" {
			return ProviderOrder{}, ErrInvalidProviderResponse
		}
	case "PAID":
		o.Status = "paid"
		o.AmountPaidPaise = o.Total.AmountPaise
	case "EXPIRED":
		o.Status = "expired"
		o.AmountDuePaise = o.Total.AmountPaise
	case "TERMINATED":
		o.Status = "terminated"
		o.AmountDuePaise = o.Total.AmountPaise
	case "TERMINATION_REQUESTED":
		o.Status = "termination_requested"
		o.AmountDuePaise = o.Total.AmountPaise
	default:
		return ProviderOrder{}, ErrInvalidProviderResponse
	}
	return o, nil
}

func (p *Cashfree) FetchOrder(ctx context.Context, id string) (ProviderOrder, error) {
	if !cashfreeOrderID.MatchString(id) {
		return ProviderOrder{}, unsent(ErrInvalidProviderRequest)
	}
	raw, status, err := p.call(ctx, http.MethodGet, "/orders/"+id, "", nil)
	if err != nil {
		return ProviderOrder{}, err
	}
	o, err := p.decodeOrder(raw)
	if err != nil || o.ID != id {
		return ProviderOrder{}, responseError(status, false, ErrInvalidProviderResponse)
	}
	return o, nil
}

func (p *Cashfree) FindOrdersByReceipt(ctx context.Context, q ReceiptQuery) (OrderPage, error) {
	if !validPage(q.Page) || q.Page.Skip != 0 || !cashfreeOrderID.MatchString(q.Receipt) {
		return OrderPage{}, unsent(ErrInvalidProviderRequest)
	}
	o, err := p.FetchOrder(ctx, q.Receipt)
	if err != nil {
		if cashfreeNotFound(err) {
			return OrderPage{Items: []ProviderOrder{}, Complete: true}, nil
		}
		return OrderPage{}, err
	}
	return OrderPage{Items: []ProviderOrder{o}, Complete: true}, nil
}

func (p *Cashfree) decodePayment(obj map[string]any, orderID string, webhook bool) (ProviderPayment, error) {
	v := ProviderPayment{ID: cashfreeID(obj["cf_payment_id"]), OrderID: orderID, MerchantContext: p.merchant, Binding: p.binding()}
	if v.ID == "" || !cashfreeOrderID.MatchString(orderID) || (!webhook && (str(obj, "entity") != "payment" || str(obj, "order_id") != orderID)) {
		return ProviderPayment{}, ErrInvalidProviderResponse
	}
	if webhook {
		if id, exists := obj["order_id"]; exists && id != orderID {
			return ProviderPayment{}, ErrInvalidProviderResponse
		}
	}
	var err error
	v.Total, err = cashfreeMoney(obj, "payment_amount", "payment_currency")
	if err != nil {
		return ProviderPayment{}, err
	}
	v.CreatedAt, err = cashfreeTime(obj, "payment_time")
	if err != nil {
		return ProviderPayment{}, err
	}
	if !webhook {
		orderTotal, e := cashfreeMoney(obj, "order_amount", "order_currency")
		if e != nil || orderTotal != v.Total {
			return ProviderPayment{}, ErrInvalidProviderResponse
		}
	}
	if surcharge, exists := obj["payment_surcharge"]; exists && surcharge != nil {
		m, ok := surcharge.(map[string]any)
		if !ok {
			return ProviderPayment{}, ErrInvalidProviderResponse
		}
		for _, key := range []string{"payment_surcharge_service_charge", "payment_surcharge_service_tax"} {
			n, e := cashfreePaise(m[key])
			if e != nil || n != 0 {
				return ProviderPayment{}, ErrInvalidProviderResponse
			}
		}
	}
	switch str(obj, "payment_status") {
	case "SUCCESS":
		if authorization, exists := obj["authorization"]; exists && authorization != nil {
			return ProviderPayment{}, ErrInvalidProviderResponse
		}
		if webhook {
			if captured, exists := obj["is_captured"]; exists && captured != true {
				return ProviderPayment{}, ErrInvalidProviderResponse
			}
		}
		if !webhook {
			captured, ok := obj["is_captured"].(bool)
			if !ok || !captured {
				return ProviderPayment{}, ErrInvalidProviderResponse
			}
		}
		v.Status = "captured"
		v.Captured = true
		if !webhook && obj["payment_completion_time"] != nil && obj["payment_completion_time"] != "" {
			completed, e := cashfreeTime(obj, "payment_completion_time")
			if e != nil || completed.Before(v.CreatedAt) {
				return ProviderPayment{}, ErrInvalidProviderResponse
			}
			v.CapturedAt = &completed
		}
	case "FAILED", "VOID", "CANCELLED":
		v.Status = "failed"
	case "USER_DROPPED":
		v.Status = "failed"
	case "PENDING", "NOT_ATTEMPTED":
		v.Status = "created"
	default:
		return ProviderPayment{}, ErrInvalidProviderResponse
	}
	return v, nil
}

func (p *Cashfree) ListOrderPayments(ctx context.Context, orderID string, page PageQuery) (PaymentPage, error) {
	return p.listOrderPayments(ctx, orderID, page, true)
}

// Refund totals require a separate complete refund read before reconciliation.
func (p *Cashfree) ListOrderPaymentStates(ctx context.Context, orderID string, page PageQuery) (PaymentPage, error) {
	return p.listOrderPayments(ctx, orderID, page, false)
}

func (p *Cashfree) listOrderPayments(ctx context.Context, orderID string, page PageQuery, withRefunds bool) (PaymentPage, error) {
	if !cashfreeOrderID.MatchString(orderID) || !validPage(page) || page.Skip != 0 {
		return PaymentPage{}, unsent(ErrInvalidProviderRequest)
	}
	raw, status, err := p.call(ctx, http.MethodGet, "/orders/"+orderID+"/payments", "", nil)
	if err != nil {
		return PaymentPage{}, err
	}
	objects, err := cashfreeArray(raw)
	if err != nil {
		return PaymentPage{}, responseError(status, false, err)
	}
	items := make([]ProviderPayment, 0, len(objects))
	seen := map[string]bool{}
	for _, obj := range objects {
		v, e := p.decodePayment(obj, orderID, false)
		if e != nil || seen[v.ID] {
			return PaymentPage{}, responseError(status, false, ErrInvalidProviderResponse)
		}
		seen[v.ID] = true
		items = append(items, v)
	}
	if !withRefunds {
		return PaymentPage{Items: items, Complete: true}, nil
	}
	refunds, err := p.refunds(ctx, orderID)
	if err != nil {
		return PaymentPage{}, err
	}
	for _, r := range refunds {
		if !seen[r.Refund.PaymentID] {
			return PaymentPage{}, responseError(status, false, ErrInvalidProviderResponse)
		}
	}
	for i := range items {
		if err := cashfreeApplyRefunds(&items[i], refunds); err != nil {
			return PaymentPage{}, responseError(status, false, err)
		}
	}
	return PaymentPage{Items: items, Complete: true}, nil
}

func (p *Cashfree) FetchOrderPayment(ctx context.Context, orderID, paymentID string) (ProviderPayment, error) {
	if !cashfreeOrderID.MatchString(orderID) || !cashfreeNumericID.MatchString(paymentID) {
		return ProviderPayment{}, unsent(ErrInvalidProviderRequest)
	}
	raw, status, err := p.call(ctx, http.MethodGet, "/orders/"+orderID+"/payments/"+paymentID, "", nil)
	if err != nil {
		return ProviderPayment{}, err
	}
	obj, err := cashfreeObject(raw)
	if err != nil {
		return ProviderPayment{}, responseError(status, false, err)
	}
	v, err := p.decodePayment(obj, orderID, false)
	if err != nil || v.ID != paymentID {
		return ProviderPayment{}, responseError(status, false, ErrInvalidProviderResponse)
	}
	refunds, err := p.refunds(ctx, orderID)
	if err != nil {
		return ProviderPayment{}, err
	}
	if err = cashfreeApplyRefunds(&v, refunds); err != nil {
		return ProviderPayment{}, responseError(status, false, err)
	}
	return v, nil
}

func cashfreeApplyRefunds(payment *ProviderPayment, refunds []RefundDetails) error {
	for _, r := range refunds {
		if r.Refund.PaymentID != payment.ID {
			continue
		}
		if r.Refund.Total.Currency != payment.Total.Currency || r.Refund.Total.AmountPaise > payment.Total.AmountPaise {
			return ErrInvalidProviderResponse
		}
		if r.Refund.Status == "processed" {
			if !payment.Captured || r.Refund.Total.AmountPaise > payment.Total.AmountPaise-payment.AmountRefundedPaise {
				return ErrInvalidProviderResponse
			}
			payment.AmountRefundedPaise += r.Refund.Total.AmountPaise
		}
	}
	if payment.AmountRefundedPaise == payment.Total.AmountPaise {
		payment.RefundStatus = "full"
		payment.Status = "refunded"
	} else if payment.AmountRefundedPaise > 0 {
		payment.RefundStatus = "partial"
	}
	return nil
}
