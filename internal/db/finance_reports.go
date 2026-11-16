package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type reportRequest struct {
	ID, Actor, Merchant, Date, Issuer, Subject, Reset string
	Epoch                                             int64
}
type reportLocalBinding struct {
	DisputeID         string  `json:"dispute_id"`
	ProviderDisputeID string  `json:"provider_dispute_id"`
	OrderID           *string `json:"order_id"`
	PurchaseConsent   bool    `json:"purchase_consent"`
	SourceApplied     bool    `json:"source_applied"`
	Revision          uint64  `json:"revision"`
}
type reportFence struct {
	Epoch int64
	Hash  [32]byte
}
type reportQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Recompare the verified security snapshot under the guard after journal and lock waits.
func reportSecurityStamp(ctx context.Context, q reportQuerier) (reportFence, error) {
	var f reportFence
	var raw string
	var count int
	err := q.QueryRow(ctx, `SELECT (SELECT epoch FROM app.recovery_barrier WHERE singleton),coalesce(jsonb_agg(jsonb_build_array(id::text,kind,state,encode(intent_body,'hex'),encode(result_body,'hex')) ORDER BY id),'[]'::jsonb)::text,count(*) FROM (SELECT id,kind,state,intent_body,result_body FROM app.security_operations ORDER BY id LIMIT 501) AS bounded`).Scan(&f.Epoch, &raw, &count)
	if err == nil && count > 500 {
		return f, checkout.ErrRecovery
	}
	f.Hash = sha256.Sum256([]byte(raw))
	return f, err
}
func (s *PaymentStore) reportFence(ctx context.Context) (reportFence, error) {
	f, err := reportSecurityStamp(ctx, s.pool)
	if err != nil {
		return f, err
	}
	if err = s.accounts.CheckHistory(ctx); err != nil {
		return f, checkout.ErrRecovery
	}
	return f, nil
}
func checkReportFence(ctx context.Context, tx pgx.Tx, want reportFence) error {
	got, err := reportSecurityStamp(ctx, tx)
	if err != nil {
		return err
	}
	if got != want {
		return checkout.ErrRecovery
	}
	return nil
}
func (s *PaymentStore) reportActor(ctx context.Context, tx pgx.Tx, session identity.Session, write bool) (models.Account, error) {
	if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
		return models.Account{}, err
	}
	a, err := s.accounts.currentActor(ctx, tx, session, true)
	if err == nil && write && a.Role != "super_admin" {
		err = identity.ErrForbidden
	}
	return a, err
}
func loadReportRequest(ctx context.Context, tx pgx.Tx, id string) (reportRequest, error) {
	var r reportRequest
	err := tx.QueryRow(ctx, `SELECT id,actor_id,merchant_context,report_date::text,epoch,provider_issuer,provider_subject,password_reset FROM app.finance_report_requests WHERE id=$1`, id).Scan(&r.ID, &r.Actor, &r.Merchant, &r.Date, &r.Epoch, &r.Issuer, &r.Subject, &r.Reset)
	if errors.Is(err, pgx.ErrNoRows) {
		err = checkout.ErrNotFound
	}
	return r, err
}
func reportBackgroundActor(ctx context.Context, tx pgx.Tx, r reportRequest) error {
	if err := lockAnchors(ctx, tx, false, r.Actor); err != nil {
		return err
	}
	a, err := currentAccount(ctx, tx, r.Actor)
	if err != nil {
		return err
	}
	if a.Blocked || !a.EmailVerified || !a.ProfileComplete || a.Role != "super_admin" {
		return identity.ErrForbidden
	}
	var exists, blocked, pending bool
	var reset, issuer, subject string
	var checked *time.Time
	err = tx.QueryRow(ctx, `SELECT a.provider_issuer,a.provider_subject,a.security_pending IS NOT NULL,s.exists_at_provider,s.blocked,s.password_reset,s.checked_at FROM app.accounts a JOIN app.identity_security s ON s.issuer=a.provider_issuer AND s.subject=a.provider_subject WHERE a.id=$1`, r.Actor).Scan(&issuer, &subject, &pending, &exists, &blocked, &reset, &checked)
	if err != nil {
		return identity.ErrSecurityUnavailable
	}
	now := time.Now()
	if pending {
		return checkout.ErrRecovery
	}
	if checked == nil || checked.After(now) || now.Sub(*checked) >= identity.SecurityFreshness {
		return identity.ErrSecurityUnavailable
	}
	if issuer != r.Issuer || subject != r.Subject || reset != r.Reset || !exists || blocked {
		return identity.ErrForbidden
	}
	return nil
}
func confirmedReportOperation(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var state string
	var body []byte
	err := tx.QueryRow(ctx, "SELECT state,result_body FROM app.financial_operations WHERE id=$1", id).Scan(&state, &body)
	if err != nil {
		return false, err
	}
	if state != "confirmed" {
		return false, checkout.ErrPending
	}
	var result financialResult
	if json.Unmarshal(body, &result) != nil {
		return false, checkout.ErrRecovery
	}
	return result.Error == "", nil
}
func reportDateAvailable(ctx context.Context, tx pgx.Tx, merchant, date, id string) (bool, error) {
	var current string
	err := tx.QueryRow(ctx, `SELECT request_id FROM app.finance_report_dates WHERE merchant_context=$1 AND report_date=$2::date FOR UPDATE`, merchant, date).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if current == id {
		return true, nil
	}
	ok, err := confirmedReportOperation(ctx, tx, current)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	var status, last, change string
	err = tx.QueryRow(ctx, `SELECT status,last_operation_id,change_operation_id FROM app.finance_reports WHERE id=$1 FOR UPDATE`, current).Scan(&status, &last, &change)
	if err != nil {
		return false, err
	}
	ok, err = confirmedReportOperation(ctx, tx, last)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, nil
	}
	if last != change {
		return false, checkout.ErrRecovery
	}
	return status == "held", nil
}
func (s *PaymentStore) reportOperation(ctx context.Context, session identity.Session, id string) (finance.Operation, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Operation, error) {
		out := finance.Operation{OperationID: id, Status: "pending"}
		if _, err := s.reportActor(ctx, tx, session, false); err != nil {
			return out, err
		}
		var state string
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT r.resource_kind,r.resource_id,o.state,o.result_body FROM app.finance_operation_resources r JOIN app.financial_operations o ON o.id=r.operation_id WHERE r.operation_id=$1 AND ((r.resource_kind='reconciliation' AND EXISTS(SELECT 1 FROM app.finance_report_requests q WHERE q.id=r.resource_id AND q.merchant_context=$2)) OR (r.resource_kind='dispute' AND EXISTS(SELECT 1 FROM app.finance_disputes d WHERE d.id=r.resource_id AND d.merchant_context=$2)))`, id, s.options.MerchantContext).Scan(&out.ResourceKind, &out.ResourceID, &state, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			err = checkout.ErrNotFound
		}
		if err != nil {
			return out, err
		}
		if state == "confirmed" {
			var v financialResult
			if json.Unmarshal(raw, &v) != nil {
				return out, checkout.ErrRecovery
			}
			out.Status = "confirmed"
			if v.Error != "" {
				out.Status = "rejected"
				out.ErrorCode = &v.Error
			}
		}
		_, err = s.reportActor(ctx, tx, session, false)
		return out, err
	})
}
func (s *PaymentStore) RequestReconciliation(ctx context.Context, session identity.Session, id string, in finance.ReconciliationRequest) (finance.Operation, error) {
	if !canonicalID(id) {
		return finance.Operation{}, checkout.ErrValidation
	}
	if _, _, err := finance.ReportBounds(in.Date); err != nil {
		return finance.Operation{}, err
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.Operation{}, err
	}
	if err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.reportActor(ctx, tx, session, true)
		return err
	}); err != nil {
		return finance.Operation{}, err
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return err
		}
		if _, err := s.reportActor(ctx, tx, session, true); err != nil {
			return err
		}
		available, err := reportDateAvailable(ctx, tx, s.options.MerchantContext, in.Date, id)
		if err != nil {
			return err
		}
		if !available {
			return checkout.ErrConflict
		}
		var issuer, subject, reset string
		if err = tx.QueryRow(ctx, `SELECT a.provider_issuer,a.provider_subject,s.password_reset FROM app.accounts a JOIN app.identity_security s ON s.issuer=a.provider_issuer AND s.subject=a.provider_subject WHERE a.id=$1`, session.Account.ID).Scan(&issuer, &subject, &reset); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.finance_report_requests(id,actor_id,merchant_context,report_date,epoch,provider_issuer,provider_subject,password_reset) VALUES($1,$2,$3,$4::date,$5,$6,$7,$8)`, id, session.Account.ID, s.options.MerchantContext, in.Date, fence.Epoch, issuer, subject, reset); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'reconciliation',$1)`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.finance_report_dates(merchant_context,report_date,request_id) VALUES($1,$2::date,$3) ON CONFLICT(merchant_context,report_date) DO UPDATE SET request_id=excluded.request_id`, s.options.MerchantContext, in.Date, id)
		return err
	}
	payload := struct {
		Date            string `json:"date"`
		MerchantContext string `json:"merchant_context"`
	}{in.Date, s.options.MerchantContext}
	_, opErr := s.critical(ctx, id, "report_request", session.Account.ID, "", payload, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return nil, err
		}
		if _, err := s.reportActor(ctx, tx, session, true); err != nil {
			return nil, err
		}
		var current bool
		if err := tx.QueryRow(ctx, `SELECT request_id=$3 FROM app.finance_report_dates WHERE merchant_context=$1 AND report_date=$2::date FOR UPDATE`, s.options.MerchantContext, in.Date, id).Scan(&current); err != nil {
			return nil, err
		}
		if !current {
			return nil, checkout.ErrConflict
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_reports(id,status,change_operation_id,last_operation_id) VALUES($1,'pending',$1,$1)`, id); err != nil {
			return nil, err
		}
		audit, err := reportAudit(ctx, tx, session.Account.ID, id, id, "report_request", 1, "")
		if err == nil {
			_, err = s.reportActor(ctx, tx, session, true)
		}
		return map[string]any{"report_id": id, "date": in.Date, "audit_id": audit}, err
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	out, err := s.reportOperation(ctx, session, id)
	if err != nil {
		return out, err
	}
	return out, opErr
}
func reportAudit(ctx context.Context, tx pgx.Tx, actor, resource, op, kind string, revision uint64, reason string) (string, error) {
	id := uuid.NewString()
	_, err := tx.Exec(ctx, `INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, actor, kind, resource, revision, op, reason)
	return id, err
}
func (s *PaymentStore) PendingReconciliations(ctx context.Context, limit int) ([]string, error) {
	if limit < 1 || limit > 100 {
		return nil, checkout.ErrValidation
	}
	rows, err := s.pool.Query(ctx, `SELECT r.id::text FROM app.finance_reports r JOIN app.finance_report_requests q ON q.id=r.id JOIN app.finance_report_dates d ON d.request_id=r.id JOIN app.financial_operations f ON f.id=q.id JOIN app.financial_operations l ON l.id=r.last_operation_id WHERE q.merchant_context=$1 AND r.status='pending' AND f.state='confirmed' AND l.state='confirmed' AND r.last_operation_id=r.change_operation_id ORDER BY r.id LIMIT $2`, s.options.MerchantContext, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
func reportPending(ctx context.Context, tx pgx.Tx, r reportRequest, op string) error {
	var current bool
	var status, last, change string
	err := tx.QueryRow(ctx, `SELECT d.request_id=r.id,r.status,r.last_operation_id,r.change_operation_id FROM app.finance_reports r JOIN app.finance_report_requests q ON q.id=r.id JOIN app.finance_report_dates d ON d.merchant_context=q.merchant_context AND d.report_date=q.report_date WHERE r.id=$1 FOR UPDATE OF d,r`, r.ID).Scan(&current, &status, &last, &change)
	if errors.Is(err, pgx.ErrNoRows) {
		return checkout.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !current || status != "pending" {
		return checkout.ErrConflict
	}
	ok, err := confirmedReportOperation(ctx, tx, change)
	if err != nil {
		return err
	}
	if !ok {
		return checkout.ErrConflict
	}
	if last != change && last != op {
		return checkout.ErrPending
	}
	return nil
}
func (s *PaymentStore) LoadReconciliationWork(ctx context.Context, id string) (finance.ReportWork, error) {
	if !canonicalID(id) {
		return finance.ReportWork{}, checkout.ErrValidation
	}
	fence, err := s.reportFence(ctx)
	if err != nil {
		return finance.ReportWork{}, err
	}
	history, err := s.verifiedHistory(ctx)
	if err != nil {
		return finance.ReportWork{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.ReportWork, error) {
		var out finance.ReportWork
		epoch, revision, err := s.lock(ctx, tx)
		if err != nil {
			return out, err
		}
		if epoch != history.Epoch || revision != history.Revision {
			return out, checkout.ErrRecovery
		}
		if err = checkReportFence(ctx, tx, fence); err != nil {
			return out, err
		}
		r, err := loadReportRequest(ctx, tx, id)
		if err != nil {
			return out, err
		}
		if r.Merchant != s.options.MerchantContext || r.Epoch != epoch {
			return out, checkout.ErrRecovery
		}
		if err = reportBackgroundActor(ctx, tx, r); err != nil {
			return out, err
		}
		if err = reportPending(ctx, tx, r, ""); err != nil {
			return out, err
		}
		if err = reportBackgroundActor(ctx, tx, r); err != nil {
			return out, err
		}
		return finance.ReportWork{ID: r.ID, Date: r.Date, MerchantContext: r.Merchant}, nil
	})
}
func (s *PaymentStore) RecordReconciliation(ctx context.Context, id string, c finance.ReportCollection) error {
	if !canonicalID(id) || finance.ValidateReportCollection(c) != nil || c.MerchantContext != s.options.MerchantContext {
		return checkout.ErrValidation
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(raw)
	op := uuid.NewSHA1(uuid.NameSpaceOID, []byte("finance-report-result:v1|"+c.MerchantContext+"|"+id+"|"+hex.EncodeToString(digest[:]))).String()
	fence, err := s.reportFence(ctx)
	if err != nil {
		return err
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (reportRequest, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return reportRequest{}, err
		}
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return reportRequest{}, err
		}
		r, err := loadReportRequest(ctx, tx, id)
		if err != nil {
			return r, err
		}
		if r.Merchant != c.MerchantContext || r.Date != c.Date || r.Epoch != fence.Epoch {
			return r, checkout.ErrConflict
		}
		return r, reportBackgroundActor(ctx, tx, r)
	})
	if err != nil {
		return err
	}
	check := func(ctx context.Context, tx pgx.Tx) error {
		if err := checkReportFence(ctx, tx, fence); err != nil {
			return err
		}
		if err := reportBackgroundActor(ctx, tx, r); err != nil {
			return err
		}
		return reportPending(ctx, tx, r, op)
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := check(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'reconciliation',$2)`, op, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app.finance_reports SET last_operation_id=$2 WHERE id=$1`, id, op)
		return err
	}
	_, err = s.critical(ctx, op, "report_result", r.Actor, "", c, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := check(ctx, tx); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_report_observations(id,request_id,collection,collection_hash,observed_at,locally_complete) VALUES($1,$2,$3,$4,$5,$6)`, op, id, raw, digest[:], c.ObservedAt, c.Complete); err != nil {
			return nil, err
		}
		for i, row := range c.Rows {
			data, err := json.Marshal(row)
			if err != nil {
				return nil, err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO app.finance_report_rows(observation_id,ordinal,entity_id,source_hash,source) VALUES($1,$2,$3,$4,$5)`, op, i, row.EntityID, row.SourceSHA256[:], data); err != nil {
				return nil, err
			}
		}
		exceptions := append([]finance.ReportException{}, c.Exceptions...)
		bindings := []reportLocalBinding{}
		for _, d := range c.Disputes {
			reason, err := s.projectDispute(ctx, tx, op, c.ObservedAt, d)
			if err != nil {
				return nil, err
			}
			if reason != "" {
				provider := d.ID
				exceptions = append(exceptions, finance.ReportException{Code: reason, ProviderID: &provider})
			}
			var binding reportLocalBinding
			if err = tx.QueryRow(ctx, `SELECT id,provider_id,order_id,purchase_consent,observation_id=$3,revision FROM app.finance_disputes WHERE merchant_context=$1 AND provider_id=$2`, d.MerchantContext, d.ID, op).Scan(&binding.DisputeID, &binding.ProviderDisputeID, &binding.OrderID, &binding.PurchaseConsent, &binding.SourceApplied, &binding.Revision); err != nil {
				return nil, err
			}
			bindings = append(bindings, binding)
		}
		for _, v := range c.Settlements {
			data, err := json.Marshal(v)
			if err != nil {
				return nil, err
			}
			sid := uuid.NewSHA1(uuid.NameSpaceOID, []byte("finance-settlement:v1|"+v.MerchantContext+"|"+v.ID)).String()
			_, err = tx.Exec(ctx, `INSERT INTO app.finance_settlements(id,merchant_context,provider_id,observation_id,provider_snapshot,observed_at) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(merchant_context,provider_id) DO UPDATE SET observation_id=excluded.observation_id,provider_snapshot=excluded.provider_snapshot,observed_at=excluded.observed_at WHERE app.finance_settlements.observed_at<=excluded.observed_at`, sid, v.MerchantContext, v.ID, op, data, c.ObservedAt)
			if err != nil {
				return nil, err
			}
		}
		encoded, err := json.Marshal(exceptions)
		if err != nil {
			return nil, err
		}
		var revision uint64
		if err = tx.QueryRow(ctx, `UPDATE app.finance_reports SET status='held',observed_at=$3,exceptions=$4::jsonb,revision=revision+1,change_operation_id=$2 WHERE id=$1 RETURNING revision`, id, op, c.ObservedAt, string(encoded)).Scan(&revision); err != nil {
			return nil, err
		}
		if err = reportBackgroundActor(ctx, tx, r); err != nil {
			return nil, err
		}
		audit, err := reportAudit(ctx, tx, r.Actor, id, op, "report_result", revision, "")
		if err == nil {
			err = reportBackgroundActor(ctx, tx, r)
		}
		return map[string]any{"report_id": id, "source_sha256": hex.EncodeToString(digest[:]), "revision": revision, "exceptions": exceptions, "bindings": bindings, "audit_id": audit}, err
	})
	return err
}
func (s *PaymentStore) projectDispute(ctx context.Context, tx pgx.Tx, op string, at time.Time, d payments.ProviderDispute) (string, error) {
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("finance-dispute:v1|"+d.MerchantContext+"|"+d.ID)).String()
	var previous []byte
	var last, change string
	err := tx.QueryRow(ctx, `SELECT provider_snapshot,last_operation_id,change_operation_id FROM app.finance_disputes WHERE id=$1 FOR UPDATE`, id).Scan(&previous, &last, &change)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if err == nil {
		for _, p := range []string{last, change} {
			ok, e := confirmedReportOperation(ctx, tx, p)
			if e != nil {
				return "", e
			}
			if !ok {
				return "projection_predecessor_rejected", nil
			}
		}
		var old payments.ProviderDispute
		if json.Unmarshal(previous, &old) != nil {
			return "", checkout.ErrRecovery
		}
		if old.PaymentID != d.PaymentID || old.Total != d.Total || !old.CreatedAt.Equal(d.CreatedAt) {
			return "provider_entity_conflict", nil
		}
	}
	order, consent, reason, err := s.reportOrderBinding(ctx, tx, d)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.finance_disputes(id,merchant_context,provider_id,observation_id,provider_snapshot,order_id,purchase_consent,observed_at,change_operation_id,last_operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$4,$4) ON CONFLICT(merchant_context,provider_id) DO UPDATE SET observation_id=excluded.observation_id,provider_snapshot=excluded.provider_snapshot,order_id=excluded.order_id,purchase_consent=excluded.purchase_consent,observed_at=excluded.observed_at,revision=app.finance_disputes.revision+1,change_operation_id=excluded.change_operation_id,last_operation_id=excluded.last_operation_id WHERE app.finance_disputes.observed_at<=excluded.observed_at`, id, d.MerchantContext, d.ID, op, data, order, consent, at)
	return reason, err
}
func (s *PaymentStore) reportOrderBinding(ctx context.Context, tx pgx.Tx, d payments.ProviderDispute) (*string, bool, string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT p.order_id::text FROM app.payment_observations p JOIN app.financial_operations f ON f.id=p.id WHERE p.merchant_context=$1 AND p.payment_id=$2 AND f.state='confirmed' LIMIT 2`, d.MerchantContext, d.PaymentID)
	if err != nil {
		return nil, false, "", err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, "", err
	}
	if len(ids) == 0 {
		return nil, false, "payment_binding_unresolved", nil
	}
	if len(ids) != 1 {
		return nil, false, "payment_binding_conflict", nil
	}
	o, err := loadOrder(ctx, tx, ids[0], false)
	if err != nil {
		return nil, false, "", err
	}
	if !o.Confirmed || o.Snapshot.MerchantContext != d.MerchantContext || !o.State.Financial.Captured || o.State.Financial.CapturedPaymentID != d.PaymentID || o.State.Financial.CapturedTotal.Currency != d.Total.Currency || d.Total.AmountPaise > o.State.Financial.CapturedTotal.AmountPaise {
		return nil, false, "payment_binding_unresolved", nil
	}
	var body []byte
	var confirmed bool
	if err = tx.QueryRow(ctx, `SELECT intent_body,state='confirmed' FROM app.financial_operations WHERE id=$1`, ids[0]).Scan(&body, &confirmed); err != nil {
		return nil, false, "", err
	}
	var intent struct {
		Request checkout.CreateRequest `json:"request"`
	}
	consent := confirmed && json.Unmarshal(body, &intent) == nil && intent.Request.AcceptTerms && intent.Request.QuoteID == o.Order.Quote.ID
	return &ids[0], consent, "", nil
}
