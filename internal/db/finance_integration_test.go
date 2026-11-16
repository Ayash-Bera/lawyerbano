package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDisposableFinanceSchema(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	runtime, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	for _, table := range []string{"payment_quotes", "checkout_orders", "payment_observations", "financial_operations", "purchase_enrollments", "purchase_outbox", "payment_events", "tax_profile_versions", "payment_review_cases", "payment_reconcile_requests"} {
		var n int
		if err := runtime.QueryRow(ctx, "SELECT count(*) FROM app."+table).Scan(&n); err != nil {
			t.Fatal("required backend read", table, err)
		}
		var rls bool
		if err := owner.QueryRow(ctx, "SELECT relrowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&rls); err != nil || !rls {
			t.Fatal("private RLS", table, err)
		}
		if _, err := runtime.Exec(ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime hard-delete allowed", table)
		}
	}
	for _, table := range []string{"payment_quotes", "tax_profile_versions", "payment_observations", "payment_review_cases", "payment_reconcile_requests"} {
		if _, err := runtime.Exec(ctx, "UPDATE app."+table+" SET id=id"); err == nil {
			t.Fatal("runtime immutable update allowed", table)
		}
	}
}

func (f financeFixture) order(t *testing.T) checkout.StoredOrder {
	t.Helper()
	f.tax(t)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	q, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	o, _, err := f.store.PrepareOrder(f.ctx, f.session, uuid.NewString(), checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal(err)
	}
	return o
}
func TestDisposableConsumedQuoteNeedsFreshReview(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.checkout_orders SET dispatch_state='rejected' WHERE id=$1", o.Order.ID); err != nil {
		t.Fatal(err)
	}
	current, err := f.store.CurrentAttempt(f.ctx, f.session, f.request.BatchID)
	if err != nil || !current.AllowedActions.CreateNew {
		t.Fatal("nonexecution held new quote", current, err)
	}
	replacement := uuid.NewString()
	_, _, err = f.store.PrepareOrder(f.ctx, f.session, replacement, checkout.CreateRequest{QuoteID: o.Order.Quote.ID, AcceptTerms: true})
	if !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("consumed quote reached intent", err)
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE id=$1", replacement).Scan(&n); err != nil || n != 0 {
		t.Fatal("replacement residue", n, err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("conflict held history", err)
	}
	q, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.store.PrepareOrder(f.ctx, f.session, replacement, checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true}); err != nil {
		t.Fatal("fresh quote refused", err)
	}
}

func TestDisposableQuotedScheduleTextChange(t *testing.T) {
	f := newFinanceFixture(t)
	f.tax(t)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	q, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET schedule_disclosure='Changed local schedule',revision=revision+1 WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.store.PrepareOrder(f.ctx, f.session, uuid.NewString(), checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if !errors.Is(err, checkout.ErrOfferChanged) {
		t.Fatal("quoted schedule change accepted", err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("schedule rejection held history", err)
	}
}

type financeFixture struct {
	ctx      context.Context
	pool     *pgxpool.Pool
	owner    *pgx.Conn
	accounts *db.IdentityStore
	session  identity.Session
	request  checkout.QuoteRequest
	journal  *testEvidence
	store    *db.PaymentStore
}

func newFinanceFixture(t *testing.T) financeFixture {
	t.Helper()
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, e := owner.Exec(c, "TRUNCATE app.courses,app.accounts,app.identity_security,app.security_operations,app.financial_operations,app.payment_events,pgmq.q_lawyerbano_jobs,pgmq.a_lawyerbano_jobs CASCADE; UPDATE app.recovery_barrier SET held=true,epoch=1; UPDATE app.financial_guard SET revision=1")
		if e != nil {
			t.Error(e)
		}
		owner.Close(c)
	})
	securityJournal := &testEvidence{records: map[string]string{}}
	accounts := db.NewIdentityStore(pool, securityJournal)
	now := time.Now().UTC()
	key := identity.Key{Issuer: "https://finance.auth0.com/", Subject: "auth0|" + uuid.NewString()}
	sec, err := accounts.EnsureSecurity(ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := accounts.CreateSession(ctx, identity.LoginSession{Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true, Name: "Local payment test"}, SecurityRevision: sec.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("test-only"), CSRFToken: "test", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := owner.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("UPDATE app.accounts SET name='Local payment test',phone='+919876543210' WHERE id=$1", session.Account.ID)
	course, batch, price, policy, instructor, assignment := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{price, policy, assignment} {
		intent, result := []byte(`{"epoch":1}`), []byte(`{}`)
		exec("INSERT INTO app.security_operations(id,kind,request_hash,intent_body,result_body,state) VALUES($1,'local_test',$2,$3,$4,'confirmed')", id, make([]byte, 32), intent, result)
		receipt, _ := json.Marshal(map[string]any{"epoch": int64(1), "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(intent)), "result": json.RawMessage(result)})
		for _, e := range []recovery.Evidence{{OperationID: id, Kind: "local_test", Stage: "intent", Body: intent}, {OperationID: id, Kind: "local_test", Stage: "applied", Body: receipt}} {
			if err := securityJournal.Record(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
	}
	exec("INSERT INTO app.courses(id,slug,title,summary,description,published,content_approval_ref) VALUES($1,$2,'Local payment course','Summary','Description',true,'test-only')", course, "payment-"+course)
	exec("INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at,published,schedule_disclosure,schedule_approval_ref) VALUES($1,$2,'Local batch',$3,$4,$5,true,'Local test schedule','test-only')", batch, course, now.Add(24*time.Hour), now.Add(-time.Hour), now.Add(time.Hour))
	exec("INSERT INTO app.catalog_price_versions(id,batch_id,total_paise,currency,tax_inclusive,tax_approval_ref) VALUES($1,$2,11800,'INR',true,'test-only')", price, batch)
	exec("INSERT INTO app.catalog_policy_versions(id,course_id,terms,approval_ref) VALUES($1,$2,'Test-only refund terms','test-only')", policy, course)
	exec("UPDATE app.batches SET price_version_id=$2,policy_version_id=$3 WHERE id=$1", batch, price, policy)
	exec("INSERT INTO app.accounts(id,provider_subject,role,name) VALUES($1,$2,'instructor','Local instructor')", instructor, "test|"+instructor)
	exec("INSERT INTO app.instructor_assignments(id,course_id,batch_id,account_id,grantor_id,starts_at,operation_id) VALUES($1,$2,$3,$4,$5,$6,$1)", assignment, course, batch, instructor, session.Account.ID, now)
	journal := &testEvidence{records: map[string]string{}}
	return financeFixture{ctx, pool, owner, accounts, session, checkout.QuoteRequest{BatchID: batch, PriceVersionID: price, PolicyVersionID: policy}, journal, db.NewPaymentStore(pool, accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})}
}
func (f financeFixture) tax(t *testing.T) {
	t.Helper()
	_, err := f.owner.Exec(f.ctx, `INSERT INTO app.tax_profile_versions(id,price_version_id,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components) VALUES($1,$2,'test-only-tax','test-only-scope',11800,10000,1800,'[{"label":"Test component","amount_paise":1800}]')`, uuid.NewString(), f.request.PriceVersionID)
	if err != nil {
		t.Fatal(err)
	}
}
func TestDisposablePurchaseQuote(t *testing.T) {
	f := newFinanceFixture(t)
	if _, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request); !errors.Is(err, checkout.ErrRecovery) {
		t.Fatal("held barrier accepted", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("missing tax accepted", err)
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations").Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected quote prepared evidence", count, err)
	}
	f.tax(t)
	id := uuid.NewString()
	q, err := f.store.CreateQuote(f.ctx, f.session, id, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if q.ID != id || q.TotalPaise != 11800 || q.TaxBreakdown.BasePaise != 10000 || q.ExpiresAt.Sub(q.IssuedAt) != 15*time.Minute {
		t.Fatal("incorrect frozen quote", q)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	again, err := f.store.CreateQuote(f.ctx, f.session, id, f.request)
	if err != nil || !again.IssuedAt.Equal(q.IssuedAt) {
		t.Fatal("quote retry changed snapshot", err)
	}
	foreign := f.session
	foreign.Account.ID = uuid.NewString()
	if _, err := f.store.Quote(f.ctx, foreign, id); err == nil {
		t.Fatal("foreign quote read")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET state='applied' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CheckHistory(f.ctx); !errors.Is(err, checkout.ErrRecovery) {
		t.Fatal("unconfirmed finance history accepted", err)
	}
}

func TestDisposablePendingPurchaseSurvivesNewKey(t *testing.T) {
	f := newFinanceFixture(t)
	f.tax(t)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	q, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	f.journal.failStage = "intent"
	_, _, err = f.store.PrepareOrder(f.ctx, f.session, key, checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if !errors.Is(err, checkout.ErrPending) {
		t.Fatal("intent outage was acknowledged", err)
	}
	current, err := f.store.CurrentAttempt(f.ctx, f.session, f.request.BatchID)
	if err != nil || current.Operation == nil || current.Operation.OperationID != key || current.Operation.Status != "pending" || current.AllowedActions.CreateNew {
		t.Fatal("lost-response attempt not discoverable", current, err)
	}
	replacement := uuid.NewString()
	if _, _, err = f.store.PrepareOrder(f.ctx, f.session, replacement, checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true}); !errors.Is(err, checkout.ErrPurchaseExists) {
		t.Fatal("new key bypassed unresolved attempt", err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE id=$1", replacement).Scan(&n); err != nil || n != 0 {
		t.Fatal("replacement left evidence", n, err)
	}
	f.journal.failStage = ""
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", key); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal("settle unapplied intent", err)
	}
	current, err = f.store.CurrentAttempt(f.ctx, f.session, f.request.BatchID)
	if err != nil || current.Operation.Status != "rejected" || !current.AllowedActions.CreateNew {
		t.Fatal("terminal nonexecution did not permit explicit retry", current, err)
	}
	order, fresh, err := f.store.PrepareOrder(f.ctx, f.session, replacement, checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if err != nil || !fresh || order.Order.ID != replacement {
		t.Fatal("explicit new attempt after proven nonexecution", err)
	}
}
