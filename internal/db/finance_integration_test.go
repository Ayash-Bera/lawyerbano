package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
	q, err := f.quotes.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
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
	q, err := f.quotes.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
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
	q, err := f.quotes.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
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
	ctx         context.Context
	pool        *pgxpool.Pool
	owner       *pgx.Conn
	accounts    *db.IdentityStore
	session     identity.Session
	request     checkout.QuoteRequest
	journal     *testEvidence
	store       *db.PaymentStore
	quotes      checkout.Repository
	live        *db.LiveStore
	liveJournal *testEvidence
}

func newFinanceFixture(t *testing.T) financeFixture {
	t.Helper()
	f := newFinanceBaseFixture(t)
	f.request = f.offerBatch(t, "", time.Time{})
	return f
}

func newFinanceBaseFixture(t *testing.T) financeFixture {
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
		cancel()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, e := owner.Exec(c, "TRUNCATE app.courses,app.accounts,app.identity_security,app.security_operations,app.financial_operations,app.live_operations,app.payment_events,pgmq.q_lawyerbano_jobs,pgmq.a_lawyerbano_jobs CASCADE; UPDATE app.recovery_barrier SET held=true,epoch=1; UPDATE app.financial_guard SET revision=1; UPDATE app.live_guard SET revision=1")
		if e != nil {
			t.Error(e)
		}
		if err := owner.Close(c); err != nil {
			t.Error(err)
		}
	})
	securityJournal := &testEvidence{records: map[string]string{}}
	accounts := db.NewIdentityStore(pool, securityJournal)
	var fixtureHeld bool
	if err := owner.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&fixtureHeld); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=$1 WHERE singleton", fixtureHeld); err != nil {
			t.Fatal(err)
		}
	}()
	now := time.Now().UTC()
	key := identity.Key{Issuer: "https://finance.auth0.com/", Subject: "auth0|" + uuid.NewString()}
	sec, err := accounts.EnsureSecurity(ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := accounts.CreateSession(ctx, identity.LoginSession{AccessIssuedAt: now, Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true, Name: "Local payment test"}, SecurityRevision: sec.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("test-only"), CSRFToken: "test", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, "UPDATE app.accounts SET name='Local payment test',phone='+919876543210' WHERE id=$1", session.Account.ID); err != nil {
		t.Fatal(err)
	}
	journal := &testEvidence{records: map[string]string{}}
	f := financeFixture{ctx: ctx, pool: pool, owner: owner, accounts: accounts, session: session, journal: journal,
		store: db.NewPaymentStore(pool, accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})}
	f.liveJournal = &testEvidence{records: map[string]string{}}
	f.live = db.NewLiveStore(pool, accounts, f.store, f.liveJournal, db.LiveOptions{ProviderAccountID: "finance-local"})
	f.quotes, err = db.NewDefaultQuoteRepository(f.store, f.live)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestDisposableFinanceFixtureCleanup(t *testing.T) {
	var f financeFixture
	joined := make(chan struct{})
	if !t.Run("leased_connection", func(t *testing.T) {
		f = newFinanceFixture(t)
		conn, err := f.pool.Acquire(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-f.ctx.Done()
			conn.Release()
			close(joined)
		}()
	}) {
		return
	}
	if f.ctx == nil {
		t.Skip("disposable database variables are not set")
	}
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("fixture worker did not settle")
	}
	if !errors.Is(f.ctx.Err(), context.Canceled) || !f.owner.IsClosed() || f.pool.Stat().TotalConns() != 0 {
		t.Fatal("fixture cleanup left live resources")
	}
}

func (f financeFixture) offerBatch(t *testing.T, course string, start time.Time) checkout.QuoteRequest {
	t.Helper()
	var held bool
	if err := f.owner.QueryRow(f.ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=$1 WHERE singleton", held); err != nil {
			t.Fatal(err)
		}
	}()
	staff, instructor := f.actor(t, "super_admin"), f.actor(t, "instructor")
	change := func(c catalog.Change) string {
		t.Helper()
		c.OperationID, c.Reason = uuid.NewString(), "Local finance offer fixture"
		if c.CourseID != "" {
			course, err := f.accounts.CatalogueCourse(f.ctx, staff, c.CourseID, false)
			if err != nil {
				t.Fatal(err)
			}
			c.ExpectedRevision = course.Revision
		}
		if c.BatchID != "" {
			batch, err := f.accounts.CatalogueBatch(f.ctx, staff, c.BatchID)
			if err != nil {
				t.Fatal(err)
			}
			c.ExpectedRevision = batch.Revision
		}
		op, err := f.accounts.CatalogueChange(f.ctx, staff, c)
		if err != nil {
			t.Fatalf("offer %s: %v", c.Kind, err)
		}
		return op.ResourceID
	}
	// Assignment receipts must match PostgreSQL's stored timestamp precision.
	now := time.Now().UTC().Truncate(time.Microsecond)
	if start.IsZero() {
		start = now.Truncate(time.Minute).Add(24 * time.Hour)
	}
	if course == "" {
		course = change(catalog.Change{Kind: "course_create", Course: catalog.StaffCourse{Slug: "payment-" + uuid.NewString(), Title: "Local payment course", Summary: "Summary", Description: "Description", ContentApprovalRef: "test-only"}})
	}
	b := catalog.StaffBatch{Title: "Local batch", StartsAt: start, SalesOpenAt: now.Add(-time.Hour), SalesCloseAt: now.Add(time.Hour), ScheduleDisclosure: "Local test schedule", ScheduleApprovalRef: "test-only"}
	batch := change(catalog.Change{Kind: "batch_create", CourseID: course, Batch: b})
	price := change(catalog.Change{Kind: "price_create", CourseID: course, BatchID: batch, Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "test-only"}})
	policy := change(catalog.Change{Kind: "policy_create", CourseID: course, Policy: catalog.PolicyVersion{Terms: "Test-only refund terms", ApprovalRef: "test-only"}})
	end := start.Add(24 * time.Hour)
	change(catalog.Change{Kind: "assignment_create", CourseID: course, Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "course", ID: course}, StartsAt: now.Add(-time.Hour), ExpiresAt: &end}})
	b.PriceVersionID, b.PolicyVersionID = &price, &policy
	change(catalog.Change{Kind: "batch_edit", CourseID: course, BatchID: batch, Batch: b})
	change(catalog.Change{Kind: "course_publication", CourseID: course, Published: true})
	change(catalog.Change{Kind: "batch_publication", CourseID: course, BatchID: batch, Published: true})
	s := f.live
	host := func(actor identity.Session) string {
		t.Helper()
		id, request, user := uuid.NewString(), uuid.NewString(), uuid.NewString()
		if _, err := s.ChangeHost(f.ctx, staff, request, id, scheduling.HostChange{AccountID: actor.Account.ID, ProviderUserID: user, Label: "Local host", Enabled: true, Reason: "Local finance offer"}); err != nil {
			t.Fatal("offer host mapping", err)
		}
		yes, capacity := true, 100
		if err := s.RecordHostFacts(f.ctx, request, live.HostFacts{UserID: user, AccountID: "finance-local", Email: user + "@example.test", Active: true, Licensed: true, Capacity: &capacity, CloudRecording: &yes, AutomaticCloudRecording: &yes, ParticipantNotice: &yes, HostConfirmation: &yes, VoiceNotice: &yes, ObservedAt: time.Now().UTC()}); err != nil {
			t.Fatal("offer host facts", err)
		}
		if _, err := s.SetHostReadiness(f.ctx, staff, uuid.NewString(), id, scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "test-only", Reason: "Local finance offer"}); err != nil {
			t.Fatal("offer host readiness", err)
		}
		return id
	}
	ownerHost := host(staff)
	host(instructor)
	class := uuid.NewString()
	if _, err := s.ScheduleChange(f.ctx, staff, scheduling.Change{OperationID: class, Kind: "create", BatchID: batch, Reason: "Local finance offer", Proposal: scheduling.Proposal{Title: "Local class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: ownerHost, InstructorID: instructor.Account.ID}}); err != nil {
		t.Fatal("offer schedule", err)
	}
	w, won, err := s.ClaimScheduleDispatch(f.ctx, class)
	if err != nil || !won {
		t.Fatal("offer schedule dispatch", won, err)
	}
	no, approval, cloud := false, 1, "cloud"
	observed := time.Now().UTC()
	if err := s.RecordScheduleResult(f.ctx, class, scheduling.Result{Outcome: "scheduled", ObservedAt: observed, Meeting: live.MeetingSnapshot{ID: "123456789", OwnerID: w.ProviderOwnerID, Topic: w.Proposal.Title, Correlation: w.CorrelationID, Status: "waiting", Timezone: "UTC", Type: 2, StartsAt: start, DurationMinutes: 60, ObservedAt: observed, Settings: live.MeetingSettings{UsePMI: &no, JoinBeforeHost: &no, ApprovalType: &approval, AutoRecording: &cloud, AlternativeHosts: []string{w.ProviderInstructorEmail}, RegistrantNotifications: &no, RegistrantConfirmation: &no, AlternativeHostNotifications: &no}}}); err != nil {
		t.Fatal("offer schedule result", err)
	}
	return checkout.QuoteRequest{BatchID: batch, PriceVersionID: price, PolicyVersionID: policy}
}

func TestDisposableFinanceAdditionalOffers(t *testing.T) {
	f := newFinanceBaseFixture(t)
	var courses, hosts, operations int
	if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.courses),(SELECT count(*) FROM app.host_accounts),(SELECT count(*) FROM app.live_operations)").Scan(&courses, &hosts, &operations); err != nil || courses != 0 || hosts != 0 || operations != 0 {
		t.Fatal("base fixture contains unused offer history", courses, hosts, operations, err)
	}
	f.request = f.offerBatch(t, "", time.Time{})
	original := f.request
	var course string
	if err := f.owner.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", original.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	sameCourse := f.offerBatch(t, course, time.Time{})
	foreignCourse := f.offerBatch(t, "", time.Time{})
	var held bool
	if err := f.owner.QueryRow(f.ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil || !held {
		t.Fatal("additional offer changed recovery hold", held, err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	for _, request := range []checkout.QuoteRequest{original, sameCourse, foreignCourse} {
		f.request = request
		f.tax(t)
		q, err := f.quotes.CreateQuote(f.ctx, f.session, uuid.NewString(), request)
		if err != nil || q.BatchID != request.BatchID {
			t.Fatal("shared offer history", q.BatchID, err)
		}
		var got string
		if err := f.owner.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", request.BatchID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == course) != (request != foreignCourse) {
			t.Fatal("offer course binding", got)
		}
	}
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
	if _, err := f.quotes.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request); !errors.Is(err, checkout.ErrRecovery) {
		t.Fatal("held barrier accepted", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.quotes.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("missing tax accepted", err)
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations").Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected quote prepared evidence", count, err)
	}
	f.tax(t)
	id := uuid.NewString()
	if _, err := f.store.CreateQuote(f.ctx, f.session, id, f.request); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("direct quote accepted without offer evidence", err)
	}
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations").Scan(&count); err != nil || count != 0 {
		t.Fatal("direct quote left evidence", count, err)
	}
	q, err := f.quotes.CreateQuote(f.ctx, f.session, id, f.request)
	if err != nil {
		t.Fatal(err)
	}
	if q.ID != id || q.TotalPaise != 11800 || q.TaxBreakdown.BasePaise != 10000 || q.ExpiresAt.Sub(q.IssuedAt) != 15*time.Minute {
		t.Fatal("incorrect frozen quote", q)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	again, err := f.quotes.CreateQuote(f.ctx, f.session, id, f.request)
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
	q, err := f.quotes.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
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
