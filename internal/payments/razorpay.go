package payments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	razorpay "github.com/razorpay/razorpay-go"
	"github.com/razorpay/razorpay-go/utils"
)

type RazorpayConfig struct {
	Enabled                                   bool
	KeyID, KeySecret, MerchantAccountID, Mode string
	WebhookSecrets                            []string
	Timeout                                   time.Duration
	MaxResponseBytes                          int64
}
type Razorpay struct {
	config    RazorpayConfig
	transport http.RoundTripper
	merchant  string
}

var _ Provider = (*Razorpay)(nil)
var identifier = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
var receiptPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func NewRazorpay(config RazorpayConfig, transport http.RoundTripper) (*Razorpay, error) {
	if !config.Enabled {
		return &Razorpay{}, nil
	}
	if config.Timeout == 0 {
		config.Timeout = 10 * time.Second
	}
	if config.MaxResponseBytes == 0 {
		config.MaxResponseBytes = 1 << 20
	}
	if (config.Mode != "test" && config.Mode != "live") || !strings.HasPrefix(config.KeyID, "rzp_"+config.Mode+"_") || !identifier.MatchString(config.KeyID) || strings.TrimSpace(config.KeySecret) == "" || !validID(config.MerchantAccountID, "acc_") || config.Timeout <= 0 || config.Timeout > time.Minute || config.MaxResponseBytes < 1024 || config.MaxResponseBytes > 4<<20 || len(config.WebhookSecrets) == 0 || len(config.WebhookSecrets) > 3 {
		return nil, ErrInvalidProviderConfig
	}
	for _, secret := range config.WebhookSecrets {
		if strings.TrimSpace(secret) == "" {
			return nil, ErrInvalidProviderConfig
		}
	}
	config.WebhookSecrets = append([]string(nil), config.WebhookSecrets...)
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Razorpay{config: config, transport: transport, merchant: config.MerchantAccountID + ":" + config.Mode}, nil
}
func validID(id, prefix string) bool {
	return len(id) > len(prefix) && len(id) <= 100 && strings.HasPrefix(id, prefix) && identifier.MatchString(id)
}
func unsent(err error) error { return &ProviderError{Kind: Unsent, Cause: err} }
func responseError(status int, mutation bool, cause error) error {
	kind := Rejected
	if mutation {
		kind = OutcomeUnknown
	}
	return &ProviderError{Kind: kind, HTTPStatus: status, Cause: cause}
}

type boundedTransport struct {
	ctx    context.Context
	base   http.RoundTripper
	limit  int64
	status int
	sent   bool
	body   []byte
	err    error
}

func (t *boundedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := t.ctx.Err(); err != nil {
		t.err = err
		return nil, err
	}
	t.sent = true
	response, err := t.base.RoundTrip(r.Clone(t.ctx))
	if err != nil {
		t.err = err
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return nil, err
	}
	t.status = response.StatusCode
	if response.Body == nil {
		t.err = ErrInvalidProviderResponse
		return nil, t.err
	}
	t.body, err = io.ReadAll(io.LimitReader(response.Body, t.limit+1))
	closeErr := response.Body.Close()
	if err == nil {
		err = closeErr
	}
	if int64(len(t.body)) > t.limit {
		err = ErrInvalidProviderResponse
	}
	if err != nil {
		t.err = err
		return nil, err
	}
	// The SDK decodes money through float64 and leaves error bodies open. Retain exact bytes.
	response.Body = io.NopCloser(bytes.NewReader(t.body))
	return response, nil
}
func (p *Razorpay) call(ctx context.Context, mutation bool, operation func(*razorpay.Client) (map[string]interface{}, error)) (map[string]interface{}, int, error) {
	if !p.config.Enabled {
		return nil, 0, unsent(ErrProviderDisabled)
	}
	if ctx == nil {
		return nil, 0, unsent(ErrInvalidProviderRequest)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, unsent(err)
	}
	ctx, cancel := context.WithTimeout(ctx, p.config.Timeout)
	defer cancel()
	transport := &boundedTransport{ctx: ctx, base: p.transport, limit: p.config.MaxResponseBytes}
	client := razorpay.NewClient(p.config.KeyID, p.config.KeySecret)
	client.HTTPClient = &http.Client{Transport: transport, Timeout: p.config.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	_, sdkErr := operation(client)
	if transport.err != nil || sdkErr != nil || transport.status < 200 || transport.status >= 300 {
		cause := transport.err
		if cause == nil {
			cause = ErrInvalidProviderResponse
		}
		if ctx.Err() != nil {
			cause = ctx.Err()
		}
		kind := OutcomeUnknown
		if !transport.sent {
			kind = Unsent
		} else if transport.status >= 400 && transport.status < 500 && transport.status != 408 && transport.status != 429 {
			kind = Rejected
		}
		err := &ProviderError{Kind: kind, HTTPStatus: transport.status, Cause: cause, RetryableRead: !mutation && transport.sent && (transport.status == 0 || transport.status == 408 || transport.status == 429 || transport.status >= 500)}
		if obj, e := decodeObject(transport.body); e == nil {
			if detail, ok := obj["error"].(map[string]interface{}); ok {
				code, _ := detail["code"].(string)
				if len(code) <= 80 && identifier.MatchString(code) {
					err.Code = code
				}
			}
		}
		return nil, transport.status, err
	}
	obj, err := decodeObject(transport.body)
	if err != nil {
		return nil, transport.status, responseError(transport.status, mutation, err)
	}
	return obj, transport.status, nil
}

func (p *Razorpay) CreateOrder(ctx context.Context, r CreateOrderRequest) (ProviderOrder, error) {
	if !validMoney(r.Total) || r.Total.AmountPaise < 100 || !receiptPattern.MatchString(r.Receipt) || strings.TrimSpace(r.LocalOrderID) == "" || strings.TrimSpace(r.QuoteID) == "" || len(r.LocalOrderID) > 100 || len(r.QuoteID) > 100 {
		return ProviderOrder{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, true, func(c *razorpay.Client) (map[string]interface{}, error) {
		return c.Order.Create(map[string]interface{}{"amount": r.Total.AmountPaise, "currency": r.Total.Currency, "receipt": r.Receipt, "partial_payment": false, "notes": map[string]string{"local_order_id": r.LocalOrderID, "quote_id": r.QuoteID}}, nil)
	})
	if err != nil {
		return ProviderOrder{}, err
	}
	order, err := decodeOrder(obj, p.merchant)
	if err != nil || order.Receipt != r.Receipt || order.Total != r.Total || order.PartialPayment {
		return ProviderOrder{}, responseError(status, true, ErrInvalidProviderResponse)
	}
	return order, nil
}
func (p *Razorpay) FetchOrder(ctx context.Context, id string) (ProviderOrder, error) {
	if !validID(id, "order_") {
		return ProviderOrder{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Order.Fetch(id, nil, nil) })
	if err != nil {
		return ProviderOrder{}, err
	}
	order, err := decodeOrder(obj, p.merchant)
	if err != nil || order.ID != id {
		return ProviderOrder{}, responseError(status, false, ErrInvalidProviderResponse)
	}
	return order, nil
}
func (p *Razorpay) FetchPayment(ctx context.Context, id string) (ProviderPayment, error) {
	if !validID(id, "pay_") {
		return ProviderPayment{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Payment.Fetch(id, nil, nil) })
	if err != nil {
		return ProviderPayment{}, err
	}
	payment, err := decodePayment(obj, p.merchant)
	if err != nil || payment.ID != id {
		return ProviderPayment{}, responseError(status, false, ErrInvalidProviderResponse)
	}
	return payment, nil
}
func validPage(page PageQuery) bool {
	return page.Count >= 1 && page.Count <= 100 && page.Skip >= 0 && page.Skip <= 1000000-page.Count
}
func pageParams(page PageQuery) map[string]interface{} {
	return map[string]interface{}{"count": page.Count, "skip": page.Skip}
}
func (p *Razorpay) FindOrdersByReceipt(ctx context.Context, q ReceiptQuery) (OrderPage, error) {
	if !receiptPattern.MatchString(q.Receipt) || !validPage(q.Page) {
		return OrderPage{}, unsent(ErrInvalidProviderRequest)
	}
	params := pageParams(q.Page)
	params["receipt"] = q.Receipt
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Order.All(params, nil) })
	if err != nil {
		return OrderPage{}, err
	}
	items, complete, err := decodePage(obj, q.Page)
	if err != nil {
		return OrderPage{}, responseError(status, false, err)
	}
	result := OrderPage{Complete: complete, HasMore: !complete, NextSkip: q.Page.Skip + len(items), Items: make([]ProviderOrder, 0, len(items))}
	for _, item := range items {
		order, err := decodeOrder(item, p.merchant)
		if err != nil {
			return OrderPage{}, responseError(status, false, err)
		}
		result.Items = append(result.Items, order)
	}
	return result, nil
}
func (p *Razorpay) ListOrderPayments(ctx context.Context, id string, page PageQuery) (PaymentPage, error) {
	if !validID(id, "order_") || !validPage(page) {
		return PaymentPage{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) {
		return c.Order.Payments(id, pageParams(page), nil)
	})
	if err != nil {
		return PaymentPage{}, err
	}
	items, complete, err := decodePage(obj, page)
	if err != nil {
		return PaymentPage{}, responseError(status, false, err)
	}
	result := PaymentPage{Complete: complete, HasMore: !complete, NextSkip: page.Skip + len(items), Items: make([]ProviderPayment, 0, len(items))}
	for _, item := range items {
		payment, err := decodePayment(item, p.merchant)
		if err != nil || payment.OrderID != id {
			return PaymentPage{}, responseError(status, false, ErrInvalidProviderResponse)
		}
		result.Items = append(result.Items, payment)
	}
	return result, nil
}
func (p *Razorpay) ListPaymentRefunds(ctx context.Context, id string, page PageQuery) (RefundPage, error) {
	if !validID(id, "pay_") || !validPage(page) {
		return RefundPage{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) {
		return c.Payment.FetchMultipleRefund(id, pageParams(page), nil)
	})
	if err != nil {
		return RefundPage{}, err
	}
	items, complete, err := decodePage(obj, page)
	if err != nil {
		return RefundPage{}, responseError(status, false, err)
	}
	result := RefundPage{Complete: complete, HasMore: !complete, NextSkip: page.Skip + len(items), Items: make([]ProviderRefund, 0, len(items))}
	for _, item := range items {
		refund, err := decodeRefund(item)
		if err != nil || refund.PaymentID != id {
			return RefundPage{}, responseError(status, false, ErrInvalidProviderResponse)
		}
		result.Items = append(result.Items, refund)
	}
	return result, nil
}
func (p *Razorpay) VerifyCheckout(storedOrderID, paymentID, signature string) error {
	if !p.config.Enabled {
		return ErrProviderDisabled
	}
	if !validID(storedOrderID, "order_") || !validID(paymentID, "pay_") || len(signature) != 64 || !utils.VerifyPaymentSignature(map[string]interface{}{"razorpay_order_id": storedOrderID, "razorpay_payment_id": paymentID}, signature, p.config.KeySecret) {
		return ErrInvalidSignature
	}
	return nil
}
func (p *Razorpay) VerifyWebhook(raw []byte, signature string) (VerifiedWebhook, error) {
	if !p.config.Enabled {
		return VerifiedWebhook{}, ErrProviderDisabled
	}
	if len(raw) == 0 || int64(len(raw)) > p.config.MaxResponseBytes || len(signature) != 64 {
		return VerifiedWebhook{}, ErrInvalidSignature
	}
	verified := false
	for _, secret := range p.config.WebhookSecrets {
		if utils.VerifyWebhookSignature(string(raw), signature, secret) {
			verified = true
		}
	}
	if !verified {
		return VerifiedWebhook{}, ErrInvalidSignature
	}
	obj, err := decodeObject(raw)
	if err != nil {
		return VerifiedWebhook{}, err
	}
	account, _ := obj["account_id"].(string)
	event, _ := obj["event"].(string)
	created, err := integer(obj, "created_at")
	if err != nil || created <= 0 || account != p.config.MerchantAccountID {
		return VerifiedWebhook{}, ErrInvalidProviderResponse
	}
	result := VerifiedWebhook{AccountID: account, Type: event, CreatedAt: time.Unix(created, 0).UTC(), BodySHA256: sha256.Sum256(raw)}
	payload, ok := obj["payload"].(map[string]interface{})
	if !ok {
		return VerifiedWebhook{}, ErrInvalidProviderResponse
	}
	for name, wrapper := range payload {
		if name != "order" && name != "payment" && name != "refund" {
			continue
		}
		wrapped, ok := wrapper.(map[string]interface{})
		if !ok {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
		entity, ok := wrapped["entity"].(map[string]interface{})
		if !ok {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
		switch name {
		case "order":
			v, e := decodeOrder(entity, p.merchant)
			err = e
			result.Order = &v
		case "payment":
			v, e := decodePayment(entity, p.merchant)
			err = e
			result.Payment = &v
		case "refund":
			v, e := decodeRefund(entity)
			err = e
			result.Refund = &v
		}
		if err != nil {
			return VerifiedWebhook{}, err
		}
	}
	switch event {
	case "payment.authorized", "payment.captured", "payment.failed":
		if result.Payment == nil {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
	case "order.paid":
		if result.Order == nil || result.Payment == nil {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
	case "refund.created", "refund.processed", "refund.failed":
		if result.Refund == nil {
			return VerifiedWebhook{}, ErrInvalidProviderResponse
		}
	default:
		return VerifiedWebhook{}, ErrUnsupportedWebhook
	}
	if result.Order != nil && result.Payment != nil && result.Order.ID != result.Payment.OrderID {
		return VerifiedWebhook{}, ErrInvalidProviderResponse
	}
	if result.Refund != nil && result.Payment != nil && result.Refund.PaymentID != result.Payment.ID {
		return VerifiedWebhook{}, ErrInvalidProviderResponse
	}
	return result, nil
}
