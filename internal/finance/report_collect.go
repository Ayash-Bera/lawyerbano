package finance

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

var ErrReportIncomplete = errors.New("report evidence incomplete")

const reportItemLimit = 200
const reportByteLimit = 96 * 1024

var reportCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,79}$`)
var reportCurrency = regexp.MustCompile(`^[A-Z]{3}$`)
var reportIdentifier = regexp.MustCompile(`^[A-Za-z0-9_]{1,200}$`)

func ReportBounds(date string) (time.Time, time.Time, error) {
	location, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	from, err := time.ParseInLocation("2006-01-02", date, location)
	if err != nil || len(date) != 10 || from.Format("2006-01-02") != date || from.Unix() <= 0 || from.Year() >= 9999 {
		return time.Time{}, time.Time{}, ErrValidation
	}
	return from.UTC(), from.AddDate(0, 0, 1).UTC(), nil
}

func CollectReport(ctx context.Context, p payments.ReportingProvider, merchant, date string) (ReportCollection, error) {
	from, to, err := ReportBounds(date)
	if err != nil || p == nil || !reportText(merchant, 200) || strings.TrimSpace(merchant) == "" {
		return ReportCollection{}, ErrValidation
	}
	c := ReportCollection{MerchantContext: merchant, Date: date, From: from, To: to, ObservedAt: time.Now().UTC(), Disputes: []payments.ProviderDispute{}, Settlements: []payments.ProviderSettlement{}, Rows: []payments.ProviderSettlementRecon{}, Exceptions: []ReportException{{Code: "provider_window_unverified"}}}
	fail := func(code string) (ReportCollection, error) {
		c.Exceptions = append(c.Exceptions, ReportException{Code: code})
		return c, errors.Join(ErrReportIncomplete, ctx.Err())
	}
	w := payments.ReportWindow{From: from, To: to, Page: payments.PageQuery{Count: 100}}
	seen := map[string]bool{}
	for {
		if ctx.Err() != nil {
			return fail("collection_canceled")
		}
		page, e := p.ListDisputes(ctx, w)
		if e != nil {
			return fail("provider_read_failed")
		}
		if !reportPage(w.Page, len(page.Items), page.Complete, page.HasMore, page.NextSkip) {
			return fail("pagination_incomplete")
		}
		for _, d := range page.Items {
			if !validReportDispute(d, merchant) {
				return fail("provider_evidence_invalid")
			}
			if seen[d.ID] {
				return fail("duplicate_provider_entity")
			}
			seen[d.ID] = true
			if !appendReport(&c, func() { c.Disputes = append(c.Disputes, d) }, func() { c.Disputes = c.Disputes[:len(c.Disputes)-1] }) {
				return fail("collection_budget_exceeded")
			}
			if ctx.Err() != nil {
				return fail("collection_canceled")
			}
			detail, e := p.FetchDispute(ctx, d.ID)
			if e != nil {
				return fail("provider_read_failed")
			}
			if !reflect.DeepEqual(d, detail) {
				return fail("provider_snapshot_conflict")
			}
		}
		if page.Complete {
			break
		}
		w.Page.Skip = page.NextSkip
	}
	w.Page.Skip = 0
	seen = map[string]bool{}
	for {
		if ctx.Err() != nil {
			return fail("collection_canceled")
		}
		page, e := p.ListSettlements(ctx, w)
		if e != nil {
			return fail("provider_read_failed")
		}
		if !reportPage(w.Page, len(page.Items), page.Complete, page.HasMore, page.NextSkip) {
			return fail("pagination_incomplete")
		}
		for _, s := range page.Items {
			if !validReportSettlement(s, merchant) {
				return fail("provider_evidence_invalid")
			}
			if seen[s.ID] {
				return fail("duplicate_provider_entity")
			}
			seen[s.ID] = true
			if !appendReport(&c, func() { c.Settlements = append(c.Settlements, s) }, func() { c.Settlements = c.Settlements[:len(c.Settlements)-1] }) {
				return fail("collection_budget_exceeded")
			}
			if ctx.Err() != nil {
				return fail("collection_canceled")
			}
			detail, e := p.FetchSettlement(ctx, s.ID)
			if e != nil {
				return fail("provider_read_failed")
			}
			if !reflect.DeepEqual(s, detail) {
				return fail("provider_snapshot_conflict")
			}
		}
		if page.Complete {
			break
		}
		w.Page.Skip = page.NextSkip
	}
	local, _ := time.Parse("2006-01-02", date)
	q := payments.SettlementReconQuery{Year: local.Year(), Month: int(local.Month()), Day: local.Day(), Page: payments.PageQuery{Count: 100}}
	for {
		if ctx.Err() != nil {
			return fail("collection_canceled")
		}
		page, e := p.ListSettlementRecon(ctx, q)
		if e != nil {
			return fail("provider_read_failed")
		}
		if !reportPage(q.Page, len(page.Items), page.Complete, page.HasMore, page.NextSkip) {
			return fail("pagination_incomplete")
		}
		for _, r := range page.Items {
			if !validReportRow(r, merchant) {
				return fail("provider_evidence_invalid")
			}
			if !appendReport(&c, func() { c.Rows = append(c.Rows, r) }, func() { c.Rows = c.Rows[:len(c.Rows)-1] }) {
				return fail("collection_budget_exceeded")
			}
		}
		if page.Complete {
			break
		}
		q.Page.Skip = page.NextSkip
	}
	if ctx.Err() != nil {
		return fail("collection_canceled")
	}
	c.Complete = true
	return c, nil
}

func reportPage(q payments.PageQuery, n int, complete, more bool, next int) bool {
	return n <= q.Count && complete != more && next == q.Skip+n && (complete || n > 0)
}
func appendReport(c *ReportCollection, appendItem, undo func()) bool {
	if len(c.Disputes)+len(c.Settlements)+len(c.Rows) >= reportItemLimit {
		return false
	}
	appendItem()
	raw, err := json.Marshal(c)
	// Leave space for the bounded failure exception before returning partial evidence.
	if err != nil || len(raw) > reportByteLimit-512 {
		undo()
		return false
	}
	return true
}
func reportText(s string, max int) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0) && utf8.RuneCountInString(s) <= max
}
func reportID(s, prefix string) bool {
	return strings.HasPrefix(s, prefix) && reportIdentifier.MatchString(s)
}
func validReportDispute(d payments.ProviderDispute, merchant string) bool {
	if d.ReasonDescription != nil && !reportText(*d.ReasonDescription, 4000) {
		return false
	}
	if e := d.Evidence; e != nil {
		if (e.AmountPaise != nil && (*e.AmountPaise < 0 || *e.AmountPaise > d.Total.AmountPaise)) || (e.Summary != nil && !reportText(*e.Summary, 1000)) || len(e.Documents) > 110 {
			return false
		}
		for _, group := range e.Documents {
			if !reportText(group.Kind, 200) || len(group.DocumentIDs) > 100 {
				return false
			}
			for _, id := range group.DocumentIDs {
				if !reportText(id, 200) || id == "" {
					return false
				}
			}
		}
	}
	return d.MerchantContext == merchant && reportID(d.ID, "disp_") && reportID(d.PaymentID, "pay_") && d.Total.AmountPaise > 0 && reportCurrency.MatchString(d.Total.Currency) && len(d.Total.Currency) == 3 && !d.CreatedAt.IsZero() && reportText(d.ReasonCode, 200) && d.ReasonCode != "" && slices.Contains([]string{"open", "under_review", "won", "lost", "closed"}, d.Status) && slices.Contains([]string{"fraud", "retrieval", "chargeback", "pre_arbitration", "arbitration"}, d.Phase) && (d.AmountDeductedPaise == nil || *d.AmountDeductedPaise >= 0)
}
func validReportSettlement(s payments.ProviderSettlement, merchant string) bool {
	return s.MerchantContext == merchant && reportID(s.ID, "setl_") && s.AmountPaise >= 0 && s.FeesPaise >= 0 && s.FeeTaxPaise >= 0 && !s.CreatedAt.IsZero() && s.Status != "" && reportText(s.Status, 40) && (s.UTR == nil || reportText(*s.UTR, 200))
}
func validReportRow(r payments.ProviderSettlementRecon, merchant string) bool {
	return r.MerchantContext == merchant && reportIdentifier.MatchString(r.EntityID) && r.Type != "" && reportText(r.Type, 100) && len(r.Currency) == 3 && reportCurrency.MatchString(r.Currency) && r.AmountPaise >= 0 && r.DebitPaise >= 0 && r.CreditPaise >= 0 && r.FeePaise >= 0 && r.FeeTaxPaise >= 0 && !r.CreatedAt.IsZero() && r.SourceSHA256 != ([32]byte{})
}

func ValidateReportCollection(c ReportCollection) error {
	from, to, err := ReportBounds(c.Date)
	if err != nil || !c.From.Equal(from) || !c.To.Equal(to) || c.ObservedAt.IsZero() || !reportText(c.MerchantContext, 200) || strings.TrimSpace(c.MerchantContext) == "" || len(c.Disputes)+len(c.Settlements)+len(c.Rows) > reportItemLimit || len(c.Exceptions) > 201 {
		return ErrValidation
	}
	window := false
	for _, e := range c.Exceptions {
		if !reportCode.MatchString(e.Code) {
			return ErrValidation
		}
		window = window || e.Code == "provider_window_unverified"
		if e.OrderID != nil {
			id, err := uuid.Parse(*e.OrderID)
			if err != nil || id == uuid.Nil || id.String() != *e.OrderID {
				return ErrValidation
			}
		}
		if e.ProviderID != nil && !reportText(*e.ProviderID, 200) {
			return ErrValidation
		}
	}
	if !window || (!c.Complete && len(c.Exceptions) < 2) {
		return ErrValidation
	}
	seen := map[string]bool{}
	for _, d := range c.Disputes {
		if !validReportDispute(d, c.MerchantContext) || seen[d.ID] {
			return ErrValidation
		}
		seen[d.ID] = true
	}
	seen = map[string]bool{}
	for _, s := range c.Settlements {
		if !validReportSettlement(s, c.MerchantContext) || seen[s.ID] {
			return ErrValidation
		}
		seen[s.ID] = true
	}
	for _, r := range c.Rows {
		if !validReportRow(r, c.MerchantContext) {
			return ErrValidation
		}
	}
	raw, err := json.Marshal(c)
	if err != nil || len(raw) > reportByteLimit {
		return ErrValidation
	}
	return nil
}
