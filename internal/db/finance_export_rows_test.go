package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/csvexport"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func exportRowsFixture(t *testing.T) (financeFixture, checkout.StoredOrder, identity.Session) {
	t.Helper()
	f := newFinanceFixture(t)
	o := f.order(t)
	f.associate(t, o)
	admin := f.actor(t, "super_admin")
	return f, o, admin
}

func exportRowsWork(t *testing.T, f financeFixture, actor identity.Session, dataset string, scope finance.ExportScope) finance.ExportWork {
	t.Helper()
	zone := time.FixedZone("Asia/Kolkata", 19800)
	now := time.Now().In(zone)
	in := finance.ExportRequest{Dataset: dataset, Scope: scope, From: now.AddDate(0, 0, -1).Format(time.DateOnly), To: now.AddDate(0, 0, 1).Format(time.DateOnly)}
	id := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, actor, id, in); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadExportWork(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func exportObservation(o checkout.StoredOrder) payments.VerifiedObservation {
	v := capturedObservation(o)
	v.Order.CreatedAt = v.Payment.CreatedAt
	return v
}

// Synthetic immutable receipts isolate projection limits from payment workflows.
func insertExportObservation(t *testing.T, f financeFixture, o checkout.StoredOrder, v payments.VerifiedObservation, at time.Time, change func(map[string]any)) string {
	t.Helper()
	id := uuid.NewString()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"observation": v, "quote": o.Snapshot, "snapshot_hash": o.SnapshotHash}
	if change != nil {
		change(data)
	}
	result, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(append([]byte("payment_observe|"+o.Order.Quote.StudentID+"|"+o.Order.ID+"|"), raw...))
	intent, err := json.Marshal(map[string]any{"epoch": 1, "operation_id": id, "kind": "payment_observe", "actor_id": o.Order.Quote.StudentID, "order_id": o.Order.ID, "request_sha256": fmt.Sprintf("%x", digest), "request": v})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.financial_operations(id,kind,actor_id,order_id,epoch,request_hash,intent_body,result_body,state) VALUES($1,'payment_observe',$2,$3,1,$4,$5,$6,'confirmed')`, id, o.Order.Quote.StudentID, o.Order.ID, digest[:], intent, result); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.payment_observations(id,order_id,payment_id,merchant_context,observation,observed_at) VALUES($1,$2,$3,$4,$5,$6)`, id, o.Order.ID, v.Payment.ID, o.Snapshot.MerchantContext, raw, at); err != nil {
		t.Fatal(err)
	}
	receipt, err := json.Marshal(map[string]any{"epoch": 1, "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(intent)), "result": json.RawMessage(result)})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []recovery.Evidence{{OperationID: id, Kind: "payment_observe", Stage: "intent", Body: intent}, {OperationID: id, Kind: "payment_observe", Stage: "applied", Body: receipt}} {
		if err := f.journal.Record(f.ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func requireExportRowsError(t *testing.T, f financeFixture, ctx context.Context, w finance.ExportWork, want error) {
	t.Helper()
	h, rows, err := f.store.ExportRows(ctx, w)
	if err == nil || want != nil && !errors.Is(err, want) || h != nil || rows != nil {
		t.Fatalf("error output: headers=%v rows=%d err=%v want=%v", h, len(rows), err, want)
	}
}

func TestDisposableExportRowsObservationLedger(t *testing.T) {
	f, o, actor := exportRowsFixture(t)
	v := exportObservation(o)
	if err := f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal(err)
	}
	w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
	h, rows, err := f.store.ExportRows(f.ctx, w)
	want := strings.Split("observation_id,observed_at,order_id,course_id,batch_id,provider_order_id,provider_payment_id,status,currency,amount_paise,refunded_paise,captured", ",")
	if err != nil || !reflect.DeepEqual(h, want) || len(rows) != 2 {
		t.Fatal(h, len(rows), err)
	}
	if rows[0][0].Value == rows[1][0].Value {
		t.Fatal("observations collapsed")
	}
	for _, r := range rows {
		if len(r) != 12 || r[2].Value != o.Order.ID || r[3].Value != o.Order.Quote.CourseID || r[4].Value != o.Order.Quote.BatchID || r[6].Value != "pay_local" || r[9] != (csvexport.Cell{Kind: csvexport.Integer, Value: "11800"}) || r[10] != (csvexport.Cell{Kind: csvexport.Integer, Value: "0"}) || r[11].Value != "true" {
			t.Fatal(r)
		}
		for i, c := range r {
			if i != 9 && i != 10 && c.Kind != csvexport.Text {
				t.Fatal("trusted text", i, c)
			}
		}
		if at, e := time.Parse(time.RFC3339Nano, r[1].Value); e != nil || at.Location() != time.UTC {
			t.Fatal("timestamp", r[1], e)
		}
	}
	if h2, r2, e := f.store.ExportRows(f.ctx, w); e != nil || !reflect.DeepEqual(h, h2) || !reflect.DeepEqual(rows, r2) {
		t.Fatal("unstable projection", e)
	}
}

func TestDisposableExportRowsRefundsAndExactNumbers(t *testing.T) {
	f, o, actor := exportRowsFixture(t)
	v := exportObservation(o)
	v.Payment.Total.AmountPaise = 9000000000000000
	v.Payment.AmountRefundedPaise = 9000000000000000
	v.RefundsComplete = false
	v.Refunds = []payments.ProviderRefund{{ID: "rfnd_z", PaymentID: v.Payment.ID, Status: "pending", Total: payments.Money{AmountPaise: 1, Currency: "INR"}, CreatedAt: v.Payment.CreatedAt}, {ID: "rfnd_a", PaymentID: v.Payment.ID, Status: "processed", Total: v.Payment.Total, CreatedAt: v.Payment.CreatedAt}}
	insertExportObservation(t, f, o, v, time.Now().UTC(), nil)
	w := exportRowsWork(t, f, actor, "refunds", finance.ExportScope{Kind: "platform"})
	h, rows, err := f.store.ExportRows(f.ctx, w)
	want := strings.Split("observation_id,observed_at,order_id,course_id,batch_id,provider_payment_id,provider_refund_id,status,currency,amount_paise,provider_created_at,refund_list_complete", ",")
	if err != nil || !reflect.DeepEqual(h, want) || len(rows) != 2 {
		t.Fatal(h, len(rows), err)
	}
	if rows[0][6].Value != "rfnd_a" || rows[1][6].Value != "rfnd_z" || rows[0][9] != (csvexport.Cell{Kind: csvexport.Integer, Value: "9000000000000000"}) || rows[0][11].Value != "false" {
		t.Fatal(rows)
	}
	for _, r := range rows {
		for i, c := range r {
			if i != 9 && c.Kind != csvexport.Text {
				t.Fatal(i, c)
			}
		}
	}
}

func TestDisposableExportRowsBoundsAndCutoff(t *testing.T) {
	f, o, actor := exportRowsFixture(t)
	w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
	v := exportObservation(o)
	before := insertExportObservation(t, f, o, v, w.From.Add(-time.Microsecond), nil)
	start := insertExportObservation(t, f, o, v, w.From, nil)
	cutoff := insertExportObservation(t, f, o, v, w.CreatedAt, nil)
	insertExportObservation(t, f, o, v, w.CreatedAt.Add(time.Microsecond), nil)
	insertExportObservation(t, f, o, v, w.To, nil)
	_, rows, err := f.store.ExportRows(f.ctx, w)
	if err != nil || len(rows) != 2 || rows[0][0].Value != start || rows[1][0].Value != cutoff {
		t.Fatal(before, rows, err)
	}
}

func TestDisposableExportRowsCurrentWorkAndGrants(t *testing.T) {
	f, o, admin := exportRowsFixture(t)
	instructor := f.actor(t, "instructor")
	// The existing grant helper uses the fixture session as its super admin.
	g := f
	g.session = admin
	grant := exportGrant(t, g, instructor, finance.ExportScope{Kind: "course", ID: o.Order.Quote.CourseID}, nil)
	v := exportObservation(o)
	insertExportObservation(t, f, o, v, time.Now().UTC(), nil)
	w := exportRowsWork(t, f, instructor, "payments", finance.ExportScope{Kind: "batch", ID: o.Order.Quote.BatchID})
	if _, rows, err := f.store.ExportRows(f.ctx, w); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	for _, change := range []func(*finance.ExportWork){
		func(w *finance.ExportWork) { w.ActorID = admin.Account.ID },
		func(w *finance.ExportWork) { w.OperationID = uuid.NewString() },
		func(w *finance.ExportWork) { w.Request.Scope = finance.ExportScope{Kind: "platform"} },
		func(w *finance.ExportWork) { w.CreatedAt = w.CreatedAt.Add(time.Microsecond) },
		func(w *finance.ExportWork) { w.From = w.From.Add(time.Second) },
	} {
		changed := w
		change(&changed)
		requireExportRowsError(t, f, f.ctx, changed, nil)
	}
	revokeExportGrant(t, g, instructor, grant)
	requireExportRowsError(t, f, f.ctx, w, identity.ErrForbidden)
}

func TestDisposableExportRowsRejectsInvalidEvidence(t *testing.T) {
	cases := map[string]func(*payments.VerifiedObservation){
		"negative amount":  func(v *payments.VerifiedObservation) { v.Payment.Total.AmountPaise = -1 },
		"over money bound": func(v *payments.VerifiedObservation) { v.Payment.Total.AmountPaise = 9000000000000001 },
		"currency":         func(v *payments.VerifiedObservation) { v.Payment.Total.Currency = "USD" },
		"merchant":         func(v *payments.VerifiedObservation) { v.Payment.MerchantContext = "foreign:test" },
		"order":            func(v *payments.VerifiedObservation) { v.Payment.OrderID = "order_foreign" },
		"timestamp":        func(v *payments.VerifiedObservation) { v.Payment.CreatedAt = time.Time{} },
		"refund binding": func(v *payments.VerifiedObservation) {
			v.Refunds = []payments.ProviderRefund{{ID: "rfnd_one", PaymentID: "pay_foreign", Status: "pending", Total: payments.Money{AmountPaise: 1, Currency: "INR"}, CreatedAt: v.Payment.CreatedAt}}
		},
		"duplicate refund": func(v *payments.VerifiedObservation) {
			r := payments.ProviderRefund{ID: "rfnd_one", PaymentID: v.Payment.ID, Status: "pending", Total: payments.Money{AmountPaise: 1, Currency: "INR"}, CreatedAt: v.Payment.CreatedAt}
			v.Refunds = []payments.ProviderRefund{r, r}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f, o, actor := exportRowsFixture(t)
			insertExportObservation(t, f, o, exportObservation(o), time.Now().Add(-time.Second), nil)
			v := exportObservation(o)
			change(&v)
			insertExportObservation(t, f, o, v, time.Now().UTC(), nil)
			w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
			requireExportRowsError(t, f, f.ctx, w, checkout.ErrRecovery)
		})
	}
	for _, field := range []string{"observation", "quote", "snapshot_hash"} {
		t.Run(field, func(t *testing.T) {
			f, o, actor := exportRowsFixture(t)
			v := exportObservation(o)
			insertExportObservation(t, f, o, v, time.Now().UTC(), func(data map[string]any) { data[field] = nil })
			w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
			requireExportRowsError(t, f, f.ctx, w, checkout.ErrRecovery)
		})
	}
}

func TestDisposableExportRowsEmptyAndCancellation(t *testing.T) {
	f, _, actor := exportRowsFixture(t)
	w := exportRowsWork(t, f, actor, "refunds", finance.ExportScope{Kind: "platform"})
	h, rows, err := f.store.ExportRows(f.ctx, w)
	if err != nil || len(h) != 12 || rows == nil || len(rows) != 0 {
		t.Fatal(h, rows, err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	requireExportRowsError(t, f, ctx, w, context.Canceled)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	requireExportRowsError(t, f, f.ctx, w, identity.ErrRecoveryUnavailable)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET state='applied' WHERE id=$1", w.ID); err != nil {
		t.Fatal(err)
	}
	requireExportRowsError(t, f, f.ctx, w, checkout.ErrRecovery)
}

func TestDisposableExportRowsRowLimit(t *testing.T) {
	f, o, actor := exportRowsFixture(t)
	v := exportObservation(o)
	for i := range 100 {
		v.Refunds = append(v.Refunds, payments.ProviderRefund{ID: fmt.Sprintf("rfnd_%03d", i), PaymentID: v.Payment.ID, Status: "pending", Total: payments.Money{AmountPaise: 1, Currency: "INR"}, CreatedAt: v.Payment.CreatedAt})
	}
	v.RefundsComplete = false
	at := time.Now().UTC().Add(-time.Second)
	for range 100 {
		insertExportObservation(t, f, o, v, at, nil)
	}
	w := exportRowsWork(t, f, actor, "refunds", finance.ExportScope{Kind: "platform"})
	if _, rows, err := f.store.ExportRows(f.ctx, w); err != nil || len(rows) != 10000 {
		t.Fatal("exact row limit", len(rows), err)
	}
	insertExportObservation(t, f, o, v, at, nil)
	requireExportRowsError(t, f, f.ctx, w, csvexport.ErrLimit)
}

func TestDisposableExportRowsByteLimits(t *testing.T) {
	for _, cumulative := range []bool{false, true} {
		t.Run(fmt.Sprint(cumulative), func(t *testing.T) {
			f, o, actor := exportRowsFixture(t)
			v := exportObservation(o)
			v.CaptureTiming.Reference = strings.Repeat("r", 96<<10)
			count := 1
			if cumulative {
				v.CaptureTiming.Reference = strings.Repeat("r", 90<<10)
				count = 185
			}
			raw, err := json.Marshal(v)
			if err != nil || cumulative && len(raw) > 96<<10 {
				t.Fatal("invalid aggregate fixture", len(raw), err)
			}
			for range count {
				insertExportObservation(t, f, o, v, time.Now().UTC(), nil)
			}
			w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
			requireExportRowsError(t, f, f.ctx, w, csvexport.ErrLimit)
		})
	}
}

func TestDisposableExportRowsCombinedByteBudget(t *testing.T) {
	for _, excess := range []int{0, 1} {
		t.Run(fmt.Sprint(excess), func(t *testing.T) {
			f, o, actor := exportRowsFixture(t)
			v := exportObservation(o)
			v.CaptureTiming.Reference = ""
			at := time.Now().UTC().Truncate(time.Second)
			headers := strings.Split("observation_id,observed_at,order_id,course_id,batch_id,provider_order_id,provider_payment_id,status,currency,amount_paise,refunded_paise,captured", ",")
			cells := []string{uuid.Nil.String(), at.Format(time.RFC3339Nano), o.Order.ID, o.Order.Quote.CourseID, o.Order.Quote.BatchID, v.Order.ID, v.Payment.ID, "captured", "INR", "11800", "0", "true"}
			headerBytes, rowBytes := 0, 0
			for _, value := range headers {
				headerBytes += len(value)
			}
			for _, value := range cells {
				rowBytes += len(value)
			}
			const count = 180
			textBytes := headerBytes + count*rowBytes
			rawBudget := finance.ExportMaxBytes - textBytes + excess
			base, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			rawBytes := 0
			for i := range count {
				size := rawBudget / count
				if i < rawBudget%count {
					size++
				}
				if size <= len(base) || size > 96<<10 {
					t.Fatal("invalid source size", size)
				}
				v.CaptureTiming.Reference = strings.Repeat("r", size-len(base))
				raw, err := json.Marshal(v)
				if err != nil || len(raw) != size {
					t.Fatal("invalid source fixture", len(raw), size, err)
				}
				rawBytes += len(raw)
				insertExportObservation(t, f, o, v, at, nil)
			}
			if rawBytes >= finance.ExportMaxBytes || textBytes >= finance.ExportMaxBytes || rawBytes+textBytes != finance.ExportMaxBytes+excess {
				t.Fatal("invalid combined fixture", rawBytes, textBytes)
			}
			w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
			if excess != 0 {
				requireExportRowsError(t, f, f.ctx, w, csvexport.ErrLimit)
				return
			}
			h, rows, err := f.store.ExportRows(f.ctx, w)
			if err != nil || !reflect.DeepEqual(h, headers) || len(rows) != count {
				t.Fatal("exact combined limit", h, len(rows), err)
			}
			actualBytes := rawBytes
			for _, value := range h {
				actualBytes += len(value)
			}
			for _, row := range rows {
				for _, cell := range row {
					actualBytes += len(cell.Value)
				}
			}
			if actualBytes != finance.ExportMaxBytes {
				t.Fatal("boundary projection differs", actualBytes)
			}
		})
	}
}

func TestDisposableExportRowsScopeExcludesOtherCourseAndBatch(t *testing.T) {
	f, o, actor := exportRowsFixture(t)
	v := exportObservation(o)
	insertExportObservation(t, f, o, v, time.Now().UTC(), nil)
	otherStudent := f.actor(t, "student")
	other := f
	other.session = otherStudent
	q, err := other.quotes.CreateQuote(f.ctx, otherStudent, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	otherOrder, _, err := other.store.PrepareOrder(f.ctx, otherStudent, uuid.NewString(), checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	otherObservation := exportObservation(otherOrder)
	otherObservation.Order.ID = "order_other"
	otherObservation.Payment.ID = "pay_other"
	otherObservation.Payment.OrderID = "order_other"
	if ok, err := other.store.ClaimDispatch(f.ctx, otherStudent, otherOrder.Order.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := other.store.Associate(f.ctx, otherOrder.Order.ID, otherObservation.Order); err != nil {
		t.Fatal(err)
	}
	insertExportObservation(t, f, otherOrder, otherObservation, time.Now().UTC(), nil)
	course, batch := uuid.NewString(), uuid.NewString()
	if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.courses(id,slug,title,summary,description) VALUES($1,$2,'Other','','')`, course, "other-"+course); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at) VALUES($1,$2,'Other',clock_timestamp()+interval '1 day',clock_timestamp()-interval '1 hour',clock_timestamp()+interval '1 hour')`, batch, course); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []finance.ExportScope{{Kind: "course", ID: course}, {Kind: "batch", ID: batch}} {
		w := exportRowsWork(t, f, actor, "payments", scope)
		_, rows, err := f.store.ExportRows(f.ctx, w)
		if err != nil || len(rows) != 0 {
			t.Fatal("foreign scope leaked observations", rows, err)
		}
	}
	for _, scope := range []finance.ExportScope{{Kind: "course", ID: o.Order.Quote.CourseID}, {Kind: "batch", ID: o.Order.Quote.BatchID}} {
		w := exportRowsWork(t, f, actor, "payments", scope)
		_, rows, err := f.store.ExportRows(f.ctx, w)
		if err != nil || len(rows) != 2 {
			t.Fatal("scoped observations lost", len(rows), err)
		}
	}
}

func TestDisposableExportRowsReceiptAndPointerHolds(t *testing.T) {
	for _, change := range []string{"pending observation", "missing receipt", "wrong operation order", "stale current request", "finished work"} {
		t.Run(change, func(t *testing.T) {
			f, o, actor := exportRowsFixture(t)
			id := insertExportObservation(t, f, o, exportObservation(o), time.Now().UTC(), nil)
			w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
			switch change {
			case "pending observation":
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET state='applied' WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
			case "missing receipt":
				f.journal.mu.Lock()
				delete(f.journal.records, id+"applied")
				f.journal.mu.Unlock()
			case "wrong operation order":
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET order_id=NULL WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
			case "stale current request":
				other := exportRowsWork(t, f, actor, "refunds", w.Request.Scope)
				if _, err := f.owner.Exec(f.ctx, "DELETE FROM app.finance_export_current_requests WHERE operation_id=$1", other.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.finance_export_current_requests SET operation_id=$2 WHERE operation_id=$1", w.ID, other.ID); err != nil {
					t.Fatal(err)
				}
			case "finished work":
				if err := f.store.RecordExportResult(f.ctx, w.ID, w.ID, exportResult(w.ID)); err != nil {
					t.Fatal(err)
				}
			}
			requireExportRowsError(t, f, f.ctx, w, nil)
		})
	}
}

func TestDisposableExportRowsAuthorityAfterQueryWait(t *testing.T) {
	f, o, admin := exportRowsFixture(t)
	actor := f.actor(t, "admin")
	g := f
	g.session = admin
	end := time.Now().UTC().Add(2 * time.Second)
	exportGrant(t, g, actor, finance.ExportScope{Kind: "platform"}, &end)
	insertExportObservation(t, f, o, exportObservation(o), time.Now().UTC(), nil)
	w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
	if _, err := f.owner.Exec(f.ctx, "BEGIN;LOCK TABLE app.payment_observations IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	defer f.owner.Exec(context.Background(), "ROLLBACK")
	done := make(chan error, 1)
	go func() {
		h, rows, err := f.store.ExportRows(f.ctx, w)
		if h != nil || rows != nil {
			done <- errors.New("output released after query wait")
			return
		}
		done <- err
	}()
	for attempt := 0; ; attempt++ {
		var waiting bool
		if err := f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE wait_event='relation' AND query LIKE 'SELECT p.id,p.order_id,%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if attempt >= 100 {
			t.Fatal("projection query did not wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(time.Until(end) + 20*time.Millisecond)
	if _, err := f.owner.Exec(f.ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("expired grant released rows", err)
	}
}

func TestDisposableExportRowsInheritedDeliveryFence(t *testing.T) {
	f, _, actor := exportRowsFixture(t)
	w := exportRowsWork(t, f, actor, "payments", finance.ExportScope{Kind: "platform"})
	event := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", BodySHA256: sha256.Sum256([]byte("export rows fixture"))}
	if _, err := f.store.Intake(f.ctx, "evt_export_rows", event); err != nil {
		t.Fatal(err)
	}
	queue := db.NewStore(f.pool, nil)
	msg, err := queue.Next(f.ctx)
	if err != nil || msg == nil {
		t.Fatal(msg, err)
	}
	ctx, err := f.store.BeginPaymentDelivery(f.ctx, *msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	requireExportRowsError(t, f, ctx, w, db.ErrStaleAttempt)
}
