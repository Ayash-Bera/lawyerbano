package finance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type reportProvider struct {
	disputes    func(context.Context, payments.ReportWindow) (payments.DisputePage, error)
	settlements func(context.Context, payments.ReportWindow) (payments.SettlementPage, error)
	rows        func(context.Context, payments.SettlementReconQuery) (payments.SettlementReconPage, error)
	detail      func(context.Context, string) (payments.ProviderDispute, error)
	settlement  func(context.Context, string) (payments.ProviderSettlement, error)
}

func (p reportProvider) ListDisputes(c context.Context, w payments.ReportWindow) (payments.DisputePage, error) {
	if p.disputes != nil {
		return p.disputes(c, w)
	}
	return payments.DisputePage{Complete: true}, nil
}
func (p reportProvider) ListSettlements(c context.Context, w payments.ReportWindow) (payments.SettlementPage, error) {
	if p.settlements != nil {
		return p.settlements(c, w)
	}
	return payments.SettlementPage{Complete: true}, nil
}
func (p reportProvider) ListSettlementRecon(c context.Context, w payments.SettlementReconQuery) (payments.SettlementReconPage, error) {
	if p.rows != nil {
		return p.rows(c, w)
	}
	return payments.SettlementReconPage{Complete: true}, nil
}
func (p reportProvider) FetchDispute(c context.Context, id string) (payments.ProviderDispute, error) {
	return p.detail(c, id)
}
func (p reportProvider) FetchSettlement(c context.Context, id string) (payments.ProviderSettlement, error) {
	return p.settlement(c, id)
}
func reportDispute() payments.ProviderDispute {
	return payments.ProviderDispute{ID: "disp_one", PaymentID: "pay_one", MerchantContext: "merchant:test", Status: "open", Phase: "chargeback", ReasonCode: "test", Total: payments.Money{AmountPaise: math.MaxInt64, Currency: "USD"}, CreatedAt: time.Date(2027, 1, 1, 1, 0, 0, 0, time.UTC)}
}
func reportSettlement() payments.ProviderSettlement {
	return payments.ProviderSettlement{ID: "setl_one", MerchantContext: "merchant:test", Status: "processed", AmountPaise: math.MaxInt64, CreatedAt: reportDispute().CreatedAt}
}
func hasReportException(c ReportCollection, code string) bool {
	for _, e := range c.Exceptions {
		if e.Code == code {
			return true
		}
	}
	return false
}

func TestCollectReportFiveReadsAndFixedWindow(t *testing.T) {
	d, s := reportDispute(), reportSettlement()
	calls := 0
	check := func(w payments.ReportWindow) {
		t.Helper()
		if w.From.Format(time.RFC3339) != "2026-12-31T18:30:00Z" || w.To.Format(time.RFC3339) != "2027-01-01T18:30:00Z" || w.Page.Skip != 0 || w.Page.Count != 100 {
			t.Fatal("changed window", w)
		}
		calls++
	}
	p := reportProvider{
		disputes: func(_ context.Context, w payments.ReportWindow) (payments.DisputePage, error) {
			check(w)
			return payments.DisputePage{Items: []payments.ProviderDispute{d}, Complete: true, NextSkip: 1}, nil
		},
		detail: func(_ context.Context, id string) (payments.ProviderDispute, error) {
			if id != d.ID {
				t.Fatal(id)
			}
			calls++
			return d, nil
		},
		settlements: func(_ context.Context, w payments.ReportWindow) (payments.SettlementPage, error) {
			check(w)
			return payments.SettlementPage{Items: []payments.ProviderSettlement{s}, Complete: true, NextSkip: 1}, nil
		},
		settlement: func(_ context.Context, id string) (payments.ProviderSettlement, error) {
			if id != s.ID {
				t.Fatal(id)
			}
			calls++
			return s, nil
		},
		rows: func(_ context.Context, q payments.SettlementReconQuery) (payments.SettlementReconPage, error) {
			calls++
			if q.Year != 2027 || q.Month != 1 || q.Day != 1 || q.Page.Skip != 0 || q.Page.Count != 100 {
				t.Fatal(q)
			}
			return payments.SettlementReconPage{Complete: true}, nil
		},
	}
	c, err := CollectReport(context.Background(), p, "merchant:test", "2027-01-01")
	if err != nil || !c.Complete || calls != 5 || !hasReportException(c, "provider_window_unverified") || c.Disputes[0].Total.AmountPaise != math.MaxInt64 || c.Disputes[0].Total.Currency != "USD" || c.Settlements[0].UTR != nil {
		t.Fatal(c, err, calls)
	}
}

func TestCollectReportContiguousRowsPreserveRepeatedSource(t *testing.T) {
	r := payments.ProviderSettlementRecon{MerchantContext: "merchant:test", EntityID: "pay_same", Type: "payment", Currency: "INR", AmountPaise: 10, CreatedAt: reportDispute().CreatedAt, SourceSHA256: [32]byte{1}}
	p := reportProvider{rows: func(_ context.Context, q payments.SettlementReconQuery) (payments.SettlementReconPage, error) {
		if q.Page.Skip == 0 {
			return payments.SettlementReconPage{Items: []payments.ProviderSettlementRecon{r}, HasMore: true, NextSkip: 1}, nil
		}
		if q.Page.Skip != 1 {
			t.Fatal(q)
		}
		return payments.SettlementReconPage{Items: []payments.ProviderSettlementRecon{r}, Complete: true, NextSkip: 2}, nil
	}}
	c, err := CollectReport(context.Background(), p, "merchant:test", "2027-01-01")
	if err != nil || !c.Complete || len(c.Rows) != 2 || c.Rows[0].SourceSHA256 != c.Rows[1].SourceSHA256 {
		t.Fatal(c, err)
	}
}

func TestCollectReportPreservesSDKUnicodeAndEvidenceLimits(t *testing.T) {
	for _, mode := range []string{"unicode", "groups"} {
		t.Run(mode, func(t *testing.T) {
			d := reportDispute()
			if mode == "unicode" {
				value := strings.Repeat("ব", 4000)
				d.ReasonDescription = &value
			} else {
				d.Evidence = &payments.DisputeEvidence{}
				for range 110 {
					d.Evidence.Documents = append(d.Evidence.Documents, payments.DisputeDocumentGroup{Kind: strings.Repeat("ব", 200), DocumentIDs: []string{}})
				}
			}
			p := reportProvider{disputes: func(context.Context, payments.ReportWindow) (payments.DisputePage, error) {
				return payments.DisputePage{Items: []payments.ProviderDispute{d}, Complete: true, NextSkip: 1}, nil
			}, detail: func(context.Context, string) (payments.ProviderDispute, error) { return d, nil }}
			c, err := CollectReport(context.Background(), p, "merchant:test", "2027-01-01")
			if err != nil || !c.Complete || len(c.Disputes) != 1 || ValidateReportCollection(c) != nil {
				t.Fatal("SDK-valid evidence rejected", err, c.Exceptions)
			}
		})
	}
}

func TestCollectReportAggregateBytesFromValidItems(t *testing.T) {
	d := reportDispute()
	description := strings.Repeat("ব", 4000)
	d.ReasonDescription = &description
	p := reportProvider{disputes: func(context.Context, payments.ReportWindow) (payments.DisputePage, error) {
		items := make([]payments.ProviderDispute, 20)
		for i := range items {
			items[i] = d
			items[i].ID = fmt.Sprintf("disp_%d", i)
		}
		return payments.DisputePage{Items: items, Complete: true, NextSkip: 20}, nil
	}, detail: func(_ context.Context, id string) (payments.ProviderDispute, error) { v := d; v.ID = id; return v, nil }}
	c, err := CollectReport(context.Background(), p, "merchant:test", "2027-01-01")
	raw, _ := json.Marshal(c)
	if err == nil || c.Complete || len(c.Disputes) == 0 || len(c.Disputes) >= 20 || len(raw) > 96*1024 || c.Exceptions[len(c.Exceptions)-1].Code != "collection_budget_exceeded" || ValidateReportCollection(c) != nil {
		t.Fatal("aggregate byte guard", err, len(c.Disputes), len(raw), c.Exceptions)
	}
}

func TestCollectReportRejectsBeyondSDKFieldLimits(t *testing.T) {
	for _, mode := range []string{"description", "groups", "kind"} {
		t.Run(mode, func(t *testing.T) {
			d := reportDispute()
			switch mode {
			case "description":
				v := strings.Repeat("ব", 4001)
				d.ReasonDescription = &v
			case "groups":
				d.Evidence = &payments.DisputeEvidence{Documents: make([]payments.DisputeDocumentGroup, 111)}
			case "kind":
				d.Evidence = &payments.DisputeEvidence{Documents: []payments.DisputeDocumentGroup{{Kind: strings.Repeat("ব", 201)}}}
			}
			p := reportProvider{disputes: func(context.Context, payments.ReportWindow) (payments.DisputePage, error) {
				return payments.DisputePage{Items: []payments.ProviderDispute{d}, Complete: true, NextSkip: 1}, nil
			}}
			c, err := CollectReport(context.Background(), p, "merchant:test", "2027-01-01")
			if err == nil || len(c.Disputes) != 0 || c.Exceptions[len(c.Exceptions)-1].Code != "provider_evidence_invalid" {
				t.Fatal("exceeded field limit", mode, err)
			}
			c.Disputes = []payments.ProviderDispute{d}
			if ValidateReportCollection(c) == nil {
				t.Fatal("validation accepted exceeded field limit", mode)
			}
		})
	}
}

func TestCollectReportHoldsIncompleteEvidence(t *testing.T) {
	for _, mode := range []string{"gap", "empty_nonterminal", "flags", "read_error", "duplicate", "merchant", "detail_conflict", "budget", "size"} {
		t.Run(mode, func(t *testing.T) {
			d := reportDispute()
			p := reportProvider{detail: func(context.Context, string) (payments.ProviderDispute, error) { return d, nil }}
			p.disputes = func(_ context.Context, w payments.ReportWindow) (payments.DisputePage, error) {
				switch mode {
				case "gap":
					return payments.DisputePage{Items: []payments.ProviderDispute{d}, HasMore: true, NextSkip: 2}, nil
				case "empty_nonterminal":
					return payments.DisputePage{HasMore: true}, nil
				case "flags":
					return payments.DisputePage{Complete: true, HasMore: true}, nil
				case "read_error":
					return payments.DisputePage{}, errors.New("private provider message")
				case "duplicate":
					return payments.DisputePage{Items: []payments.ProviderDispute{d, d}, Complete: true, NextSkip: 2}, nil
				case "merchant":
					d.MerchantContext = "other:test"
				case "detail_conflict":
					p := d
					p.PaymentID = "pay_other"
					return payments.DisputePage{Items: []payments.ProviderDispute{p}, Complete: true, NextSkip: 1}, nil
				case "size":
					s := strings.Repeat("x", 96*1024)
					d.ReasonDescription = &s
				case "budget":
					items := make([]payments.ProviderDispute, 100)
					for i := range items {
						items[i] = d
						items[i].ID = fmt.Sprintf("disp_%d", w.Page.Skip+i)
					}
					return payments.DisputePage{Items: items, HasMore: true, NextSkip: w.Page.Skip + 100}, nil
				}
				return payments.DisputePage{Items: []payments.ProviderDispute{d}, Complete: true, NextSkip: 1}, nil
			}
			if mode == "budget" {
				p.detail = func(_ context.Context, id string) (payments.ProviderDispute, error) { v := d; v.ID = id; return v, nil }
			}
			c, err := CollectReport(context.Background(), p, "merchant:test", "2027-01-01")
			if err == nil || c.Complete || len(c.Exceptions) < 2 {
				t.Fatal("uncertain collection accepted", c, err)
			}
			raw, _ := json.Marshal(c)
			if len(raw) > 96*1024 || strings.Contains(string(raw), "private provider message") {
				t.Fatal("unbounded or sensitive collection")
			}
		})
	}
}

func TestCollectReportRejectsInputAndCancellationBeforeProvider(t *testing.T) {
	called := false
	p := reportProvider{disputes: func(context.Context, payments.ReportWindow) (payments.DisputePage, error) {
		called = true
		return payments.DisputePage{}, nil
	}}
	for _, date := range []string{"2027-02-30", "2027-1-01", "2027-01-01\n", "0000-01-01"} {
		if _, err := CollectReport(context.Background(), p, "merchant:test", date); !errors.Is(err, ErrValidation) {
			t.Fatal(date, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CollectReport(ctx, p, "merchant:test", "2027-01-01"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if called {
		t.Fatal("provider called for rejected request")
	}
}

func TestValidateReportCollectionRejectsUnboundedOrChangedFacts(t *testing.T) {
	c, err := CollectReport(context.Background(), reportProvider{}, "merchant:test", "2027-01-01")
	if err != nil || ValidateReportCollection(c) != nil {
		t.Fatal(c, err)
	}
	for _, mode := range []string{"window", "missing_window_proof", "partial_without_reason", "money", "currency", "duplicate", "exception", "evidence_text"} {
		t.Run(mode, func(t *testing.T) {
			v := c
			switch mode {
			case "window":
				v.To = v.To.Add(time.Second)
			case "missing_window_proof":
				v.Exceptions = nil
			case "partial_without_reason":
				v.Complete = false
			case "money":
				d := reportDispute()
				d.Total.AmountPaise = -1
				v.Disputes = []payments.ProviderDispute{d}
			case "currency":
				d := reportDispute()
				d.Total.Currency = "USD\n"
				v.Disputes = []payments.ProviderDispute{d}
			case "duplicate":
				v.Disputes = []payments.ProviderDispute{reportDispute(), reportDispute()}
			case "exception":
				id := "not-a-local-id"
				v.Exceptions = []ReportException{{Code: "provider_window_unverified", OrderID: &id}}
			case "evidence_text":
				d := reportDispute()
				s := "private\x00text"
				d.Evidence = &payments.DisputeEvidence{Summary: &s}
				v.Disputes = []payments.ProviderDispute{d}
			}
			if !errors.Is(ValidateReportCollection(v), ErrValidation) {
				t.Fatal("accepted invalid collection", mode)
			}
		})
	}
}
