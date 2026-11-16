package payments

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"time"
)

func decodeObject(raw []byte) (map[string]interface{}, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var obj map[string]interface{}
	if err := decoder.Decode(&obj); err != nil || obj == nil {
		return nil, ErrInvalidProviderResponse
	}
	if decoder.Decode(new(interface{})) != io.EOF {
		return nil, ErrInvalidProviderResponse
	}
	return obj, nil
}
func integer(obj map[string]interface{}, key string) (int64, error) {
	value, ok := obj[key].(json.Number)
	if !ok {
		return 0, ErrInvalidProviderResponse
	}
	n, err := value.Int64()
	if err != nil || n < 0 {
		return 0, ErrInvalidProviderResponse
	}
	return n, nil
}
func str(obj map[string]interface{}, key string) string { v, _ := obj[key].(string); return v }
func entityMoney(obj map[string]interface{}) (Money, error) {
	amount, err := integer(obj, "amount")
	m := Money{amount, str(obj, "currency")}
	if err != nil || !validMoney(m) {
		return Money{}, ErrInvalidProviderResponse
	}
	return m, nil
}
func entityTime(obj map[string]interface{}) (time.Time, error) {
	n, err := integer(obj, "created_at")
	if err != nil || n <= 0 || n > 253402300799 {
		return time.Time{}, ErrInvalidProviderResponse
	}
	return time.Unix(n, 0).UTC(), nil
}
func decodeOrder(obj map[string]interface{}, merchant string) (ProviderOrder, error) {
	o := ProviderOrder{ID: str(obj, "id"), Receipt: str(obj, "receipt"), Status: str(obj, "status"), MerchantContext: merchant}
	if str(obj, "entity") != "order" || !validID(o.ID, "order_") || len(o.Receipt) > 40 || !slices.Contains([]string{"created", "attempted", "paid"}, o.Status) {
		return ProviderOrder{}, ErrInvalidProviderResponse
	}
	var err error
	o.Total, err = entityMoney(obj)
	if err != nil {
		return ProviderOrder{}, err
	}
	o.CreatedAt, err = entityTime(obj)
	if err != nil {
		return ProviderOrder{}, err
	}
	o.AmountPaidPaise, err = integer(obj, "amount_paid")
	if err != nil {
		return ProviderOrder{}, err
	}
	o.AmountDuePaise, err = integer(obj, "amount_due")
	if err != nil {
		return ProviderOrder{}, err
	}
	o.Attempts, err = integer(obj, "attempts")
	if err != nil {
		return ProviderOrder{}, err
	}
	if partial, exists := obj["partial_payment"]; exists {
		value, ok := partial.(bool)
		if !ok {
			return ProviderOrder{}, ErrInvalidProviderResponse
		}
		o.PartialPayment = value
	}
	return o, nil
}
func decodePayment(obj map[string]interface{}, merchant string) (ProviderPayment, error) {
	p := ProviderPayment{ID: str(obj, "id"), OrderID: str(obj, "order_id"), Status: str(obj, "status"), MerchantContext: merchant, RefundStatus: str(obj, "refund_status")}
	if str(obj, "entity") != "payment" || !validID(p.ID, "pay_") || !validID(p.OrderID, "order_") || !slices.Contains([]string{"created", "authorized", "captured", "refunded", "failed"}, p.Status) || !slices.Contains([]string{"", "partial", "full"}, p.RefundStatus) {
		return ProviderPayment{}, ErrInvalidProviderResponse
	}
	var err error
	p.Total, err = entityMoney(obj)
	if err != nil {
		return ProviderPayment{}, err
	}
	p.CreatedAt, err = entityTime(obj)
	if err != nil {
		return ProviderPayment{}, err
	}
	p.AmountRefundedPaise, err = integer(obj, "amount_refunded")
	if err != nil || p.AmountRefundedPaise > p.Total.AmountPaise {
		return ProviderPayment{}, ErrInvalidProviderResponse
	}
	var ok bool
	p.Captured, ok = obj["captured"].(bool)
	if !ok || (p.Status == "captured" || p.Status == "refunded") != p.Captured {
		return ProviderPayment{}, ErrInvalidProviderResponse
	}
	return p, nil
}
func decodeRefund(obj map[string]interface{}) (ProviderRefund, error) {
	r := ProviderRefund{ID: str(obj, "id"), PaymentID: str(obj, "payment_id"), Status: str(obj, "status")}
	if str(obj, "entity") != "refund" || !validID(r.ID, "rfnd_") || !validID(r.PaymentID, "pay_") || !slices.Contains([]string{"pending", "processed", "failed"}, r.Status) {
		return ProviderRefund{}, ErrInvalidProviderResponse
	}
	var err error
	r.Total, err = entityMoney(obj)
	if err != nil {
		return ProviderRefund{}, err
	}
	r.CreatedAt, err = entityTime(obj)
	return r, err
}
func decodePage(obj map[string]interface{}, page PageQuery) ([]map[string]interface{}, bool, error) {
	count, err := integer(obj, "count")
	items, ok := obj["items"].([]interface{})
	if str(obj, "entity") != "collection" || err != nil || !ok || count != int64(len(items)) || len(items) > page.Count {
		return nil, false, ErrInvalidProviderResponse
	}
	result := make([]map[string]interface{}, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]interface{})
		if !ok {
			return nil, false, ErrInvalidProviderResponse
		}
		result = append(result, item)
	}
	return result, len(items) < page.Count, nil
}
