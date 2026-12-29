package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type capacityFixture struct {
	scheduleFixture
	student  identity.Session
	pay      *PaymentStore
	quotes   checkout.Repository
	evidence *liveTestJournal
	quote    checkout.QuoteRequest
}

func newCapacityFixture(t *testing.T) capacityFixture {
	t.Helper()
	f := newScheduleFixture(t)
	f.assign(t, f.instructor, scheduleNow(t, f.liveTestFixture).Add(-time.Hour), f.start.Add(24*time.Hour))
	change := func(c catalog.Change) string {
		t.Helper()
		c.OperationID, c.Reason = uuid.NewString(), "Synthetic capacity fixture"
		if c.CourseID != "" {
			v, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, c.CourseID, false)
			if err != nil {
				t.Fatal(err)
			}
			c.ExpectedRevision = v.Revision
		}
		if c.BatchID != "" {
			v, err := f.store.accounts.CatalogueBatch(f.ctx, f.session, c.BatchID)
			if err != nil {
				t.Fatal(err)
			}
			c.ExpectedRevision = v.Revision
		}
		v, err := f.store.accounts.CatalogueChange(f.ctx, f.session, c)
		if err != nil {
			t.Fatal("capacity catalogue", c.Kind, err)
		}
		return v.ResourceID
	}
	price := change(catalog.Change{Kind: "price_create", CourseID: f.course, BatchID: f.batch, Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "synthetic-approved"}})
	policy := change(catalog.Change{Kind: "policy_create", CourseID: f.course, Policy: catalog.PolicyVersion{Terms: "Synthetic terms", ApprovalRef: "synthetic-approved"}})
	change(catalog.Change{Kind: "batch_edit", CourseID: f.course, BatchID: f.batch, Batch: catalog.StaffBatch{Title: "Capacity batch", StartsAt: f.start, SalesOpenAt: f.start.Add(-3 * time.Hour), SalesCloseAt: f.start.Add(-time.Hour), PriceVersionID: &price, PolicyVersionID: &policy, ScheduleDisclosure: "Synthetic schedule", ScheduleApprovalRef: "synthetic-approved"}})
	change(catalog.Change{Kind: "course_publication", CourseID: f.course, Published: true})
	change(catalog.Change{Kind: "batch_publication", CourseID: f.course, BatchID: f.batch, Published: true})
	if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.tax_profile_versions(id,price_version_id,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components) VALUES($1,$2,'synthetic','synthetic',11800,10000,1800,'[{"label":"Synthetic component","amount_paise":1800}]')`, uuid.NewString(), price); err != nil {
		t.Fatal(err)
	}
	j := &liveTestJournal{records: map[string]string{}}
	p := NewPaymentStore(f.store.pool, f.store.accounts, j, PaymentOptions{MerchantContext: "capacity-test", KeyID: "synthetic-key", MaximumPaise: 1000000})
	f.store.payments = p
	scheduleConfirm(t, f, f.change(f.start))
	quotes, err := NewDefaultQuoteRepository(p, f.store)
	if err != nil {
		t.Fatal(err)
	}
	return capacityFixture{scheduleFixture: f, student: scheduleSession(t, f, "student"), pay: p, quotes: quotes,
		evidence: j, quote: checkout.QuoteRequest{BatchID: f.batch, PriceVersionID: price, PolicyVersionID: policy}}
}

func capacityObservation(o checkout.StoredOrder) payments.VerifiedObservation {
	now := time.Now().UTC().Truncate(time.Microsecond)
	money := payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}
	id := strings.ReplaceAll(o.Order.ID, "-", "")
	return payments.VerifiedObservation{
		Order:         payments.ProviderOrder{ID: "order_" + id, Receipt: o.Receipt, Status: "paid", MerchantContext: o.Snapshot.MerchantContext, Total: money, AmountPaidPaise: money.AmountPaise},
		Payment:       payments.ProviderPayment{ID: "pay_" + id, OrderID: "order_" + id, Status: "captured", MerchantContext: o.Snapshot.MerchantContext, Total: money, Captured: true, CreatedAt: now},
		CaptureTiming: payments.CaptureEvidence{Kind: payments.ServerObserved, CapturedBy: now, Reference: "synthetic verified observation"},
		Refunds:       []payments.ProviderRefund{}, RefundsComplete: true, RefundsObservedAt: now,
	}
}

func (f capacityFixture) purchase(t *testing.T, student identity.Session, beforeCapture ...func()) checkout.StoredOrder {
	t.Helper()
	q, err := f.quotes.CreateQuote(f.ctx, student, uuid.NewString(), f.quote)
	if err != nil {
		t.Fatal("capacity quote", err)
	}
	o, _, err := f.pay.PrepareOrder(f.ctx, student, uuid.NewString(), checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal("capacity order", err)
	}
	if won, err := f.pay.ClaimDispatch(f.ctx, student, o.Order.ID); err != nil || !won {
		t.Fatal("capacity dispatch", won, err)
	}
	v := capacityObservation(o)
	if err = f.pay.Associate(f.ctx, o.Order.ID, v.Order); err != nil {
		t.Fatal("capacity association", err)
	}
	for _, change := range beforeCapture {
		change()
	}
	if err = f.pay.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal("capacity capture", err)
	}
	return o
}

func (f capacityFixture) count(t *testing.T, batch string) (*int, error) {
	t.Helper()
	p, err := f.store.learningProof(f.ctx)
	if err != nil {
		return nil, err
	}
	return f.countProof(t, batch, p)
}

func (f capacityFixture) countProof(t *testing.T, batch string, p learningProof) (*int, error) {
	t.Helper()
	l, err := f.store.proof(f.ctx, "", "")
	if err != nil {
		return nil, err
	}
	return withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (*int, error) {
		if err := f.store.checkProof(ctx, tx, l); err != nil {
			return nil, err
		}
		if _, _, err := f.pay.lock(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockAnchors(ctx, tx, false, f.session.Account.ID, f.instructor); err != nil {
			return nil, err
		}
		if _, _, err := f.store.browserActor(ctx, tx, f.session, "super_admin"); err != nil {
			return nil, err
		}
		return f.store.liveEntitledCountAt(ctx, tx, batch, p)
	})
}

func TestDisposableLiveCapacityPurchasedCohort(t *testing.T) {
	f := newCapacityFixture(t)
	if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 0 {
		t.Fatal("validated empty cohort", n, err)
	}
	o := f.purchase(t, f.student)
	if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 1 {
		t.Fatal("active purchased cohort", n, err)
	}
	if err := f.pay.Observe(f.ctx, o.Order.ID, capacityObservation(o)); err != nil {
		t.Fatal(err)
	}
	if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 1 {
		t.Fatal("repeated purchase observation duplicated account", n, err)
	}
	if n, err := f.count(t, uuid.NewString()); err != nil || n == nil || *n != 0 {
		t.Fatal("foreign batch counted", n, err)
	}
	f.purchase(t, scheduleSession(t, f.scheduleFixture, "student"))
	if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 2 {
		t.Fatal("distinct entitled accounts", n, err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true,role='admin',phone='' WHERE id=$1", f.student.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.student.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false,sales_close_at=clock_timestamp()-interval '1 minute' WHERE id=$1", f.batch); err != nil {
		t.Fatal(err)
	}
	if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 2 {
		t.Fatal("temporary identity/publication affected turnout", n, err)
	}
}

func TestDisposableLiveCapacityPendingAdmission(t *testing.T) {
	f := newCapacityFixture(t)
	o := f.purchase(t, f.student, func() {
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.batch); err != nil {
			t.Fatal(err)
		}
	})
	var state string
	if err := f.owner.QueryRow(f.ctx, "SELECT state FROM app.purchase_enrollments WHERE order_id=$1", o.Order.ID).Scan(&state); err != nil || state != "pending_admission" {
		t.Fatal("pending admission fixture", state, err)
	}
	if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 0 {
		t.Fatal("pending admission counted", n, err)
	}
}

type capacityOverflowTx struct{ pgx.Tx }

func (t capacityOverflowTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if strings.Contains(query, "FROM app.purchase_enrollments e") {
		return t.Tx.Query(ctx, `SELECT e.student_id,e.order_id,e.payment_id,e.change_operation_id,b.course_id,
 e.purchase_confirmed_at,e.access_expires_at,e.state
 FROM app.purchase_enrollments e JOIN app.batches b ON b.id=e.batch_id CROSS JOIN generate_series(1,501)
 WHERE e.batch_id=$1`, args...)
	}
	return t.Tx.Query(ctx, query, args...)
}

func TestDisposableLiveCapacityIsolatedOverflowBound(t *testing.T) {
	f := newCapacityFixture(t)
	f.purchase(t, f.student)
	p, err := f.store.learningProof(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	l, err := f.store.proof(f.ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// The existing financial-history cap prevents proof of 501 purchases; only the row bound is isolated here.
	n, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (*int, error) {
		if err := f.store.checkProof(ctx, tx, l); err != nil {
			return nil, err
		}
		if _, _, err := f.pay.lock(ctx, tx); err != nil {
			return nil, err
		}
		if err := lockAnchors(ctx, tx, false, f.session.Account.ID, f.instructor); err != nil {
			return nil, err
		}
		return f.store.liveEntitledCountAt(ctx, capacityOverflowTx{tx}, f.batch, p)
	})
	if err != nil || n != nil {
		t.Fatal("oversized result must remain unknown", n, err)
	}
}

func TestDisposableLiveCapacityRefundTreatment(t *testing.T) {
	for _, treatment := range []payments.RefundAccessDecision{payments.RefundRetain, payments.RefundRevoke} {
		t.Run(string(treatment), func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			id, claim, amount := uuid.NewString(), uuid.NewString(), int64(5000)
			if _, err := f.pay.RequestRefund(f.ctx, f.student, o.Order.ID, id, finance.RequestRefund{Reason: "Synthetic partial refund"}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pay.DecideRefund(f.ctx, f.session, id, uuid.NewString(), finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Explicit synthetic access treatment", AmountPaise: &amount, AccessTreatment: &treatment}); err != nil {
				t.Fatal(err)
			}
			if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 1 {
				t.Fatal("unprocessed refund changed turnout", n, err)
			}
			if _, err := f.pay.ClaimRefundDispatch(f.ctx, f.session, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
				t.Fatal(err)
			}
			d, err := f.pay.AuthorizeRefundDispatch(f.ctx, f.session, id, claim)
			if err != nil {
				t.Fatal(err)
			}
			refund := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_capacity", PaymentID: d.Request.PaymentID, Status: "processed", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
			if err := f.pay.RecordRefundSubmission(f.ctx, id, claim, refund); err != nil {
				t.Fatal(err)
			}
			v := capacityObservation(o)
			v.Refunds = []payments.ProviderRefund{refund.Refund}
			v.Payment.AmountRefundedPaise, v.ProcessedRefundPaise = amount, amount
			if err := f.pay.Observe(f.ctx, o.Order.ID, v); err != nil {
				t.Fatal(err)
			}
			want := 1
			if treatment == payments.RefundRevoke {
				want = 0
			}
			if n, err := f.count(t, f.batch); err != nil || n == nil || *n != want {
				t.Fatal("processed refund turnout", n, err)
			}
		})
	}
}

func TestDisposableLiveCapacityDisputeRestoration(t *testing.T) {
	f := newCapacityFixture(t)
	o := f.purchase(t, f.student)
	id := uuid.NewString()
	date := scheduleNow(t, f.liveTestFixture).Format("2006-01-02")
	if _, err := f.pay.RequestReconciliation(f.ctx, f.session, id, finance.ReconciliationRequest{Date: date}); err != nil {
		t.Fatal(err)
	}
	from, to, err := finance.ReportBounds(date)
	if err != nil {
		t.Fatal(err)
	}
	collection := finance.ReportCollection{MerchantContext: o.Snapshot.MerchantContext, Date: date, From: from, To: to, ObservedAt: time.Now().UTC(), Complete: true, Exceptions: []finance.ReportException{{Code: "provider_window_unverified"}}, Settlements: []payments.ProviderSettlement{}, Rows: []payments.ProviderSettlementRecon{}, Disputes: []payments.ProviderDispute{{ID: "disp_capacity", PaymentID: capacityObservation(o).Payment.ID, MerchantContext: o.Snapshot.MerchantContext, Status: "open", Phase: "chargeback", ReasonCode: "synthetic", Total: payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}, CreatedAt: from}}}
	if err := f.pay.RecordReconciliation(f.ctx, id, collection); err != nil {
		t.Fatal(err)
	}
	page, err := f.pay.Disputes(f.ctx, f.session, 10, "")
	if err != nil || len(page.Disputes) != 1 {
		t.Fatal("dispute fixture", err)
	}
	for i, decision := range []string{"suspend", "release_suspension"} {
		if _, err := f.pay.ChangeDisputeAccess(f.ctx, f.session, page.Disputes[0].ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: uint64(i + 1), Decision: decision, Reason: "Synthetic reviewed decision"}); err != nil {
			t.Fatal(err)
		}
		if n, err := f.count(t, f.batch); err != nil || n == nil || *n != i {
			t.Fatal("current dispute turnout", n, err)
		}
	}
}

func TestDisposableLiveCapacityContradictoryEvidence(t *testing.T) {
	for _, change := range []string{"expiry", "payment", "student", "inactive_state", "merchant", "original_receipt", "current_receipt", "missing_original", "missing_current"} {
		t.Run(change, func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			var op string
			if err := f.owner.QueryRow(f.ctx, "SELECT change_operation_id FROM app.checkout_orders WHERE id=$1", o.Order.ID).Scan(&op); err != nil {
				t.Fatal(err)
			}
			var err error
			switch change {
			case "expiry":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET access_expires_at=access_expires_at+interval '1 second' WHERE order_id=$1", o.Order.ID)
			case "payment":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET payment_id='foreign-payment' WHERE order_id=$1", o.Order.ID)
			case "student":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET student_id=$2 WHERE order_id=$1", o.Order.ID, f.instructor)
			case "inactive_state":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET state='revoked' WHERE order_id=$1", o.Order.ID)
			case "merchant":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.checkout_orders SET merchant_context='foreign-merchant' WHERE id=$1", o.Order.ID)
			case "missing_original", "missing_current":
				if change == "missing_original" {
					op = o.Order.ID
				}
				delete(f.evidence.records, op+"applied")
			case "original_receipt", "current_receipt":
				if change == "original_receipt" {
					op = o.Order.ID
				}
				f.forgeReceipt(t, op)
			}
			if err != nil {
				t.Fatal(err)
			}
			if n, err := f.count(t, f.batch); err == nil || n != nil {
				t.Fatal("contradictory evidence counted", n, err)
			}
		})
	}
}

func (f capacityFixture) forgeReceipt(t *testing.T, id string) {
	t.Helper()
	op, err := scanFinancial(f.owner.QueryRow(f.ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
	if err != nil {
		t.Fatal(err)
	}
	var result financialResult
	if err = json.Unmarshal(op.Result, &result); err != nil {
		t.Fatal(err)
	}
	result.Data = json.RawMessage(`{}`)
	op.Result, err = json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET result_body=$2 WHERE id=$1", id, op.Result); err != nil {
		t.Fatal(err)
	}
	f.evidence.records[id+"applied"] = string(financeReceipt(op))
}

func TestDisposableLiveCapacityProofDrift(t *testing.T) {
	for _, change := range []string{"held", "epoch", "revision", "security_bytes", "financial_bytes", "pending_current"} {
		t.Run(change, func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			p, err := f.store.learningProof(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "held":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true")
			case "epoch":
				p.Finance.Epoch++
			case "revision":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.financial_guard SET revision=revision+1")
			case "security_bytes":
				p.Security.Records[0].Body = []byte(`{}`)
			case "financial_bytes":
				p.Finance.Records[0].Body = []byte(`{}`)
			case "pending_current":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET state='applied' WHERE id=(SELECT change_operation_id FROM app.checkout_orders WHERE id=$1)", o.Order.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if n, err := f.countProof(t, f.batch, p); err == nil || n != nil {
				t.Fatal("stale proof counted", n, err)
			}
		})
	}
}

func capacityShiftJSON(t *testing.T, raw []byte, delta time.Duration) []byte {
	t.Helper()
	var value any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&value); err != nil {
		t.Fatal(err)
	}
	var shift func(any) any
	shift = func(v any) any {
		switch x := v.(type) {
		case string:
			if at, err := time.Parse(time.RFC3339Nano, x); err == nil && !at.IsZero() {
				return at.Add(delta).UTC().Format(time.RFC3339Nano)
			}
		case map[string]any:
			for key, child := range x {
				x[key] = shift(child)
			}
		case []any:
			for i, child := range x {
				x[i] = shift(child)
			}
		}
		return v
	}
	out, err := json.Marshal(shift(value))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Retiming all matching financial bytes models historical purchases without changing the database clock.
func (f capacityFixture) historicalPurchase(t *testing.T, id string, purchase time.Time) time.Time {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	o, err := loadOrder(f.ctx, tx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	delta := purchase.Sub(o.State.Financial.PurchaseConfirmedAt)
	encode := func(v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var snapshot checkout.QuoteSnapshot
	if err = json.Unmarshal(capacityShiftJSON(t, encode(o.Snapshot), delta), &snapshot); err != nil {
		t.Fatal(err)
	}
	rawSnapshot := encode(snapshot)
	digest := sha256.Sum256(rawSnapshot)
	hash := hex.EncodeToString(digest[:])
	shift := func(raw []byte) []byte {
		return bytes.ReplaceAll(capacityShiftJSON(t, raw, delta), []byte(o.SnapshotHash), []byte(hash))
	}
	expiry, err := entitlements.AccessExpiresAt(purchase)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"payment_quotes", "payment_observations", "purchase_outbox"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.payment_quotes SET snapshot=$2,snapshot_hash=$3,issued_at=$4,expires_at=$5 WHERE id=$1", snapshot.Quote.ID, rawSnapshot, digest[:], snapshot.Quote.IssuedAt, snapshot.Quote.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.checkout_orders SET purchase_state=$2,created_at=$3,updated_at=$4 WHERE id=$1", id, shift(encode(o.State)), o.Order.CreatedAt.Add(delta), o.Order.UpdatedAt.Add(delta)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.purchase_enrollments SET purchase_confirmed_at=$2,access_expires_at=$3 WHERE order_id=$1", id, purchase, expiry); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(f.ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE order_id=$1 OR id=$2 ORDER BY id", id, snapshot.Quote.ID)
	if err != nil {
		t.Fatal(err)
	}
	var ops []financialOperation
	for rows.Next() {
		op, err := scanFinancial(rows)
		if err != nil {
			t.Fatal(err)
		}
		ops = append(ops, op)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	for i := range ops {
		op := &ops[i]
		var in map[string]json.RawMessage
		if err = json.Unmarshal(shift(op.Intent), &in); err != nil {
			t.Fatal(err)
		}
		op.Hash = hashBytes(append([]byte(op.Kind+"|"+op.ActorID+"|"+op.OrderID+"|"), in["request"]...))
		in["request_sha256"] = encode(hex.EncodeToString(op.Hash))
		op.Intent, op.Result = encode(in), shift(op.Result)
		if _, err = tx.Exec(f.ctx, "UPDATE app.financial_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", op.ID, op.Hash, op.Intent, op.Result); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"payment_observations", "purchase_outbox"} {
		column := "observation"
		if table == "purchase_outbox" {
			column = "payload"
		}
		rows, err := tx.Query(f.ctx, "SELECT id,"+column+" FROM app."+table+" WHERE order_id=$1", id)
		if err != nil {
			t.Fatal(err)
		}
		values := map[string][]byte{}
		for rows.Next() {
			var key string
			var raw []byte
			if err = rows.Scan(&key, &raw); err != nil {
				t.Fatal(err)
			}
			values[key] = shift(raw)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		for key, raw := range values {
			if _, err = tx.Exec(f.ctx, "UPDATE app."+table+" SET "+column+"=$2 WHERE id=$1", key, raw); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, table := range []string{"payment_quotes", "payment_observations", "purchase_outbox"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	for _, op := range ops {
		f.evidence.records[op.ID+"intent"], f.evidence.records[op.ID+"applied"] = string(op.Intent), string(financeReceipt(op))
	}
	if err = f.pay.CheckHistory(f.ctx); err != nil {
		t.Fatal("synthetic historical history", err)
	}
	return expiry
}

func TestDisposableLiveCapacityCalendarTerm(t *testing.T) {
	now := time.Now().UTC()
	leapYear := now.Year()
	for candidate := time.Date(leapYear, time.February, 29, 12, 34, 56, 123456000, time.UTC); candidate.Month() != time.February || candidate.After(now); candidate = time.Date(leapYear, time.February, 29, 12, 34, 56, 123456000, time.UTC) {
		leapYear--
	}
	expiredYear := leapYear - 4
	for candidate := time.Date(expiredYear, time.February, 29, 12, 34, 56, 123456000, time.UTC); candidate.Month() != time.February || time.Date(expiredYear+5, time.February, 28, 12, 34, 56, 123456000, time.UTC).After(now); candidate = time.Date(expiredYear, time.February, 29, 12, 34, 56, 123456000, time.UTC) {
		expiredYear--
	}
	leap := func(year, day int) string {
		return time.Date(year, time.February, day, 12, 34, 56, 123456000, time.UTC).Format(time.RFC3339Nano)
	}
	for _, tc := range []struct {
		name, purchase, expiry string
		want                   int
	}{
		{"leap_active", leap(leapYear, 29), leap(leapYear+5, 28), 1},
		{"leap_expired", leap(expiredYear, 29), leap(expiredYear+5, 28), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			purchase, _ := time.Parse(time.RFC3339Nano, tc.purchase)
			expiry, _ := time.Parse(time.RFC3339Nano, tc.expiry)
			if got := f.historicalPurchase(t, o.Order.ID, purchase); !got.Equal(expiry) {
				t.Fatal("calendar expiry", got)
			}
			if n, err := f.count(t, f.batch); err != nil || n == nil || *n != tc.want {
				t.Fatal("calendar term turnout", n, err)
			}
			var frozen time.Time
			if err := f.owner.QueryRow(f.ctx, "SELECT access_expires_at FROM app.purchase_enrollments WHERE order_id=$1", o.Order.ID).Scan(&frozen); err != nil || !frozen.Equal(expiry) {
				t.Fatal("projection rewrote frozen expiry", frozen, err)
			}
		})
	}
	t.Run("future_purchase", func(t *testing.T) {
		f := newCapacityFixture(t)
		o := f.purchase(t, f.student)
		f.historicalPurchase(t, o.Order.ID, scheduleNow(t, f.liveTestFixture).Add(time.Hour))
		if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 0 {
			t.Fatal("future purchase counted", n, err)
		}
	})
}

func TestDisposableLiveCapacityExpiryAfterRowWait(t *testing.T) {
	for _, row := range []string{"enrollment", "order"} {
		t.Run(row, func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			boundary := scheduleNow(t, f.liveTestFixture).Add(3 * time.Second)
			purchase := boundary.AddDate(-5, 0, 0)
			if expiry, err := entitlements.AccessExpiresAt(purchase); err != nil || !expiry.Equal(boundary) {
				t.Skip("no five-calendar-year term can expire on this leap-day boundary")
			}
			f.historicalPurchase(t, o.Order.ID, purchase)
			if n, err := f.count(t, f.batch); err != nil || n == nil || *n != 1 {
				t.Fatal("before boundary", n, err)
			}
			lock, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(f.ctx)
			query := "SELECT order_id FROM app.purchase_enrollments WHERE order_id=$1 FOR UPDATE"
			if row == "order" {
				query = "SELECT id FROM app.checkout_orders WHERE id=$1 FOR UPDATE"
			}
			if _, err = lock.Exec(f.ctx, query, o.Order.ID); err != nil {
				t.Fatal(err)
			}
			type answer struct {
				n   *int
				err error
			}
			done := make(chan answer, 1)
			go func() { n, err := f.count(t, f.batch); done <- answer{n, err} }()
			waiting := false
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if err = lock.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !waiting {
				_ = lock.Rollback(f.ctx)
				got := <-done
				t.Fatal("no observed row wait", got.n, got.err)
			}
			for {
				var now time.Time
				if err = lock.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
					t.Fatal(err)
				}
				if !now.Before(boundary) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err = lock.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.err != nil || got.n == nil || *got.n != 0 {
				t.Fatal("expiry crossed while waiting", got.n, got.err)
			}
		})
	}
}
