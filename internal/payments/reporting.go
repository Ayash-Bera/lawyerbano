package payments

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	razorpay "github.com/razorpay/razorpay-go"
)

var _ ReportingProvider = (*Razorpay)(nil)

func (p *Razorpay) ListDisputes(ctx context.Context, window ReportWindow) (DisputePage, error) {
	params, err := reportWindowParams(window)
	if err != nil {
		return DisputePage{}, unsent(err)
	}
	items, complete, next, err := readReportPage(p, ctx, window.Page, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Dispute.All(params, nil) }, func(obj map[string]interface{}) (ProviderDispute, error) { return decodeDispute(obj, p.merchant) })
	if err != nil {
		return DisputePage{}, err
	}
	return DisputePage{Items: items, Complete: complete, HasMore: !complete, NextSkip: next}, nil
}

func (p *Razorpay) FetchDispute(ctx context.Context, id string) (ProviderDispute, error) {
	if !validID(id, "disp_") {
		return ProviderDispute{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Dispute.Fetch(id, nil, nil) })
	if err != nil {
		return ProviderDispute{}, err
	}
	result, err := decodeDispute(obj, p.merchant)
	if err != nil || result.ID != id {
		return ProviderDispute{}, responseError(status, false, ErrInvalidProviderResponse)
	}
	return result, nil
}

func (p *Razorpay) ListSettlements(ctx context.Context, window ReportWindow) (SettlementPage, error) {
	params, err := reportWindowParams(window)
	if err != nil {
		return SettlementPage{}, unsent(err)
	}
	items, complete, next, err := readReportPage(p, ctx, window.Page, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Settlement.All(params, nil) }, func(obj map[string]interface{}) (ProviderSettlement, error) { return decodeSettlement(obj, p.merchant) })
	if err != nil {
		return SettlementPage{}, err
	}
	return SettlementPage{Items: items, Complete: complete, HasMore: !complete, NextSkip: next}, nil
}

func (p *Razorpay) FetchSettlement(ctx context.Context, id string) (ProviderSettlement, error) {
	if !validID(id, "setl_") {
		return ProviderSettlement{}, unsent(ErrInvalidProviderRequest)
	}
	obj, status, err := p.call(ctx, false, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Settlement.Fetch(id, nil, nil) })
	if err != nil {
		return ProviderSettlement{}, err
	}
	result, err := decodeSettlement(obj, p.merchant)
	if err != nil || result.ID != id {
		return ProviderSettlement{}, responseError(status, false, ErrInvalidProviderResponse)
	}
	return result, nil
}

func (p *Razorpay) ListSettlementRecon(ctx context.Context, query SettlementReconQuery) (SettlementReconPage, error) {
	if !validPage(query.Page) || query.Year < 1000 || query.Year > 9999 || query.Month < 1 || query.Month > 12 || query.Day < 0 || query.Day > 31 {
		return SettlementReconPage{}, unsent(ErrInvalidProviderRequest)
	}
	if query.Day > 0 && time.Date(query.Year, time.Month(query.Month), query.Day, 0, 0, 0, 0, time.UTC).Day() != query.Day {
		return SettlementReconPage{}, unsent(ErrInvalidProviderRequest)
	}
	params := pageParams(query.Page)
	params["year"], params["month"] = query.Year, query.Month
	if query.Day > 0 {
		params["day"] = query.Day
	}
	items, complete, next, err := readReportPage(p, ctx, query.Page, func(c *razorpay.Client) (map[string]interface{}, error) { return c.Settlement.Reports(params, nil) }, func(obj map[string]interface{}) (ProviderSettlementRecon, error) { return decodeRecon(obj, p.merchant) })
	if err != nil {
		return SettlementReconPage{}, err
	}
	return SettlementReconPage{Items: items, Complete: complete, HasMore: !complete, NextSkip: next}, nil
}

func reportWindowParams(w ReportWindow) (map[string]interface{}, error) {
	if !validPage(w.Page) || w.From.IsZero() || w.To.IsZero() || !w.From.Before(w.To) || w.From.Unix() <= 0 || w.To.Unix() > 253402300799 || w.From.Nanosecond() != 0 || w.To.Nanosecond() != 0 {
		return nil, ErrInvalidProviderRequest
	}
	params := pageParams(w.Page)
	params["from"], params["to"] = w.From.Unix(), w.To.Unix()
	return params, nil
}

func readReportPage[T any](p *Razorpay, ctx context.Context, page PageQuery, fetch func(*razorpay.Client) (map[string]interface{}, error), decode func(map[string]interface{}) (T, error)) ([]T, bool, int, error) {
	obj, status, err := p.call(ctx, false, fetch)
	if err != nil {
		return nil, false, 0, err
	}
	rows, complete, err := decodePage(obj, page)
	if err != nil {
		return nil, false, 0, responseError(status, false, err)
	}
	items := make([]T, 0, len(rows))
	for _, row := range rows {
		item, err := decode(row)
		if err != nil {
			return nil, false, 0, responseError(status, false, err)
		}
		items = append(items, item)
	}
	return items, complete, page.Skip + len(rows), nil
}

func decodeDispute(obj map[string]interface{}, merchant string) (ProviderDispute, error) {
	r := ProviderDispute{ID: str(obj, "id"), PaymentID: str(obj, "payment_id"), MerchantContext: merchant, Status: str(obj, "status"), Phase: str(obj, "phase"), ReasonCode: str(obj, "reason_code")}
	if str(obj, "entity") != "dispute" || !validID(r.ID, "disp_") || !validID(r.PaymentID, "pay_") || !slices.Contains([]string{"open", "under_review", "won", "lost", "closed"}, r.Status) || !slices.Contains([]string{"fraud", "retrieval", "chargeback", "pre_arbitration", "arbitration"}, r.Phase) || r.ReasonCode == "" || !reportText(r.ReasonCode, 200) {
		return ProviderDispute{}, ErrInvalidProviderResponse
	}
	var err error
	r.Total.AmountPaise, err = integer(obj, "amount")
	r.Total.Currency = str(obj, "currency")
	if err != nil || r.Total.AmountPaise == 0 || !reportCurrency(r.Total.Currency) {
		return ProviderDispute{}, ErrInvalidProviderResponse
	}
	r.CreatedAt, err = entityTime(obj)
	if err != nil {
		return ProviderDispute{}, err
	}
	r.ReasonDescription, err = optionalReportText(obj, "reason_description", 4000)
	if err != nil {
		return ProviderDispute{}, err
	}
	r.AmountDeductedPaise, err = optionalReportInteger(obj, "amount_deducted")
	if err != nil {
		return ProviderDispute{}, err
	}
	r.RespondBy, err = optionalReportTime(obj, "respond_by")
	if err != nil {
		return ProviderDispute{}, err
	}
	if raw := obj["evidence"]; raw != nil {
		evidence, ok := raw.(map[string]interface{})
		if !ok {
			return ProviderDispute{}, ErrInvalidProviderResponse
		}
		r.Evidence, err = decodeDisputeEvidence(evidence, r.Total.AmountPaise)
		if err != nil {
			return ProviderDispute{}, err
		}
	}
	return r, nil
}

var evidenceKinds = []string{"shipping_proof", "billing_proof", "cancellation_proof", "customer_communication", "proof_of_service", "explanation_letter", "refund_confirmation", "access_activity_log", "refund_cancellation_policy", "term_and_conditions"}

func decodeDisputeEvidence(obj map[string]interface{}, amount int64) (*DisputeEvidence, error) {
	r := &DisputeEvidence{}
	var err error
	r.AmountPaise, err = optionalReportInteger(obj, "amount")
	if err != nil || (r.AmountPaise != nil && *r.AmountPaise > amount) {
		return nil, ErrInvalidProviderResponse
	}
	r.Summary, err = optionalReportText(obj, "summary", 1000)
	if err != nil {
		return nil, err
	}
	r.SubmittedAt, err = optionalReportTime(obj, "submitted_at")
	if err != nil {
		return nil, err
	}
	for _, kind := range evidenceKinds {
		if raw, present := obj[kind]; present {
			ids, err := reportDocumentIDs(raw)
			if err != nil {
				return nil, err
			}
			r.Documents = append(r.Documents, DisputeDocumentGroup{Kind: kind, DocumentIDs: ids})
		}
	}
	if raw := obj["others"]; raw != nil {
		groups, ok := raw.([]interface{})
		if !ok || len(groups) > 100 {
			return nil, ErrInvalidProviderResponse
		}
		for _, group := range groups {
			g, ok := group.(map[string]interface{})
			if !ok {
				return nil, ErrInvalidProviderResponse
			}
			kind := str(g, "type")
			if kind == "" || !reportText(kind, 200) || strings.Contains(kind, "://") {
				return nil, ErrInvalidProviderResponse
			}
			ids, err := reportDocumentIDs(g["document_ids"])
			if err != nil {
				return nil, err
			}
			r.Documents = append(r.Documents, DisputeDocumentGroup{Kind: kind, DocumentIDs: ids})
		}
	}
	return r, nil
}

func reportDocumentIDs(raw interface{}) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	values, ok := raw.([]interface{})
	if !ok || len(values) > 100 {
		return nil, ErrInvalidProviderResponse
	}
	ids := make([]string, 0, len(values))
	for _, value := range values {
		id, ok := value.(string)
		if !ok || !validID(id, "doc_") {
			return nil, ErrInvalidProviderResponse
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func decodeSettlement(obj map[string]interface{}, merchant string) (ProviderSettlement, error) {
	r := ProviderSettlement{ID: str(obj, "id"), MerchantContext: merchant, Status: str(obj, "status")}
	if str(obj, "entity") != "settlement" || !validID(r.ID, "setl_") || !slices.Contains([]string{"created", "processed", "failed"}, r.Status) {
		return ProviderSettlement{}, ErrInvalidProviderResponse
	}
	for _, field := range []struct {
		key    string
		target *int64
	}{{"amount", &r.AmountPaise}, {"fees", &r.FeesPaise}, {"tax", &r.FeeTaxPaise}} {
		n, err := integer(obj, field.key)
		if err != nil {
			return ProviderSettlement{}, err
		}
		*field.target = n
	}
	var err error
	r.CreatedAt, err = entityTime(obj)
	if err != nil {
		return ProviderSettlement{}, err
	}
	r.UTR, err = optionalReportText(obj, "utr", 200)
	if err != nil {
		return ProviderSettlement{}, err
	}
	return r, nil
}

func decodeRecon(obj map[string]interface{}, merchant string) (ProviderSettlementRecon, error) {
	r := ProviderSettlementRecon{MerchantContext: merchant, EntityID: str(obj, "entity_id"), Type: str(obj, "type"), Currency: str(obj, "currency")}
	prefix := map[string]string{"payment": "pay_", "refund": "rfnd_", "transfer": "trf_", "adjustment": "adj_"}[r.Type]
	if prefix == "" || !validID(r.EntityID, prefix) || !reportCurrency(r.Currency) {
		return ProviderSettlementRecon{}, ErrInvalidProviderResponse
	}
	for _, field := range []struct {
		key    string
		target *int64
	}{{"amount", &r.AmountPaise}, {"debit", &r.DebitPaise}, {"credit", &r.CreditPaise}, {"fee", &r.FeePaise}, {"tax", &r.FeeTaxPaise}} {
		n, err := integer(obj, field.key)
		if err != nil {
			return ProviderSettlementRecon{}, err
		}
		*field.target = n
	}
	var ok bool
	r.OnHold, ok = obj["on_hold"].(bool)
	if !ok {
		return ProviderSettlementRecon{}, ErrInvalidProviderResponse
	}
	r.Settled, ok = obj["settled"].(bool)
	if !ok {
		return ProviderSettlementRecon{}, ErrInvalidProviderResponse
	}
	var err error
	r.CreatedAt, err = entityTime(obj)
	if err != nil {
		return ProviderSettlementRecon{}, err
	}
	r.SettledAt, err = optionalReportTime(obj, "settled_at")
	if err != nil {
		return ProviderSettlementRecon{}, err
	}
	for _, field := range []struct {
		key, prefix string
		target      **string
	}{{"settlement_id", "setl_", &r.SettlementID}, {"payment_id", "pay_", &r.PaymentID}, {"order_id", "order_", &r.OrderID}, {"dispute_id", "disp_", &r.DisputeID}} {
		value, err := optionalReportText(obj, field.key, 100)
		if err != nil || (value != nil && !validID(*value, field.prefix)) {
			return ProviderSettlementRecon{}, ErrInvalidProviderResponse
		}
		*field.target = value
	}
	r.SettlementUTR, err = optionalReportText(obj, "settlement_utr", 200)
	if err != nil {
		return ProviderSettlementRecon{}, err
	}
	// Hash the exact-number original object, including fields absent from the typed projection.
	canonical, err := json.Marshal(obj)
	if err != nil {
		return ProviderSettlementRecon{}, ErrInvalidProviderResponse
	}
	r.SourceSHA256 = sha256.Sum256(canonical)
	return r, nil
}

func reportText(value string, limit int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit && !strings.ContainsRune(value, 0)
}
func reportCurrency(value string) bool {
	return len(value) == 3 && value[0] >= 'A' && value[0] <= 'Z' && value[1] >= 'A' && value[1] <= 'Z' && value[2] >= 'A' && value[2] <= 'Z'
}
func optionalReportText(obj map[string]interface{}, key string, limit int) (*string, error) {
	if obj[key] == nil {
		return nil, nil
	}
	v, ok := obj[key].(string)
	if !ok || !reportText(v, limit) {
		return nil, ErrInvalidProviderResponse
	}
	return &v, nil
}
func optionalReportInteger(obj map[string]interface{}, key string) (*int64, error) {
	if obj[key] == nil {
		return nil, nil
	}
	v, err := integer(obj, key)
	if err != nil {
		return nil, err
	}
	return &v, nil
}
func optionalReportTime(obj map[string]interface{}, key string) (*time.Time, error) {
	if obj[key] == nil {
		return nil, nil
	}
	v, err := entityTime(map[string]interface{}{"created_at": obj[key]})
	if err != nil {
		return nil, err
	}
	return &v, nil
}
