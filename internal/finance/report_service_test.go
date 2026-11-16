package finance

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

const reportServiceID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

type reportServiceRepository struct {
	work    ReportWork
	load    func(context.Context, int) (ReportWork, error)
	record  func(context.Context, ReportCollection) error
	loads   int
	records []ReportCollection
	events  []string
	observe func(context.Context, string)
}

func (r *reportServiceRepository) event(ctx context.Context, name string) {
	r.events = append(r.events, name)
	if r.observe != nil {
		r.observe(ctx, name)
	}
}
func (r *reportServiceRepository) LoadReconciliationWork(ctx context.Context, id string) (ReportWork, error) {
	if id != reportServiceID {
		return ReportWork{}, errors.New("wrong work lookup")
	}
	r.loads++
	name := "load"
	if r.loads > 1 {
		name = "reload"
	}
	r.event(ctx, name)
	if r.load != nil {
		return r.load(ctx, r.loads)
	}
	return r.work, nil
}
func (r *reportServiceRepository) RecordReconciliation(ctx context.Context, id string, c ReportCollection) error {
	if id != reportServiceID {
		return errors.New("wrong record identity")
	}
	r.event(ctx, "record")
	r.records = append(r.records, c)
	if r.record != nil {
		return r.record(ctx, c)
	}
	return nil
}
func newReportServiceFixture(t *testing.T, ctx context.Context) (*reportServiceRepository, reportProvider) {
	t.Helper()
	r := &reportServiceRepository{work: ReportWork{ID: reportServiceID, Date: "2027-01-01", MerchantContext: "merchant:test"}}
	r.observe = func(got context.Context, _ string) {
		if got != ctx {
			t.Fatal("caller context replaced")
		}
	}
	d, s := reportDispute(), reportSettlement()
	window := func(w payments.ReportWindow) {
		t.Helper()
		if w.From.Format(time.RFC3339) != "2026-12-31T18:30:00Z" || w.To.Format(time.RFC3339) != "2027-01-01T18:30:00Z" || w.Page != (payments.PageQuery{Count: 100}) {
			t.Fatal("changed report window", w)
		}
	}
	p := reportProvider{
		disputes: func(ctx context.Context, w payments.ReportWindow) (payments.DisputePage, error) {
			r.event(ctx, "disputes")
			window(w)
			return payments.DisputePage{Items: []payments.ProviderDispute{d}, Complete: true, NextSkip: 1}, nil
		},
		detail: func(ctx context.Context, id string) (payments.ProviderDispute, error) {
			r.event(ctx, "dispute")
			if id != d.ID {
				t.Fatal(id)
			}
			return d, nil
		},
		settlements: func(ctx context.Context, w payments.ReportWindow) (payments.SettlementPage, error) {
			r.event(ctx, "settlements")
			window(w)
			return payments.SettlementPage{Items: []payments.ProviderSettlement{s}, Complete: true, NextSkip: 1}, nil
		},
		settlement: func(ctx context.Context, id string) (payments.ProviderSettlement, error) {
			r.event(ctx, "settlement")
			if id != s.ID {
				t.Fatal(id)
			}
			return s, nil
		},
		rows: func(ctx context.Context, q payments.SettlementReconQuery) (payments.SettlementReconPage, error) {
			r.event(ctx, "rows")
			if q != (payments.SettlementReconQuery{Year: 2027, Month: 1, Day: 1, Page: payments.PageQuery{Count: 100}}) {
				t.Fatal("changed reconciliation date", q)
			}
			return payments.SettlementReconPage{Complete: true}, nil
		},
	}
	return r, p
}

func TestReportServiceRecordsCompleteCollectionOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, p := newReportServiceFixture(t, ctx)
	s := NewReportService(r, p)
	if len(r.events) != 0 {
		t.Fatal("constructor performed work")
	}
	if err := s.Process(ctx, reportServiceID); err != nil {
		t.Fatal(err)
	}
	want := []string{"load", "disputes", "dispute", "settlements", "settlement", "rows", "reload", "record"}
	if !reflect.DeepEqual(r.events, want) || len(r.records) != 1 {
		t.Fatal(r.events, len(r.records))
	}
	c := r.records[0]
	if !c.Complete || c.Date != r.work.Date || c.MerchantContext != r.work.MerchantContext || len(c.Disputes) != 1 || len(c.Settlements) != 1 || !hasReportException(c, "provider_window_unverified") || ValidateReportCollection(c) != nil {
		t.Fatal("incorrect recorded collection", c)
	}
}

func TestReportServiceRecordsValidPartialAsHandled(t *testing.T) {
	ctx := context.Background()
	r, p := newReportServiceFixture(t, ctx)
	p.detail = func(ctx context.Context, _ string) (payments.ProviderDispute, error) {
		r.event(ctx, "dispute")
		return payments.ProviderDispute{}, errors.New("private provider diagnostic")
	}
	if err := NewReportService(r, p).Process(ctx, reportServiceID); err != nil {
		t.Fatal("recorded partial must finish this attempt", err)
	}
	if !reflect.DeepEqual(r.events, []string{"load", "disputes", "dispute", "reload", "record"}) || len(r.records) != 1 {
		t.Fatal(r.events, len(r.records))
	}
	c := r.records[0]
	raw, err := json.Marshal(c)
	if err != nil || c.Complete || len(c.Disputes) != 1 || !hasReportException(c, "provider_read_failed") || ValidateReportCollection(c) != nil || strings.Contains(string(raw), "private provider diagnostic") {
		t.Fatal("invalid or unsafe partial", c, err)
	}
}

func TestReportServiceRejectsInvalidCollection(t *testing.T) {
	for _, partial := range []bool{false, true} {
		ctx := context.Background()
		r, p := newReportServiceFixture(t, ctx)
		description := "valid at list read"
		d := reportDispute()
		d.ReasonDescription = &description
		p.disputes = func(context.Context, payments.ReportWindow) (payments.DisputePage, error) {
			return payments.DisputePage{Items: []payments.ProviderDispute{d}, Complete: true, NextSkip: 1}, nil
		}
		p.detail = func(context.Context, string) (payments.ProviderDispute, error) {
			description = strings.Repeat("x", 4001)
			if partial {
				return payments.ProviderDispute{}, errors.New("read unavailable")
			}
			return d, nil
		}
		if err := NewReportService(r, p).Process(ctx, reportServiceID); !errors.Is(err, ErrValidation) || r.loads != 1 || len(r.records) != 0 {
			t.Fatal(partial, err, r.loads, len(r.records))
		}
	}
}

func TestReportServiceRejectsMissingConfigurationAndInvalidInput(t *testing.T) {
	ctx := context.Background()
	r, p := newReportServiceFixture(t, ctx)
	for name, s := range map[string]*ReportService{"nil service": nil, "nil repository": NewReportService(nil, p), "nil provider": NewReportService(r, nil)} {
		t.Run(name, func(t *testing.T) {
			if err := s.Process(ctx, reportServiceID); !errors.Is(err, checkout.ErrUnavailable) {
				t.Fatal(err)
			}
		})
	}
	for _, id := range []string{"", "00000000-0000-0000-0000-000000000000", strings.ToUpper(reportServiceID), "{" + reportServiceID + "}", " " + reportServiceID} {
		if err := NewReportService(r, p).Process(ctx, id); !errors.Is(err, ErrValidation) {
			t.Fatal(id, err)
		}
	}
	if len(r.events) != 0 {
		t.Fatal("invalid input dispatched work", r.events)
	}
}

func TestReportServiceRejectsInvalidRepositoryWork(t *testing.T) {
	cases := map[string]func(*ReportWork){
		"other id":          func(w *ReportWork) { w.ID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" },
		"noncanonical id":   func(w *ReportWork) { w.ID = strings.ToUpper(w.ID) },
		"invalid date":      func(w *ReportWork) { w.Date = "2027-02-29" },
		"noncanonical date": func(w *ReportWork) { w.Date = "2027-1-01" },
		"unusable bounds":   func(w *ReportWork) { w.Date = "1969-12-31" },
		"empty merchant":    func(w *ReportWork) { w.MerchantContext = " \t" },
		"long merchant":     func(w *ReportWork) { w.MerchantContext = strings.Repeat("ক", 201) },
		"NUL merchant":      func(w *ReportWork) { w.MerchantContext = "merchant\x00:test" },
		"invalid UTF8":      func(w *ReportWork) { w.MerchantContext = "merchant\xff" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r, p := newReportServiceFixture(t, ctx)
			change(&r.work)
			if err := NewReportService(r, p).Process(ctx, reportServiceID); !errors.Is(err, checkout.ErrRecovery) || !reflect.DeepEqual(r.events, []string{"load"}) {
				t.Fatal(err, r.events)
			}
		})
	}
}

func TestReportServiceRechecksCurrentWorkAndAuthority(t *testing.T) {
	for _, stage := range []int{1, 2} {
		for _, denied := range []error{identity.ErrForbidden, identity.ErrSecurityUnavailable, checkout.ErrRecovery, checkout.ErrPending} {
			t.Run(denied.Error()+string(rune('0'+stage)), func(t *testing.T) {
				ctx := context.Background()
				r, p := newReportServiceFixture(t, ctx)
				r.load = func(_ context.Context, call int) (ReportWork, error) {
					if call == stage {
						return r.work, denied
					}
					return r.work, nil
				}
				if err := NewReportService(r, p).Process(ctx, reportServiceID); !errors.Is(err, denied) || len(r.records) != 0 || r.loads != stage {
					t.Fatal(err, r.loads, len(r.records))
				}
				if stage == 1 && len(r.events) != 1 {
					t.Fatal(r.events)
				}
			})
		}
	}
	for _, field := range []string{"ID", "Date", "MerchantContext"} {
		t.Run(field, func(t *testing.T) {
			ctx := context.Background()
			r, p := newReportServiceFixture(t, ctx)
			r.load = func(_ context.Context, call int) (ReportWork, error) {
				w := r.work
				if call == 2 {
					switch field {
					case "ID":
						w.ID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
					case "Date":
						w.Date = "2027-01-02"
					case "MerchantContext":
						w.MerchantContext = "other:live"
					}
				}
				return w, nil
			}
			if err := NewReportService(r, p).Process(ctx, reportServiceID); !errors.Is(err, checkout.ErrConflict) || len(r.records) != 0 || r.loads != 2 {
				t.Fatal(err, r.loads, len(r.records))
			}
		})
	}
}

func TestReportServiceCancellationStopsFurtherWork(t *testing.T) {
	stages := []string{"before", "load", "disputes", "dispute", "settlements", "settlement", "rows", "reload"}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r, p := newReportServiceFixture(t, ctx)
			observe := r.observe
			r.observe = func(ctx context.Context, name string) {
				observe(ctx, name)
				if name == stage {
					cancel()
				}
			}
			if stage == "before" {
				cancel()
			}
			if err := NewReportService(r, p).Process(ctx, reportServiceID); !errors.Is(err, context.Canceled) || len(r.records) != 0 {
				t.Fatal(err, r.events, len(r.records))
			}
			if stage == "before" && len(r.events) != 0 || stage != "before" && r.events[len(r.events)-1] != stage {
				t.Fatal("work continued after cancellation", r.events)
			}
		})
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	r, p := newReportServiceFixture(t, ctx)
	if err := NewReportService(r, p).Process(ctx, reportServiceID); !errors.Is(err, context.DeadlineExceeded) || len(r.events) != 0 {
		t.Fatal(err, r.events)
	}
}

func TestReportServiceRecordErrorNeverRetries(t *testing.T) {
	for _, partial := range []bool{false, true} {
		ctx := context.Background()
		r, p := newReportServiceFixture(t, ctx)
		if partial {
			p.detail = func(context.Context, string) (payments.ProviderDispute, error) {
				return payments.ProviderDispute{}, errors.New("unavailable")
			}
		}
		r.record = func(context.Context, ReportCollection) error { return checkout.ErrPending }
		if err := NewReportService(r, p).Process(ctx, reportServiceID); !errors.Is(err, checkout.ErrPending) || len(r.records) != 1 || r.loads != 2 {
			t.Fatal(err, len(r.records), r.loads)
		}
	}
}
