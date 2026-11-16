package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/csvexport"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) ExportRows(ctx context.Context, work finance.ExportWork) ([]string, [][]csvexport.Cell, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	from, to, err := finance.ValidateExportRequest(work.Request)
	if err != nil || !canonicalID(work.ID) || work.OperationID != work.ID || !canonicalID(work.ActorID) || !work.From.Equal(from) || !work.To.Equal(to) || work.CreatedAt.IsZero() {
		return nil, nil, checkout.ErrValidation
	}
	if s == nil || s.accounts == nil || s.journal == nil {
		return nil, nil, checkout.ErrRecovery
	}
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("verify export security: %w", err)
	}
	history, err := s.verifiedHistory(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("verify export finance: %w", err)
	}
	result, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (exportRowsResult, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return exportRowsResult{}, err
		}
		current, err := financialReadCurrent(ctx, tx, history, true)
		if err != nil {
			return exportRowsResult{}, err
		}
		if !current {
			return exportRowsResult{}, checkout.ErrRecovery
		}
		v, err := loadExport(ctx, tx, work.ID)
		if err != nil {
			return exportRowsResult{}, err
		}
		c := v.created
		if !v.confirmed || v.lastID != work.ID || (v.status != "queued" && v.status != "running") || c.ID != work.ID || c.ActorID != work.ActorID || c.Request != work.Request || !c.From.Equal(work.From) || !c.To.Equal(work.To) || !c.CreatedAt.Equal(work.CreatedAt) {
			return exportRowsResult{}, checkout.ErrConflict
		}
		if err := requireCurrentExport(ctx, tx, work.ID, work.ActorID, work.Request); err != nil {
			return exportRowsResult{}, err
		}
		if err := s.exportWorkAuthority(ctx, tx, c, proof); err != nil {
			return exportRowsResult{}, err
		}
		out, err := s.exportObservationRows(ctx, tx, work)
		if err != nil {
			return exportRowsResult{}, err
		}
		current, err = financialReadCurrent(ctx, tx, history, true)
		if err != nil {
			return exportRowsResult{}, err
		}
		if !current {
			return exportRowsResult{}, checkout.ErrRecovery
		}
		if err := requireCurrentExport(ctx, tx, work.ID, work.ActorID, work.Request); err != nil {
			return exportRowsResult{}, err
		}
		if err := s.exportWorkAuthority(ctx, tx, c, proof); err != nil {
			return exportRowsResult{}, err
		}
		return out, ctx.Err()
	})
	if err != nil {
		return nil, nil, fmt.Errorf("project export observations: %w", err)
	}
	return result.headers, result.rows, nil
}

type exportRowsResult struct {
	headers []string
	rows    [][]csvexport.Cell
}
type exportObservationSource struct {
	id, order, payment, kind, operationOrder, actor           string
	quoteID, student, batch, merchant, providerOrder, receipt string
	course, quoteBatch, quoteStudent, quoteMerchant           string
	at                                                        time.Time
	raw, result, snapshot, hash                               []byte
}

func (s *PaymentStore) exportObservationRows(ctx context.Context, tx pgx.Tx, w finance.ExportWork) (exportRowsResult, error) {
	columns := "observation_id,observed_at,order_id,course_id,batch_id,provider_order_id,provider_payment_id,status,currency,amount_paise,refunded_paise,captured"
	if w.Request.Dataset == "refunds" {
		columns = "observation_id,observed_at,order_id,course_id,batch_id,provider_payment_id,provider_refund_id,status,currency,amount_paise,provider_created_at,refund_list_complete"
	}
	out := exportRowsResult{headers: strings.Split(columns, ","), rows: [][]csvexport.Cell{}}
	query := `SELECT p.id,p.order_id,p.payment_id,p.observed_at,p.observation,f.kind,coalesce(f.order_id::text,''),coalesce(f.actor_id::text,''),f.result_body,
c.quote_id,c.student_id,c.batch_id,c.merchant_context,coalesce(c.provider_order_id,''),c.receipt,
q.course_id,q.batch_id,q.student_id,q.merchant_context,q.snapshot,q.snapshot_hash
FROM app.payment_observations p JOIN app.financial_operations f ON f.id=p.id
JOIN app.checkout_orders c ON c.id=p.order_id JOIN app.payment_quotes q ON q.id=c.quote_id
WHERE p.merchant_context=$1 AND f.state='confirmed' AND p.observed_at>=$2 AND p.observed_at<$3 AND p.observed_at<=$4`
	args := []any{s.options.MerchantContext, w.From, w.To, w.CreatedAt}
	switch w.Request.Scope.Kind {
	case "course":
		query += " AND q.course_id=$5"
		args = append(args, w.Request.Scope.ID)
	case "batch":
		query += " AND q.batch_id=$5"
		args = append(args, w.Request.Scope.ID)
	}
	query += " ORDER BY p.observed_at,p.id LIMIT 10001"
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return exportRowsResult{}, err
	}
	defer rows.Close()
	count, remaining := 0, finance.ExportMaxBytes
	for _, h := range out.headers {
		if len(h) > remaining {
			return exportRowsResult{}, csvexport.ErrLimit
		}
		remaining -= len(h)
	}
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return exportRowsResult{}, err
		}
		count++
		if count > finance.ExportMaxRows {
			return exportRowsResult{}, csvexport.ErrLimit
		}
		var r exportObservationSource
		if err := rows.Scan(&r.id, &r.order, &r.payment, &r.at, &r.raw, &r.kind, &r.operationOrder, &r.actor, &r.result, &r.quoteID, &r.student, &r.batch, &r.merchant, &r.providerOrder, &r.receipt, &r.course, &r.quoteBatch, &r.quoteStudent, &r.quoteMerchant, &r.snapshot, &r.hash); err != nil {
			return exportRowsResult{}, err
		}
		if len(r.raw) > 96<<10 || len(r.raw) > remaining {
			return exportRowsResult{}, csvexport.ErrLimit
		}
		remaining -= len(r.raw)
		observation, err := r.validate(s.options.MerchantContext)
		if err != nil {
			return exportRowsResult{}, err
		}
		base := []csvexport.Cell{exportText(r.id), exportText(r.at.UTC().Format(time.RFC3339Nano)), exportText(r.order), exportText(r.course), exportText(r.batch)}
		appendRow := func(cells []csvexport.Cell) error {
			if len(out.rows) >= finance.ExportMaxRows {
				return csvexport.ErrLimit
			}
			for _, cell := range cells {
				if !utf8.ValidString(cell.Value) || strings.ContainsRune(cell.Value, 0) {
					return checkout.ErrRecovery
				}
				if len(cell.Value) > 16384 || len(cell.Value) > remaining {
					return csvexport.ErrLimit
				}
				remaining -= len(cell.Value)
			}
			out.rows = append(out.rows, cells)
			return nil
		}
		if w.Request.Dataset == "payments" {
			p := observation.Payment
			if err := appendRow(append(base, exportText(p.OrderID), exportText(p.ID), exportText(p.Status), exportText(p.Total.Currency), exportNumber(p.Total.AmountPaise), exportNumber(p.AmountRefundedPaise), exportText(strconv.FormatBool(p.Captured)))); err != nil {
				return exportRowsResult{}, err
			}
		} else {
			slices.SortFunc(observation.Refunds, func(a, b payments.ProviderRefund) int { return strings.Compare(a.ID, b.ID) })
			for _, refund := range observation.Refunds {
				cells := append(slices.Clone(base), exportText(refund.PaymentID), exportText(refund.ID), exportText(refund.Status), exportText(refund.Total.Currency), exportNumber(refund.Total.AmountPaise), exportText(refund.CreatedAt.UTC().Format(time.RFC3339Nano)), exportText(strconv.FormatBool(observation.RefundsComplete)))
				if err := appendRow(cells); err != nil {
					return exportRowsResult{}, err
				}
			}
		}
	}
	return out, rows.Err()
}

func (r exportObservationSource) validate(merchant string) (payments.VerifiedObservation, error) {
	invalid := func() (payments.VerifiedObservation, error) {
		return payments.VerifiedObservation{}, checkout.ErrRecovery
	}
	if r.kind != "payment_observe" || r.operationOrder != r.order || r.actor != r.student || r.student != r.quoteStudent || r.batch != r.quoteBatch || r.merchant != merchant || r.quoteMerchant != merchant || r.at.IsZero() || !canonicalID(r.id) || !canonicalID(r.order) || !canonicalID(r.course) || !canonicalID(r.batch) {
		return invalid()
	}
	var receipt financialResult
	var data struct {
		Observation json.RawMessage `json:"observation"`
		Quote       json.RawMessage `json:"quote"`
		Hash        string          `json:"snapshot_hash"`
	}
	var snapshot checkout.QuoteSnapshot
	var observation payments.VerifiedObservation
	if json.Unmarshal(r.result, &receipt) != nil || receipt.Error != "" || json.Unmarshal(receipt.Data, &data) != nil || json.Unmarshal(r.snapshot, &snapshot) != nil || json.Unmarshal(r.raw, &observation) != nil {
		return invalid()
	}
	canonical, err := json.Marshal(observation)
	digest := sha256.Sum256(r.snapshot)
	q := snapshot.Quote
	if err != nil || !bytes.Equal(canonical, r.raw) || !bytes.Equal(data.Observation, r.raw) || !bytes.Equal(data.Quote, r.snapshot) || !bytes.Equal(digest[:], r.hash) || data.Hash != hex.EncodeToString(r.hash) || q.ID != r.quoteID || q.StudentID != r.student || q.CourseID != r.course || q.BatchID != r.batch || snapshot.MerchantContext != merchant {
		return invalid()
	}
	o, p := observation.Order, observation.Payment
	if !exportProviderID(o.ID, "order_") || o.ID != r.providerOrder || p.OrderID != o.ID || !exportProviderID(p.ID, "pay_") || p.ID != r.payment || o.MerchantContext != merchant || p.MerchantContext != merchant || o.Receipt != r.receipt || !exportMoney(o.Total) || !exportMoney(p.Total) || !exportProviderTime(o.CreatedAt) || !exportProviderTime(p.CreatedAt) || o.AmountPaidPaise < 0 || o.AmountDuePaise < 0 || o.Attempts < 0 || p.AmountRefundedPaise < 0 || p.AmountRefundedPaise > p.Total.AmountPaise || !slices.Contains([]string{"created", "attempted", "paid"}, o.Status) || !slices.Contains([]string{"created", "authorized", "captured", "refunded", "failed"}, p.Status) || !slices.Contains([]string{"", "partial", "full"}, p.RefundStatus) || (p.Status == "captured" || p.Status == "refunded") != p.Captured || len(observation.Refunds) > 100 {
		return invalid()
	}
	seen := map[string]bool{}
	for _, refund := range observation.Refunds {
		if !exportProviderID(refund.ID, "rfnd_") || refund.PaymentID != p.ID || seen[refund.ID] || !exportMoney(refund.Total) || !exportProviderTime(refund.CreatedAt) || !slices.Contains([]string{"pending", "processed", "failed"}, refund.Status) {
			return invalid()
		}
		seen[refund.ID] = true
	}
	return observation, nil
}

var exportProviderIdentifier = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

func exportProviderID(id, prefix string) bool {
	return len(id) > len(prefix) && len(id) <= 100 && strings.HasPrefix(id, prefix) && exportProviderIdentifier.MatchString(id)
}
func exportMoney(m payments.Money) bool {
	return m.Currency == "INR" && m.AmountPaise >= 1 && m.AmountPaise <= 9000000000000000
}
func exportProviderTime(t time.Time) bool { return !t.IsZero() && t.Unix() > 0 && t.Year() <= 9999 }
func exportText(s string) csvexport.Cell  { return csvexport.Cell{Kind: csvexport.Text, Value: s} }
func exportNumber(n int64) csvexport.Cell {
	return csvexport.Cell{Kind: csvexport.Integer, Value: strconv.FormatInt(n, 10)}
}
