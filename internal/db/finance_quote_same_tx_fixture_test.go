package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const quoteSameTX71OptIn = "FINANCE_QUOTE_SAME_TX_71_SQL"

// The SQL fixture requires an exclusively owned disposable database.
func quoteSameTX71Inputs(enabled, owner, runtime string) (bool, error) {
	if enabled == "" {
		return false, nil
	}
	if enabled != "1" {
		return false, errors.New("SQL opt-in must equal 1")
	}
	var parsed []*url.URL
	for _, raw := range []string{owner, runtime} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
			u.Path != "/lawyerbano_test" || u.User == nil || u.User.Username() == "" || u.Fragment != "" || u.RawQuery != "sslmode=disable" {
			return false, errors.New("SQL suite requires explicit isolated loopback owner/runtime URLs for lawyerbano_test with only sslmode=disable")
		}
		parsed = append(parsed, u)
	}
	if parsed[0].Host != parsed[1].Host || parsed[0].User.Username() == parsed[1].User.Username() {
		return false, errors.New("owner and runtime must be distinct roles on the same isolated server")
	}
	return true, nil
}

func quoteSameTX71Gate(t *testing.T) {
	t.Helper()
	enabled, err := quoteSameTX71Inputs(os.Getenv(quoteSameTX71OptIn), os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Skip("actual SQL parked: explicit quote opt-in and owned disposable cleanup approval required")
	}
}

type quoteSameTX71Fixture struct {
	scheduleFixture
	payments                                                         *PaymentStore
	repo                                                             *defaultQuoteRepository
	student                                                          identity.Session
	request                                                          checkout.QuoteRequest
	caller, grantor, assignmentGrantor, indirect, replacement, class string
	cleanupSafe                                                      bool
}

func quoteSameTX71ID(n int) string { return fmt.Sprintf("00000000-0071-4000-8000-%012d", n) }

func quoteSameTX71Account(t *testing.T, f scheduleFixture, id, role string) identity.Session {
	t.Helper()
	s := f.session
	s.ID, s.Account.ID, s.Key.Subject = uuid.NewString(), id, "quote71|"+id
	s.AccessHash = sha256.Sum256([]byte(s.ID))
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO app.accounts(id,provider_issuer,provider_subject,role,email,email_verified,name,phone) VALUES($1,$2,$3,$4,$5,true,'Quote fixture','+919876543210')", []any{id, s.Key.Issuer, s.Key.Subject, role, id + "@example.test"}},
		{"INSERT INTO app.authorization_anchors(account_id) VALUES($1)", []any{id}},
		{"INSERT INTO app.identity_security(issuer,subject,exists_at_provider,checked_at) VALUES($1,$2,true,clock_timestamp())", []any{s.Key.Issuer, s.Key.Subject}},
		{"INSERT INTO app.identity_sessions(id,account_id,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at) VALUES($1,$2,$3,$4,'local',$5,$5,$5)", []any{s.ID, id, s.AccessHash[:], []byte("synthetic"), s.AccessExpiresAt}},
	} {
		if _, err := f.owner.Exec(f.ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func quoteSameTX71New(t *testing.T) *quoteSameTX71Fixture {
	t.Helper()
	quoteSameTX71Gate(t)
	f := &quoteSameTX71Fixture{caller: quoteSameTX71ID(20), cleanupSafe: true,
		grantor: quoteSameTX71ID(10), assignmentGrantor: quoteSameTX71ID(15), indirect: quoteSameTX71ID(1), replacement: quoteSameTX71ID(11)}
	f.setup(t)
	quoteSameTX71Account(t, f.scheduleFixture, f.caller, "instructor")
	for _, id := range []string{f.grantor, f.indirect, f.replacement} {
		quoteSameTX71Account(t, f.scheduleFixture, id, "student")
	}
	grantor := quoteSameTX71Account(t, f.scheduleFixture, f.assignmentGrantor, "super_admin")
	f.student = quoteSameTX71Account(t, f.scheduleFixture, "ffffffff-ffff-ffff-ffff-ffffffffffff", "student")
	apply := func(actor identity.Session, change catalog.Change) string {
		t.Helper()
		change.OperationID, change.CourseID, change.Reason = uuid.NewString(), f.course, "Quote regression fixture"
		c, err := f.store.accounts.CatalogueCourse(f.ctx, actor, f.course, false)
		if err != nil {
			t.Fatal(err)
		}
		change.ExpectedRevision = c.Revision
		if change.BatchID != "" {
			b, err := f.store.accounts.CatalogueBatch(f.ctx, actor, change.BatchID)
			if err != nil {
				t.Fatal(err)
			}
			change.ExpectedRevision = b.Revision
		}
		op, err := f.store.accounts.CatalogueChange(f.ctx, actor, change)
		if err != nil {
			t.Fatalf("fixture %s: %v", change.Kind, err)
		}
		return op.ResourceID
	}
	end := f.start.Add(24 * time.Hour)
	apply(grantor, catalog.Change{Kind: "assignment_create", Assignment: catalog.InstructorAssignment{
		AccountID: f.instructor, Scope: models.Scope{Kind: "course", ID: f.course}, StartsAt: f.start.Add(-time.Hour), ExpiresAt: &end}})
	f.request.BatchID = f.batch
	f.request.PolicyVersionID = apply(f.session, catalog.Change{Kind: "policy_create", Policy: catalog.PolicyVersion{Terms: "Frozen quote terms", ApprovalRef: "synthetic"}})
	f.request.PriceVersionID = apply(f.session, catalog.Change{Kind: "price_create", BatchID: f.batch, Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "synthetic"}})
	b, err := f.store.accounts.CatalogueBatch(f.ctx, f.session, f.batch)
	if err != nil {
		t.Fatal(err)
	}
	b.SalesOpenAt, b.SalesCloseAt = f.start.Add(-3*time.Hour), f.start.Add(-time.Hour)
	b.PriceVersionID, b.PolicyVersionID = &f.request.PriceVersionID, &f.request.PolicyVersionID
	apply(f.session, catalog.Change{Kind: "batch_edit", BatchID: f.batch, Batch: b})
	apply(f.session, catalog.Change{Kind: "course_publication", Published: true})
	apply(f.session, catalog.Change{Kind: "batch_publication", BatchID: f.batch, Published: true})
	if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.tax_profile_versions(id,price_version_id,approval_ref,applicability_ref,total_paise,base_paise,total_tax_paise,components)
 VALUES($1,$2,'synthetic','synthetic',11800,10000,1800,'[{"label":"GST","amount_paise":1800}]')`, uuid.NewString(), f.request.PriceVersionID); err != nil {
		t.Fatal(err)
	}
	f.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{MerchantContext: "quote71-local", MaximumPaise: 1000000})
	f.store.payments = f.payments
	c := f.change(f.start)
	f.class = c.OperationID
	scheduleConfirm(t, f.scheduleFixture, c)
	for _, pair := range [][2]string{{f.caller, f.grantor}, {f.grantor, f.indirect}} {
		if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.permission_grants(id,account_id,granted_by,action,resource_type) VALUES($1,$2,$3,'catalogue.read','global')", uuid.NewString(), pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := NewDefaultQuoteRepository(f.payments, f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.repo = repo.(*defaultQuoteRepository)
	return f
}

const quoteSameTX71Reset = "TRUNCATE app.courses,app.accounts,app.identity_security,app.security_operations,app.financial_operations,app.live_operations CASCADE; UPDATE app.recovery_barrier SET held=true,epoch=1; UPDATE app.live_guard SET revision=1"

func (f *quoteSameTX71Fixture) setup(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	ownerURL := os.Getenv("TEST_MIGRATION_DATABASE_URL")
	if err := Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	pool, err := Open(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	var owner *pgx.Conn
	t.Cleanup(func() {
		cancel()
		if !f.cleanupSafe {
			t.Error("SQL fixture quarantined: settlement incomplete; reset and pool teardown withheld")
			return
		}
		// Canceled connections finish destruction asynchronously after worker settlement.
		f.cleanup(t, func(ctx context.Context) error {
			closed := make(chan struct{})
			go func() {
				pool.Close()
				close(closed)
			}()
			select {
			case <-closed:
				ticker := time.NewTicker(time.Millisecond)
				defer ticker.Stop()
				for pool.Stat().TotalConns() != 0 {
					select {
					case <-ticker.C:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if !f.cleanupSafe || pool.Stat().TotalConns() != 0 {
			t.Error("SQL fixture quarantined: pool shutdown incomplete; reset withheld")
			return
		}
		if owner != nil {
			f.cleanup(t, func(ctx context.Context) error { _, err := owner.Exec(ctx, quoteSameTX71Reset); return err })
			f.cleanup(t, owner.Close)
		}
	})
	owner, err = pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, quoteSameTX71Reset); err != nil {
		t.Fatal(err)
	}
	accounts := NewIdentityStore(pool, &liveTestJournal{records: map[string]string{}})
	journal := &liveTestJournal{records: map[string]string{}}
	store := NewLiveStore(pool, accounts, nil, journal, LiveOptions{ProviderAccountID: "local-synthetic-account"})
	now := time.Now().UTC()
	f.liveTestFixture = liveTestFixture{ctx: ctx, owner: owner, store: store, journal: journal,
		session: identity.Session{Generation: 1, Key: identity.Key{Issuer: "https://live.invalid/"},
			AccessExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Hour)}}
	f.session = quoteSameTX71Account(t, f.scheduleFixture, uuid.NewString(), "super_admin")
	if _, err := owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	f.start = scheduleNow(t, f.liveTestFixture).Truncate(time.Minute).Add(2 * time.Hour)
	f.host, _ = scheduleReadyHost(t, f.liveTestFixture, f.session.Account.ID, "owner-main")
	f.instructor = scheduleAccount(t, f.liveTestFixture, "instructor")
	scheduleReadyHost(t, f.liveTestFixture, f.instructor, "instructor-main")
	c, err := accounts.CatalogueChange(ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "course_create", Reason: "Quote scheduling fixture",
		Course: catalog.StaffCourse{Slug: "quote71-" + uuid.NewString(), Title: "Local course", Summary: "Local course summary", Description: "Local course description", ContentApprovalRef: "synthetic-approval"}})
	if err != nil {
		t.Fatal(err)
	}
	f.course = c.ResourceID
	course, err := accounts.CatalogueCourse(ctx, f.session, f.course, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := accounts.CatalogueChange(ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "batch_create", CourseID: f.course, ExpectedRevision: course.Revision, Reason: "Quote batch fixture",
		Batch: catalog.StaffBatch{Title: "Local batch", StartsAt: f.start, SalesOpenAt: f.start.Add(-time.Hour), SalesCloseAt: f.start.Add(time.Hour), ScheduleDisclosure: "Synthetic timetable", ScheduleApprovalRef: "synthetic-approval"}})
	if err != nil {
		t.Fatal(err)
	}
	f.batch = b.ResourceID
	f.assign(t, f.instructor, f.start.Add(-time.Hour), f.start.Add(24*time.Hour))
}

func (f *quoteSameTX71Fixture) cleanup(t *testing.T, fn func(context.Context) error) {
	t.Helper()
	if err := quoteSameTX71CleanupCall(fn); err != nil {
		f.cleanupSafe = false
		t.Errorf("bounded SQL cleanup: %v", err)
	}
}

func (f *quoteSameTX71Fixture) offer(t *testing.T, parent context.Context) (*defaultQuoteOffer, context.Context) {
	t.Helper()
	ctx := withLiveAuthorityAnchors(parent, f.caller, f.student.Account.ID, f.caller)
	snap, err := withTx(ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (checkout.QuoteSnapshot, error) {
		return f.payments.quoteSnapshot(ctx, tx, f.student, uuid.NewString(), f.request)
	})
	if err != nil {
		t.Fatal(err)
	}
	g, err := f.repo.prepareOffer(ctx, f.student, snap)
	if err != nil {
		t.Fatal(err)
	}
	return g, g.context(ctx)
}

func (f *quoteSameTX71Fixture) transaction(t *testing.T) pgx.Tx {
	t.Helper()
	conn, err := pgx.Connect(f.ctx, f.owner.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.cleanup(t, conn.Close) })
	tx, err := conn.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.cleanup(t, tx.Rollback) })
	return tx
}

func quoteSameTX71CleanupCall(fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := fn(ctx)
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return err
}

func (f *quoteSameTX71Fixture) driftMutation(t *testing.T, resourceOnly bool) scheduleMutation {
	t.Helper()
	id := f.caller
	if !resourceOnly {
		id = quoteSameTX71ID(31)
		quoteSameTX71Account(t, f.scheduleFixture, id, "instructor")
	}
	scheduleReadyHost(t, f.liveTestFixture, id, "quote71-drift-instructor")
	f.assign(t, id, f.start.Add(-time.Hour), f.start.Add(24*time.Hour))
	c := f.change(f.start.Add(2 * time.Hour))
	c.Kind, c.ClassID, c.ExpectedRevision = "reschedule", f.class, 1
	c.Proposal.InstructorID = id
	m, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (scheduleMutation, error) {
		if err := f.store.accounts.lockGuard(ctx, tx); err != nil {
			return scheduleMutation{}, err
		}
		return f.store.freezeSchedule(ctx, tx, f.session, c)
	})
	if err != nil {
		t.Fatal("freeze valid reschedule", err)
	}
	return m
}

// Stage the real frozen request's prepared reservation while the quote owns security_guard.
// This models an independently arriving reservation, without a provider dispatch or a fake plan.
func (f *quoteSameTX71Fixture) reserveDrift(ctx context.Context, tx pgx.Tx, m scheduleMutation) error {
	if err := scheduling.ValidateChange(m.Change); err != nil {
		return err
	}
	body := scheduleJSON(m)
	w := m.Work
	digest := hashBytes(append([]byte("schedule_change|"+w.Authority.AccountID+"|class|"+w.ClassID+"|"), body...))
	var epoch int64
	if err := tx.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&epoch); err != nil {
		return err
	}
	intent, err := json.Marshal(liveIntent{Epoch: epoch, OperationID: w.OperationID, Kind: "schedule_change", ActorID: w.Authority.AccountID,
		ResourceKind: "class", ResourceID: w.ClassID, RequestHash: hex.EncodeToString(digest), Authority: w.Authority, Request: body})
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body) VALUES($1,'schedule_change',$2,'class',$3,$4,$5,$6)", w.OperationID, w.Authority.AccountID, w.ClassID, epoch, digest, intent); err != nil {
		return err
	}
	if err = f.store.reserveSchedule(ctx, tx, m); err != nil {
		return err
	}
	rows, err := scheduleReservationRows(ctx, tx, "SELECT "+scheduleReservationColumns+" FROM app.schedule_reservations WHERE request_id=$1", w.OperationID)
	if err != nil {
		return err
	}
	if len(rows) != len(scheduleClaims(m)) {
		return errors.New("incomplete prepared reservation")
	}
	for _, row := range rows {
		if _, _, err := scheduleReservationValid(ctx, tx, row, ""); err != nil {
			return err
		}
	}
	return nil
}

func quoteSameTX71Wait(t *testing.T, ctx context.Context, observer *pgx.Conn, waiter, blocker uint32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		if err := observer.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", blocker, waiter).Scan(&blocked); err != nil {
			t.Fatalf("observe exact lock waiter: %v", err)
		}
		if blocked {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("expected backend did not reach its blocker")
		case <-tick.C:
		}
	}
}

type quoteSameTX71Outcome struct {
	quote checkout.Quote
	err   error
}

type quoteSameTX71Run struct {
	gate    *defaultQuoteOffer
	resume  chan struct{}
	pid     chan uint32
	done    chan quoteSameTX71Outcome
	joined  chan struct{}
	cancel  context.CancelFunc
	plans   chan quoteSameTX71Plan
	fixture *quoteSameTX71Fixture
}

type quoteSameTX71Plan struct {
	plan quoteOfferLockPlan
	err  error
}

func (r *quoteSameTX71Run) settle() error {
	r.cancel()
	select {
	case <-r.joined:
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("quote worker did not stop after cancellation")
	}
}

func (r *quoteSameTX71Run) cleanup(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := r.stop(tx.Rollback); err != nil {
		r.fixture.cleanupSafe = false
		t.Errorf("quote cleanup did not settle: %v", err)
	}
}

func (r *quoteSameTX71Run) stop(release func(context.Context) error) error {
	r.cancel()
	err := quoteSameTX71CleanupCall(release)
	return errors.Join(err, r.settle())
}

func quoteSameTX71Start(t *testing.T, parent context.Context, f *quoteSameTX71Fixture, expires time.Time) *quoteSameTX71Run {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	ctx = withLiveAuthorityAnchors(ctx, f.caller, f.student.Account.ID, f.caller)
	r := &quoteSameTX71Run{resume: make(chan struct{}), pid: make(chan uint32, 1), done: make(chan quoteSameTX71Outcome, 1),
		joined: make(chan struct{}), cancel: cancel, plans: make(chan quoteSameTX71Plan, 16), fixture: f}
	prepared := make(chan *defaultQuoteOffer, 1)
	go func() {
		defer close(r.joined)
		q, err := f.payments.createQuote(ctx, f.student, uuid.NewString(), f.request, func(ctx context.Context, snap checkout.QuoteSnapshot) (*defaultQuoteOffer, error) {
			if !expires.IsZero() {
				snap.Quote.ExpiresAt = expires
			}
			g, err := f.repo.prepareOffer(ctx, f.student, snap)
			if err != nil {
				return nil, err
			}
			planAt := g.planAt
			g.planAt = func(ctx context.Context, tx pgx.Tx) (quoteOfferLockPlan, error) {
				select {
				case r.pid <- tx.Conn().PgConn().PID():
				default:
				}
				plan, err := planAt(ctx, tx)
				select {
				case r.plans <- quoteSameTX71Plan{plan, err}:
				default:
				}
				return plan, err
			}
			prepared <- g
			select {
			case <-r.resume:
				return g, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		r.done <- quoteSameTX71Outcome{q, err}
	}()
	t.Cleanup(func() {
		if err := r.settle(); err != nil {
			f.cleanupSafe = false
			t.Error(err)
		}
	})
	select {
	case r.gate = <-prepared:
		return r
	case out := <-r.done:
		t.Fatalf("quote failed before preparation: %v", out.err)
	case <-ctx.Done():
		t.Fatal("quote did not prepare before its deadline")
	}
	return nil
}

func quoteSameTX71Result(t *testing.T, r *quoteSameTX71Run) quoteSameTX71Outcome {
	t.Helper()
	select {
	case out := <-r.done:
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("quote worker did not finish")
		return quoteSameTX71Outcome{}
	}
}

func quoteSameTX71PID(t *testing.T, r *quoteSameTX71Run) uint32 {
	t.Helper()
	select {
	case pid := <-r.pid:
		return pid
	case out := <-r.done:
		t.Fatalf("quote stopped before locking: %v", out.err)
	case <-time.After(3 * time.Second):
		t.Fatal("quote did not enter critical transaction")
	}
	return 0
}

func (f *quoteSameTX71Fixture) expectedActors() []string {
	ids := []string{f.caller, f.student.Account.ID, f.session.Account.ID, f.instructor}
	slices.Sort(ids)
	return slices.Compact(ids)
}
