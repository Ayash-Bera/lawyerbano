package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/workbookinvoice"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type AssessmentInvoiceOptions struct {
	ImageID, ManifestSHA256, AppOrigin string
	DeliveryEnabled                    bool
}

func (s *AssessmentStore) SetInvoiceOptions(o AssessmentInvoiceOptions) { s.invoices = &o }

type assessmentBilling struct {
	OrderID, AccountID, ImageID, ManifestSHA256, AppOrigin string
	Approval                                               assessments.BillingApproval
}
type assessmentDocument struct {
	OrderID, AccountID, ImageID, ManifestSHA256, AppOrigin string
	Snapshot                                               finance.DocumentSnapshot
}
type assessmentDocumentResult struct {
	DocumentID string
	Result     finance.DocumentResult
}

func (s *AssessmentStore) billingAt(ctx context.Context, tx pgx.Tx, order string) (assessmentBilling, error) {
	var b assessmentBilling
	var raw []byte
	var op string
	err := tx.QueryRow(ctx, "SELECT body,operation_id FROM app.assessment_billing WHERE order_id=$1", order).Scan(&raw, &op)
	if errors.Is(err, pgx.ErrNoRows) {
		var retained bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.financial_operations WHERE order_id=$1 AND kind='assessment_billing' AND state='confirmed' AND coalesce(convert_from(result_body,'UTF8')::jsonb->>'error','')='')`, order).Scan(&retained); err != nil {
			return b, err
		}
		if retained {
			return b, checkout.ErrRecovery
		}
		return b, assessments.ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if json.Unmarshal(raw, &b) != nil || b.OrderID != order || !canonicalID(b.AccountID) {
		return b, checkout.ErrRecovery
	}
	return b, assessmentReceipt(ctx, tx, op, "assessment_billing", b)
}
func (s *AssessmentStore) ApproveBilling(ctx context.Context, session identity.Session, order, key string, in assessments.BillingApproval) error {
	if !canonicalID(order) || !canonicalID(key) || !canonicalID(in.InvoiceSeriesID) || !canonicalID(in.CreditSeriesID) || in.InvoiceSeriesID == in.CreditSeriesID || finance.ValidateDocumentContent(in.Content) != nil {
		return assessments.ErrValidation
	}
	if s.invoices == nil || s.invoices.ImageID == "" || s.invoices.ManifestSHA256 == "" || s.invoices.AppOrigin == "" {
		return assessments.ErrUnavailable
	}
	_, err := s.change(ctx, session, key, "assessment_billing", order, in, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, e := s.orderAt(ctx, tx, order)
		if e != nil {
			return nil, e
		}
		if o.State.Status != "paid" || o.View.Status != "paid" || o.CapturedAt.IsZero() {
			return nil, assessments.ErrAccess
		}
		if in.Profile.Nonproduction != o.Created.Choice.Nonproduction || s.production && in.Profile.Nonproduction {
			return nil, assessments.ErrValidation
		}
		if _, e = s.billingAt(ctx, tx, order); e == nil {
			return nil, assessments.ErrConflict
		} else if !errors.Is(e, assessments.ErrNotFound) {
			return nil, e
		}
		amounts := []int64{}
		titles := []string{}
		for _, item := range o.Created.Choice.Items {
			amounts = append(amounts, item.AmountPaise)
			titles = append(titles, item.Title)
		}
		if o.Created.Choice.Commercial != nil {
			for _, r := range o.Created.Choice.Commercial.Resources {
				amounts = append(amounts, r.AmountPaise)
				titles = append(titles, r.Title)
			}
		}
		if len(in.Content.Lines) != len(amounts) {
			return nil, assessments.ErrValidation
		}
		for i, line := range in.Content.Lines {
			if line.TotalPaise != amounts[i] || line.Description != titles[i] || line.QuantityDisplay != "1" || line.UnitPricePaise != line.NetPaise {
				return nil, assessments.ErrValidation
			}
		}
		var name string
		if e = tx.QueryRow(ctx, "SELECT name FROM app.accounts WHERE id=$1", o.Created.AccountID).Scan(&name); e != nil {
			return nil, e
		}
		if in.Content.Buyer.Name != name {
			return nil, assessments.ErrValidation
		}
		for kind, id := range map[string]string{"invoice": in.InvoiceSeriesID, "credit_note": in.CreditSeriesID} {
			if _, e = assessmentSeries(ctx, tx, id, o.Created.Merchant, kind, false); e != nil {
				return nil, e
			}
		}
		paid := workbookinvoice.PaidSnapshot{OrderID: order, AccountID: o.Created.AccountID, PaymentID: o.State.PaymentID, CapturedAt: o.CapturedAt, Nonproduction: o.Created.Choice.Nonproduction, Content: in.Content, TotalPaise: o.Created.Choice.TotalPaise, Currency: o.Created.Choice.Currency}
		if _, e = workbookinvoice.Build(paid, in.Profile, workbookinvoice.Identity{DocumentID: uuid.NewString(), Number: "validation", FinancialPeriod: "validation", IssuedAt: o.View.ServerNow}); e != nil {
			return nil, assessments.ErrValidation
		}
		b := assessmentBilling{OrderID: order, AccountID: o.Created.AccountID, ImageID: s.invoices.ImageID, ManifestSHA256: s.invoices.ManifestSHA256, AppOrigin: s.invoices.AppOrigin, Approval: in}
		_, e = tx.Exec(ctx, `INSERT INTO app.assessment_billing(order_id,operation_id,invoice_series_id,credit_series_id,body) VALUES($1,$2,$3,$4,$5)`, order, key, in.InvoiceSeriesID, in.CreditSeriesID, assessmentText(b))
		return b, e
	})
	if err != nil {
		return err
	}
	return s.EnsureAssessmentDocuments(ctx, order)
}

func assessmentSeries(ctx context.Context, tx pgx.Tx, id, merchant, kind string, allocate bool) (workbookinvoice.Identity, error) {
	var out workbookinvoice.Identity
	var actual, actualKind, prefix string
	var width int
	var next int64
	var from, until, now time.Time
	err := tx.QueryRow(ctx, `SELECT merchant_context,kind,financial_period,prefix,padding_width,next_sequence,valid_from,valid_until,clock_timestamp() FROM app.document_series WHERE id=$1 FOR UPDATE`, id).Scan(&actual, &actualKind, &out.FinancialPeriod, &prefix, &width, &next, &from, &until, &now)
	if err != nil {
		return out, assessmentMissing(err)
	}
	if actual != merchant || actualKind != kind || now.Before(from) || !now.Before(until) || next < 1 || next == math.MaxInt64 || width < 1 || width > 19 {
		return out, assessments.ErrUnavailable
	}
	out.Number = fmt.Sprintf("%s%0*d", prefix, width, next)
	out.IssuedAt = now.UTC()
	if len(out.Number) > 80 {
		return out, assessments.ErrUnavailable
	}
	if allocate {
		_, err = tx.Exec(ctx, "UPDATE app.document_series SET next_sequence=next_sequence+1 WHERE id=$1", id)
	}
	return out, err
}

func (s *AssessmentStore) documentAt(ctx context.Context, tx pgx.Tx, id string) (assessmentDocument, error) {
	var d assessmentDocument
	var raw []byte
	var order, kind string
	err := tx.QueryRow(ctx, "SELECT order_id,kind,body FROM app.assessment_documents WHERE id=$1", id).Scan(&order, &kind, &raw)
	if err != nil {
		return d, assessmentMissing(err)
	}
	if json.Unmarshal(raw, &d) != nil || d.OrderID != order || d.Snapshot.DocumentID != id || d.Snapshot.Kind != kind || finance.ValidateDocumentSnapshot(d.Snapshot) != nil {
		return d, checkout.ErrRecovery
	}
	if err = assessmentReceipt(ctx, tx, id, "assessment_document", d); err != nil {
		return d, err
	}
	b, err := s.billingAt(ctx, tx, order)
	if err != nil {
		return d, err
	}
	if d.AccountID != b.AccountID || d.ImageID != b.ImageID || d.ManifestSHA256 != b.ManifestSHA256 || d.AppOrigin != b.AppOrigin {
		return d, checkout.ErrRecovery
	}
	o, err := s.orderAt(ctx, tx, order)
	if err != nil {
		return d, err
	}
	if !o.WasPaid || o.Created.AccountID != d.AccountID {
		return d, checkout.ErrRecovery
	}
	return d, nil
}

func (s *AssessmentStore) EnsureAssessmentDocuments(ctx context.Context, order string) error {
	if !canonicalID(order) {
		return assessments.ErrValidation
	}
	var b assessmentBilling
	var createInvoice, createCredit bool
	err := s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		b, e = s.billingAt(ctx, tx, order)
		if errors.Is(e, assessments.ErrNotFound) {
			return nil
		}
		if e != nil {
			return e
		}
		o, e := s.orderAt(ctx, tx, order)
		if e != nil {
			return e
		}
		if !o.WasPaid || o.CapturedAt.IsZero() {
			return nil
		}
		createInvoice = true
		reference, e := s.creditReferenceAt(ctx, tx, o)
		if e != nil {
			return e
		}
		createCredit = reference != ""
		return nil
	})
	if err != nil || !createInvoice {
		return err
	}
	for _, kind := range []string{"invoice", "credit_note"} {
		if kind == "credit_note" && !createCredit {
			continue
		}
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("assessment-document:v1:"+order+":"+kind)).String()
		_, err = s.payments.critical(ctx, id, "assessment_document", b.AccountID, order, struct{ OrderID, Kind string }{order, kind}, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
			ctx = context.WithValue(ctx, assessmentOperationContext{}, id)
			billing, e := s.billingAt(ctx, tx, order)
			if e != nil {
				return nil, e
			}
			o, e := s.orderAt(ctx, tx, order)
			if e != nil {
				return nil, e
			}
			if !o.WasPaid || o.CapturedAt.IsZero() || billing.AccountID != o.Created.AccountID {
				return nil, assessments.ErrAccess
			}
			series := billing.Approval.InvoiceSeriesID
			if kind == "credit_note" {
				series = billing.Approval.CreditSeriesID
			}
			identity, e := assessmentSeries(ctx, tx, series, o.Created.Merchant, kind, true)
			if e != nil {
				return nil, e
			}
			identity.DocumentID = id
			var snapshot finance.DocumentSnapshot
			if kind == "invoice" {
				snapshot, e = workbookinvoice.Build(workbookinvoice.PaidSnapshot{OrderID: order, AccountID: o.Created.AccountID, PaymentID: o.State.PaymentID, CapturedAt: o.CapturedAt, Nonproduction: o.Created.Choice.Nonproduction, Content: billing.Approval.Content, TotalPaise: o.Created.Choice.TotalPaise, Currency: o.Created.Choice.Currency}, billing.Approval.Profile, identity)
			} else {
				reference, x := s.creditReferenceAt(ctx, tx, o)
				if x != nil {
					return nil, x
				}
				if reference == "" {
					return nil, assessments.ErrAccess
				}
				originalID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("assessment-document:v1:"+order+":invoice")).String()
				original, x := s.documentAt(ctx, tx, originalID)
				if x != nil {
					return nil, x
				}
				snapshot, e = workbookinvoice.BuildCreditNote(original.Snapshot, identity, reference)
			}
			if e != nil {
				return nil, e
			}
			d := assessmentDocument{OrderID: order, AccountID: o.Created.AccountID, ImageID: billing.ImageID, ManifestSHA256: billing.ManifestSHA256, AppOrigin: billing.AppOrigin, Snapshot: snapshot}
			_, e = tx.Exec(ctx, "INSERT INTO app.assessment_documents(id,order_id,kind,body) VALUES($1,$2,$3,$4)", id, order, kind, assessmentText(d))
			return d, e
		})
		if err != nil {
			return err
		}
		if err = s.queueAssessmentDocument(ctx, id, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *AssessmentStore) queueAssessmentDocument(ctx context.Context, id, key string) error {
	return s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, e := s.documentAt(ctx, tx, id); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, "SELECT app.enqueue_assessment_document($1,$2)", id, key)
		return e
	})
}
func (s *AssessmentStore) creditReferenceAt(ctx context.Context, tx pgx.Tx, o assessmentStoredOrder) (string, error) {
	r, e := s.refundAt(ctx, tx, o.Created.ID)
	if e != nil {
		return "", e
	}
	if r != nil && r.State == "processed" && r.Provider != nil && r.Provider.Refund.Total.AmountPaise == o.Created.Choice.TotalPaise {
		return "Confirmed full refund " + r.Intent.ID, nil
	}
	if o.WasPaid && !o.Ambiguous && o.State.RefundedPaise == o.Created.Choice.TotalPaise {
		return "Confirmed full provider refund for payment " + o.State.PaymentID, nil
	}
	return "", nil
}
func (s *AssessmentStore) SyncAssessmentDocuments(ctx context.Context) error {
	var ids []string
	err := s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, e := tx.Query(ctx, `SELECT b.order_id FROM app.assessment_billing b WHERE NOT EXISTS(SELECT 1 FROM app.assessment_documents d WHERE d.order_id=b.order_id AND d.kind='invoice') OR (NOT EXISTS(SELECT 1 FROM app.assessment_documents d WHERE d.order_id=b.order_id AND d.kind='credit_note') AND (EXISTS(SELECT 1 FROM app.financial_operations o WHERE o.order_id=b.order_id AND o.kind='assessment_refund_update' AND o.state='confirmed' AND convert_from(o.result_body,'UTF8')::jsonb->'data'->>'State'='processed') OR EXISTS(SELECT 1 FROM app.assessment_orders o WHERE o.id=b.order_id AND o.refunded_paise=(o.snapshot->>'total_paise')::bigint))) OR EXISTS(SELECT 1 FROM app.assessment_documents d WHERE d.order_id=b.order_id AND NOT EXISTS(SELECT 1 FROM app.assessment_document_jobs j WHERE j.request_id=d.id)) ORDER BY b.order_id LIMIT 20`)
		if e != nil {
			return e
		}
		ids, e = pgx.CollectRows(rows, pgx.RowTo[string])
		return e
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err = s.EnsureAssessmentDocuments(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func assessmentRecords(ctx context.Context, tx pgx.Tx, order, kind string) ([]financialResult, error) {
	own, _ := ctx.Value(assessmentOperationContext{}).(string)
	rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE order_id=$1 AND kind=$2 AND NOT(id::text=$3 AND state='prepared') ORDER BY created_at,id", order, kind, own)
	if err != nil {
		return nil, err
	}
	ops, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (financialOperation, error) { return scanFinancial(r) })
	if err != nil {
		return nil, err
	}
	out := []financialResult{}
	for _, op := range ops {
		if validateCertificateReadFinancialOriginal(op) != nil {
			return nil, checkout.ErrRecovery
		}
		var result financialResult
		if json.Unmarshal(op.Result, &result) != nil {
			return nil, checkout.ErrRecovery
		}
		if result.Error == "" {
			out = append(out, result)
		}
	}
	return out, nil
}
func (s *AssessmentStore) documentResultAt(ctx context.Context, tx pgx.Tx, d assessmentDocument) (finance.DocumentResult, error) {
	var out finance.DocumentResult
	records, err := assessmentRecords(ctx, tx, d.OrderID, "assessment_document_result")
	if err != nil {
		return out, err
	}
	for _, record := range records {
		var r assessmentDocumentResult
		if json.Unmarshal(record.Data, &r) != nil || finance.ValidateDocumentResult(r.DocumentID, r.Result) != nil {
			return out, checkout.ErrRecovery
		}
		if r.DocumentID != d.Snapshot.DocumentID {
			continue
		}
		if r.Result.Artifact != nil {
			a := r.Result.Artifact
			if a.ImageID != d.ImageID || a.ManifestSHA256 != d.ManifestSHA256 {
				return out, checkout.ErrRecovery
			}
			if out.Artifact != nil && !sameAssessmentJSON(assessmentJSON(out), assessmentJSON(r.Result)) {
				return out, checkout.ErrRecovery
			}
			out = r.Result
		} else if out.Artifact == nil {
			out = r.Result
		}
	}
	return out, nil
}
func (s *AssessmentStore) invoiceViewAt(ctx context.Context, tx pgx.Tx, d assessmentDocument) (assessments.Invoice, error) {
	v := assessments.Invoice{ID: d.Snapshot.DocumentID, Kind: d.Snapshot.Kind, Number: d.Snapshot.Number, Status: "pending", DeliveryState: "unavailable"}
	if d.Snapshot.OriginalDocument != nil {
		v.RelatedDocumentID = d.Snapshot.OriginalDocument.DocumentID
	}
	r, e := s.documentResultAt(ctx, tx, d)
	if e != nil {
		return v, e
	}
	if r.ErrorCode != "" {
		v.Status = "unavailable"
	}
	if r.Artifact != nil {
		v.Status = "ready"
		v.DownloadPath = "/v1/assessment-invoices/" + v.ID + "/download"
	}
	if s.invoices != nil && s.invoices.DeliveryEnabled {
		v.DeliveryState = "pending"
	}
	mail, e := s.documentMailResultAt(ctx, tx, d)
	if e != nil {
		return v, e
	}
	if mail.State != "" {
		v.DeliveryState = mail.State
	}
	return v, nil
}
func (s *AssessmentStore) Invoices(ctx context.Context, session identity.Session, order string) (out []assessments.Invoice, err error) {
	out = []assessments.Invoice{}
	if !canonicalID(order) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, e := s.resourceOrderAt(ctx, tx, session, order); e != nil {
			return e
		}
		records, e := assessmentRecords(ctx, tx, order, "assessment_document")
		if e != nil {
			return e
		}
		for _, r := range records {
			var d assessmentDocument
			if json.Unmarshal(r.Data, &d) != nil || d.OrderID != order {
				return checkout.ErrRecovery
			}
			actual, e := s.documentAt(ctx, tx, d.Snapshot.DocumentID)
			if e != nil {
				return e
			}
			v, e := s.invoiceViewAt(ctx, tx, actual)
			if e != nil {
				return e
			}
			out = append(out, v)
		}
		return nil
	})
	return
}
func (s *AssessmentStore) ownedDocumentAt(ctx context.Context, tx pgx.Tx, session identity.Session, id string) (assessmentDocument, error) {
	if e := s.actor(ctx, tx, session, false); e != nil {
		return assessmentDocument{}, e
	}
	d, e := s.documentAt(ctx, tx, id)
	if e != nil {
		return d, e
	}
	if d.AccountID != session.Account.ID {
		return d, assessments.ErrNotFound
	}
	return d, nil
}
func (s *AssessmentStore) InvoiceFile(ctx context.Context, session identity.Session, id string) (out assessments.InvoiceFile, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, e := s.ownedDocumentAt(ctx, tx, session, id)
		if e != nil {
			return e
		}
		out.Invoice, e = s.invoiceViewAt(ctx, tx, d)
		if e != nil {
			return e
		}
		r, e := s.documentResultAt(ctx, tx, d)
		if e != nil {
			return e
		}
		if r.Artifact == nil {
			return assessments.ErrUnavailable
		}
		out.Artifact = finance.Artifact{ObjectKey: r.Artifact.ObjectKey, SHA256: r.Artifact.SHA256, Size: r.Artifact.Size}
		return nil
	})
	return
}
func (s *AssessmentStore) RequestInvoiceDelivery(ctx context.Context, session identity.Session, id, key string) (out assessments.Invoice, err error) {
	if !canonicalID(id) || !canonicalID(key) {
		return out, assessments.ErrValidation
	}
	if s.invoices == nil || !s.invoices.DeliveryEnabled {
		return out, assessments.ErrUnavailable
	}
	var d assessmentDocument
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		d, e = s.ownedDocumentAt(ctx, tx, session, id)
		return e
	})
	if err != nil {
		return
	}
	body := struct {
		DocumentID string `json:"document_id"`
	}{id}
	_, err = s.change(ctx, session, key, "assessment_invoice_delivery", d.OrderID, body, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if _, e := s.ownedDocumentAt(ctx, tx, session, id); e != nil {
			return nil, e
		}
		return body, nil
	})
	if err != nil {
		return
	}
	if err = s.queueAssessmentDocument(ctx, id, key); err != nil {
		return
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		current, e := s.ownedDocumentAt(ctx, tx, session, id)
		if e != nil {
			return e
		}
		out, e = s.invoiceViewAt(ctx, tx, current)
		return e
	})
	return
}

func (s *AssessmentStore) LoadDocumentWork(ctx context.Context, id string) (out finance.DocumentWork, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, e := s.documentAt(ctx, tx, id)
		if e != nil {
			return e
		}
		out = finance.DocumentWork{ID: id, OrderID: d.OrderID, OperationID: id, ImageID: d.ImageID, ManifestSHA256: d.ManifestSHA256, Snapshot: assessmentJSON(d.Snapshot)}
		return nil
	})
	return
}
func (s *AssessmentStore) RecordDocumentResult(ctx context.Context, id, request string, result finance.DocumentResult) error {
	if request != id || finance.ValidateDocumentResult(id, result) != nil {
		return assessments.ErrValidation
	}
	var d assessmentDocument
	err := s.read(ctx, func(ctx context.Context, tx pgx.Tx) error { var e error; d, e = s.documentAt(ctx, tx, id); return e })
	if err != nil {
		return err
	}
	body := assessmentDocumentResult{DocumentID: id, Result: result}
	key := uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("assessment-document-result:v1:"), assessmentJSON(body)...)).String()
	_, err = s.payments.critical(ctx, key, "assessment_document_result", d.AccountID, d.OrderID, body, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		ctx = context.WithValue(ctx, assessmentOperationContext{}, key)
		current, e := s.documentAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		prior, e := s.documentResultAt(ctx, tx, current)
		if e != nil {
			return nil, e
		}
		if prior.Artifact != nil && !sameAssessmentJSON(assessmentJSON(prior), assessmentJSON(result)) {
			return nil, assessments.ErrConflict
		}
		if result.Artifact != nil && (result.Artifact.ImageID != current.ImageID || result.Artifact.ManifestSHA256 != current.ManifestSHA256) {
			return nil, assessments.ErrConflict
		}
		_, e = tx.Exec(ctx, "INSERT INTO app.assessment_document_results(operation_id,document_id,body) VALUES($1,$2,$3)", key, id, assessmentText(body))
		return body, e
	})
	return err
}
func (s *AssessmentStore) AssessmentDocumentTask(ctx context.Context, msg jobs.Message) (id string, found bool, err error) {
	if msg.Kind != "document_render" {
		return "", false, nil
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		e := tx.QueryRow(ctx, "SELECT document_id FROM app.assessment_document_jobs WHERE request_id=$1 AND message_id=$2", msg.OperationKey, msg.ID).Scan(&id)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		found = true
		_, e = s.documentAt(ctx, tx, id)
		return e
	})
	return
}
func (s *AssessmentStore) AssessmentDocumentReady(ctx context.Context, id string) (ready bool, err error) {
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, e := s.documentAt(ctx, tx, id)
		if e != nil {
			return e
		}
		r, e := s.documentResultAt(ctx, tx, d)
		ready = r.Artifact != nil
		return e
	})
	return
}

var _ assessments.InvoiceRepository = (*AssessmentStore)(nil)
var _ finance.DocumentRepository = (*AssessmentStore)(nil)
