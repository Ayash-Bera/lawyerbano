package payments

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const disputeJSON = `{"id":"disp_1","entity":"dispute","payment_id":"pay_1","amount":10000,"currency":"INR","amount_deducted":0,"reason_code":"chargeback","reason_description":null,"respond_by":null,"status":"open","phase":"chargeback","created_at":1700000000,"evidence":{"amount":0,"summary":"","shipping_proof":["doc_1"],"billing_proof":[],"cancellation_proof":null,"others":[{"type":"signed_receipt","document_ids":["doc_2"]}],"submitted_at":null}}`
const settlementJSON = `{"id":"setl_1","entity":"settlement","amount":9223372036854775807,"status":"processed","fees":0,"tax":0,"utr":null,"created_at":1700000000}`
const reconJSON = `{"entity_id":"pay_1","type":"payment","amount":10000,"debit":0,"credit":9701,"currency":"INR","fee":250,"tax":50,"on_hold":false,"settled":true,"created_at":1700000000,"settled_at":1700000100,"settlement_id":"setl_1","payment_id":null,"order_id":"order_1","dispute_id":null,"settlement_utr":null,"posted_at":null,"notes":{"reference":"local fixture"}}`

func reportWindow() ReportWindow {
	return ReportWindow{From: time.Unix(1700000000, 0), To: time.Unix(1700003600, 0), Page: PageQuery{1, 0}}
}
func reportCollection(item string) string {
	return `{"entity":"collection","count":1,"items":[` + item + `]}`
}

func TestReportingSDKReadPathsAndImmutableFilters(t *testing.T) {
	var calls atomic.Int32
	wanted := reportWindow()
	p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("X-Refund-Idempotency") != "" {
			t.Error("report used mutation")
		}
		switch r.URL.Path {
		case "/v1/disputes/disp_1":
			fmt.Fprint(w, disputeJSON)
		case "/v1/settlements/setl_1":
			fmt.Fprint(w, settlementJSON)
		case "/v1/disputes", "/v1/settlements":
			if r.URL.Query().Get("from") != "1700000000" || r.URL.Query().Get("to") != "1700003600" || r.URL.Query().Get("count") != "1" {
				t.Error("window changed")
			}
			if r.URL.Query().Get("skip") == "1" {
				fmt.Fprint(w, `{"entity":"collection","count":0,"items":[]}`)
				return
			}
			if r.URL.Query().Get("skip") != "0" {
				t.Error("offset changed")
			}
			if r.URL.Path == "/v1/disputes" {
				fmt.Fprint(w, reportCollection(disputeJSON))
			} else {
				fmt.Fprint(w, reportCollection(settlementJSON))
			}
		case "/v1/settlements/recon/combined":
			if r.URL.Query().Get("year") != "2024" || r.URL.Query().Get("month") != "2" || r.URL.Query().Get("count") != "1" {
				t.Error("calendar changed")
			}
			if day := r.URL.Query().Get("day"); day != "" && day != "29" {
				t.Error("day changed")
			}
			fmt.Fprint(w, reportCollection(reconJSON))
		default:
			t.Error("unexpected report path")
			w.WriteHeader(404)
		}
	})
	d, err := p.FetchDispute(context.Background(), "disp_1")
	if err != nil || d.ID != "disp_1" || d.MerchantContext != "acc_local:test" || d.AmountDeductedPaise == nil || *d.AmountDeductedPaise != 0 || d.RespondBy != nil || d.ReasonDescription != nil || d.Evidence == nil || d.Evidence.AmountPaise == nil || *d.Evidence.AmountPaise != 0 || d.Evidence.Summary == nil || *d.Evidence.Summary != "" || d.Evidence.SubmittedAt != nil {
		t.Fatalf("dispute=%+v err=%v", d, err)
	}
	groups := []DisputeDocumentGroup{{"shipping_proof", []string{"doc_1"}}, {"billing_proof", []string{}}, {"cancellation_proof", nil}, {"signed_receipt", []string{"doc_2"}}}
	if !reflect.DeepEqual(d.Evidence.Documents, groups) {
		t.Fatalf("groups=%+v", d.Evidence.Documents)
	}
	s, err := p.FetchSettlement(context.Background(), "setl_1")
	if err != nil || s.AmountPaise != math.MaxInt64 || s.UTR != nil || s.FeesPaise != 0 || s.MerchantContext != "acc_local:test" {
		t.Fatalf("settlement=%+v err=%v", s, err)
	}
	dp, err := p.ListDisputes(context.Background(), wanted)
	if err != nil || dp.Complete || !dp.HasMore || dp.NextSkip != 1 || len(dp.Items) != 1 {
		t.Fatalf("disputes=%+v err=%v", dp, err)
	}
	wanted.Page.Skip = 1
	dp, err = p.ListDisputes(context.Background(), wanted)
	if err != nil || !dp.Complete || dp.HasMore || dp.NextSkip != 1 || len(dp.Items) != 0 {
		t.Fatalf("last disputes=%+v err=%v", dp, err)
	}
	wanted.Page.Skip = 0
	sp, err := p.ListSettlements(context.Background(), wanted)
	if err != nil || sp.Complete || len(sp.Items) != 1 || sp.Items[0].AmountPaise != math.MaxInt64 {
		t.Fatalf("settlements=%+v err=%v", sp, err)
	}
	wanted.Page.Skip = 1
	sp, err = p.ListSettlements(context.Background(), wanted)
	if err != nil || !sp.Complete || sp.NextSkip != 1 {
		t.Fatalf("last settlements=%+v err=%v", sp, err)
	}
	for _, day := range []int{0, 29} {
		rp, err := p.ListSettlementRecon(context.Background(), SettlementReconQuery{2024, 2, day, PageQuery{1, 0}})
		if err != nil || rp.Complete || len(rp.Items) != 1 {
			t.Fatalf("recon=%+v err=%v", rp, err)
		}
		r := rp.Items[0]
		if r.PaymentID != nil || r.DisputeID != nil || r.SettlementUTR != nil || r.SettledAt == nil || r.SettlementID == nil || *r.SettlementID != "setl_1" || r.CreditPaise-r.DebitPaise != 9701 || r.FeePaise != 250 || r.FeeTaxPaise != 50 || r.SourceSHA256 == ([32]byte{}) {
			t.Fatalf("row=%+v", r)
		}
	}
	if calls.Load() != 8 {
		t.Fatalf("unexpected calls=%d", calls.Load())
	}
}

func TestReportingRejectsUnsafeFiltersBeforeDispatch(t *testing.T) {
	var calls atomic.Int32
	p, _ := NewRazorpay(providerConfig(), transportFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected request")
	}))
	for _, change := range []func(*ReportWindow){
		func(w *ReportWindow) { w.From = time.Time{} }, func(w *ReportWindow) { w.To = w.From }, func(w *ReportWindow) { w.To = w.From.Add(-time.Second) }, func(w *ReportWindow) { w.From = w.From.Add(time.Nanosecond) }, func(w *ReportWindow) { w.To = w.To.Add(time.Nanosecond) }, func(w *ReportWindow) { w.Page.Count = 101 }, func(w *ReportWindow) { w.Page.Skip = -1 },
	} {
		w := reportWindow()
		change(&w)
		if _, err := p.ListDisputes(context.Background(), w); !errors.Is(err, ErrInvalidProviderRequest) {
			t.Fatal("invalid dispute window")
		}
		if _, err := p.ListSettlements(context.Background(), w); !errors.Is(err, ErrInvalidProviderRequest) {
			t.Fatal("invalid settlement window")
		}
	}
	for _, q := range []SettlementReconQuery{{2023, 2, 29, PageQuery{1, 0}}, {2024, 2, 30, PageQuery{1, 0}}, {2024, 13, 0, PageQuery{1, 0}}, {999, 1, 1, PageQuery{1, 0}}, {2024, 1, -1, PageQuery{1, 0}}, {2024, 1, 1, PageQuery{1000, 0}}} {
		if _, err := p.ListSettlementRecon(context.Background(), q); !errors.Is(err, ErrInvalidProviderRequest) {
			t.Fatalf("accepted %+v", q)
		}
	}
	if _, err := p.FetchDispute(context.Background(), "disp_1/extra"); !errors.Is(err, ErrInvalidProviderRequest) {
		t.Fatal("unsafe dispute ID")
	}
	if _, err := p.FetchSettlement(context.Background(), "pay_1"); !errors.Is(err, ErrInvalidProviderRequest) {
		t.Fatal("wrong settlement ID")
	}
	disabled, _ := NewRazorpay(RazorpayConfig{}, nil)
	if _, err := disabled.ListDisputes(context.Background(), reportWindow()); !errors.Is(err, ErrProviderDisabled) {
		t.Fatal("disabled report")
	}
	if calls.Load() != 0 {
		t.Fatalf("unexpected calls=%d", calls.Load())
	}
}

func TestReportingRejectsMalformedDisputeEvidence(t *testing.T) {
	for _, tc := range []struct{ name, old, new string }{
		{"wrong ID", `"disp_1"`, `"disp_other"`}, {"unknown status", `"status":"open"`, `"status":"new_status"`}, {"unknown phase", `"phase":"chargeback"`, `"phase":"new_phase"`}, {"fractional", `"amount":10000`, `"amount":10000.5`}, {"overflow", `"amount":10000`, `"amount":9223372036854775808`}, {"negative", `"amount_deducted":0`, `"amount_deducted":-1`}, {"wrong nullable", `"respond_by":null`, `"respond_by":"tomorrow"`}, {"bad evidence", `"amount":0`, `"amount":10001`}, {"summary bound", `"summary":""`, `"summary":"` + strings.Repeat("a", 1001) + `"`}, {"document URL", `"doc_1"`, `"https://example.test/private"`}, {"wrong list", `"shipping_proof":["doc_1"]`, `"shipping_proof":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, strings.Replace(disputeJSON, tc.old, tc.new, 1))
			})
			if _, err := p.FetchDispute(context.Background(), "disp_1"); !errors.Is(err, ErrInvalidProviderResponse) {
				t.Fatalf("error=%v", err)
			}
		})
	}
	for _, body := range []string{strings.Replace(disputeJSON, `"evidence":{`, `"evidence":null,"ignored":{`, 1), strings.Replace(disputeJSON, `"amount_deducted":0`, `"amount_deducted":null`, 1)} {
		p := localProvider(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		if _, err := p.FetchDispute(context.Background(), "disp_1"); err != nil {
			t.Fatalf("valid null=%v", err)
		}
	}
}

func TestReportingReconRowIdentityPreservesOriginalNumbersAndNulls(t *testing.T) {
	obj, err := decodeObject([]byte(reconJSON))
	if err != nil {
		t.Fatal(err)
	}
	canonical, _ := json.Marshal(obj)
	rows := []string{reconJSON, string(canonical), strings.Replace(reconJSON, `"local fixture"`, `"second occurrence"`, 1)}
	var results []ProviderSettlementRecon
	for _, body := range rows {
		p := localProvider(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, reportCollection(body)) })
		page, err := p.ListSettlementRecon(context.Background(), SettlementReconQuery{2024, 2, 0, PageQuery{2, 0}})
		if err != nil || !page.Complete || len(page.Items) != 1 {
			t.Fatalf("page=%+v err=%v", page, err)
		}
		results = append(results, page.Items[0])
	}
	if results[0].SourceSHA256 != sha256.Sum256(canonical) || results[0].SourceSHA256 != results[1].SourceSHA256 || results[0].SourceSHA256 == results[2].SourceSHA256 || results[0].EntityID != results[2].EntityID {
		t.Fatal("source identity lost original row distinctions")
	}
	for _, tc := range []struct{ old, new string }{
		{`"credit":9701`, `"credit":9.7e3`}, {`"tax":50`, `"tax":-50`}, {`"amount":10000`, `"amount":9223372036854775808`}, {`"settled":true`, `"settled":"true"`}, {`"payment_id":null`, `"payment_id":"order_1"`}, {`"type":"payment"`, `"type":"unproven"`}, {`"currency":"INR"`, `"currency":null`},
	} {
		p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, reportCollection(strings.Replace(reconJSON, tc.old, tc.new, 1)))
		})
		if _, err := p.ListSettlementRecon(context.Background(), SettlementReconQuery{2024, 2, 0, PageQuery{2, 0}}); !errors.Is(err, ErrInvalidProviderResponse) {
			t.Fatalf("accepted %s: %v", tc.new, err)
		}
	}
}

func TestReportingPreservesForeignCurrencyAndUnsettledReferences(t *testing.T) {
	for _, tc := range []struct{ kind, id string }{{"payment", "pay_1"}, {"refund", "rfnd_1"}, {"transfer", "trf_1"}, {"adjustment", "adj_1"}} {
		t.Run(tc.kind, func(t *testing.T) {
			body := strings.NewReplacer(`"type":"payment"`, `"type":"`+tc.kind+`"`, `"entity_id":"pay_1"`, `"entity_id":"`+tc.id+`"`, `"currency":"INR"`, `"currency":"USD"`, `"settled":true`, `"settled":false`, `"settled_at":1700000100`, `"settled_at":null`, `"settlement_id":"setl_1"`, `"settlement_id":null`).Replace(reconJSON)
			p := localProvider(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, reportCollection(body)) })
			page, err := p.ListSettlementRecon(context.Background(), SettlementReconQuery{2024, 2, 0, PageQuery{2, 0}})
			if err != nil || len(page.Items) != 1 {
				t.Fatalf("page=%+v err=%v", page, err)
			}
			r := page.Items[0]
			if r.EntityID != tc.id || r.Type != tc.kind || r.Currency != "USD" || r.Settled || r.SettledAt != nil || r.SettlementID != nil {
				t.Fatalf("row=%+v", r)
			}
		})
	}
}

func TestReportingRejectsUnknownSettlementStatusAndNonintegerMoney(t *testing.T) {
	for _, tc := range []struct{ old, new string }{
		{`"setl_1"`, `"setl_other"`}, {`"status":"processed"`, `"status":"unknown"`}, {`"fees":0`, `"fees":0.5`}, {`"tax":0`, `"tax":-1`}, {`"amount":9223372036854775807`, `"amount":9223372036854775808`}, {`"utr":null`, `"utr":12`},
	} {
		p := localProvider(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, strings.Replace(settlementJSON, tc.old, tc.new, 1))
		})
		if _, err := p.FetchSettlement(context.Background(), "setl_1"); !errors.Is(err, ErrInvalidProviderResponse) {
			t.Fatalf("accepted %s: %v", tc.new, err)
		}
	}
}

func TestReportingReadsUseBoundedBodiesDeadlinesAndNoRetries(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		retry  bool
	}{{429, `{}`, true}, {503, `{"error":{"description":"private evidence"}}`, true}, {400, `{}`, false}, {200, strings.Repeat("x", 4097), false}, {200, `{"entity":"collection","count":2,"items":[]}`, false}} {
		var closed atomic.Bool
		var calls atomic.Int32
		p, _ := NewRazorpay(providerConfig(), transportFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: trackedBody{strings.NewReader(tc.body), &closed}, Request: r}, nil
		}))
		_, err := p.ListDisputes(context.Background(), reportWindow())
		var pe *ProviderError
		if !errors.As(err, &pe) || pe.RetryableRead != tc.retry || pe.HTTPStatus != tc.status || !closed.Load() || calls.Load() != 1 || strings.Contains(err.Error(), "private") {
			t.Fatalf("error=%v closed=%v calls=%d", err, closed.Load(), calls.Load())
		}
	}
	config := providerConfig()
	config.Timeout = 10 * time.Millisecond
	p, _ := NewRazorpay(config, transportFunc(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() }))
	if _, err := p.FetchSettlement(context.Background(), "setl_1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline=%v", err)
	}
}
