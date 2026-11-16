package db_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/leads"
	"github.com/golang-migrate/migrate/v4/database"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDisposableDatabase(t *testing.T) {
	ownerURL := os.Getenv("TEST_MIGRATION_DATABASE_URL")
	runtimeURL := os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("integration requires the disposable loopback test database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- db.Migrate(ctx, ownerURL) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeSimpleProtocol {
		t.Fatal("runtime must use simple protocol")
	}
	if _, err := pool.Exec(ctx, "CREATE TABLE app.forbidden(id int)"); err == nil {
		t.Fatal("runtime can create tables")
	}
	var publicAccounts bool
	if err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_namespace n CROSS JOIN LATERAL aclexplode(n.nspacl) a WHERE n.nspname='app' AND a.grantee=0 AND a.privilege_type='USAGE')").Scan(&publicAccounts); err != nil || publicAccounts {
		t.Fatal("private backend schema exposed to PUBLIC", err)
	}
	var backendAccounts int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM app.accounts").Scan(&backendAccounts); err != nil {
		t.Fatal("trusted identity repository cannot read accounts", err)
	}
	if _, err := pool.Exec(ctx, "SELECT * FROM app.courses"); err != nil {
		t.Fatal("trusted catalogue repository cannot read drafts", err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM app.courses"); err == nil {
		t.Fatal("runtime can hard-delete courses")
	}
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	elevated, err := db.Open(ctx, ownerURL)
	if err == nil {
		elevated.Close()
		t.Fatal("schema owner accepted as runtime")
	}
	_, err = owner.Exec(ctx, `INSERT INTO app.courses(id,slug,title,summary,description,published) VALUES
 ('00000000-0000-0000-0000-000000000001','course-a','Course A','Summary','Description',true),
 ('00000000-0000-0000-0000-000000000002','course-b','Course B','Summary','Description',true),
 ('00000000-0000-0000-0000-000000000003','draft-course','Draft','Private','Private',false);
 INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at,price_paise,published) VALUES
 ('10000000-0000-0000-0000-000000000001','00000000-0000-0000-0000-000000000001','Future',now()+interval '2 days',now()-interval '1 day',now()+interval '1 day',123400,true),
 ('10000000-0000-0000-0000-000000000002','00000000-0000-0000-0000-000000000001','Closed',now()+interval '2 days',now()-interval '2 days',now()-interval '1 day',123400,true),
 ('10000000-0000-0000-0000-000000000003','00000000-0000-0000-0000-000000000001','Started',now()-interval '1 hour',now()-interval '2 days',now()+interval '1 day',123400,true)`)
	if err != nil {
		t.Fatal(err)
	}
	store := db.NewStore(pool, []byte(strings.Repeat("x", 32)))
	if _, err = owner.Exec(ctx, "UPDATE app.courses SET content_approval_ref='local-test-content-evidence' WHERE published"); err != nil {
		t.Fatal(err)
	}
	page, err := store.List(ctx, catalog.Query{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Courses) != 1 || page.Courses[0].Slug != "course-a" || page.NextCursor == nil || len(page.Courses[0].Batches) != 0 {
		t.Fatalf("unexpected page: %+v", page)
	}
	after, err := catalog.DecodeCursor(*page.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	page, err = store.List(ctx, catalog.Query{Limit: 1, After: after})
	if err != nil || len(page.Courses) != 1 || page.Courses[0].Slug != "course-b" || page.NextCursor != nil {
		t.Fatalf("second page: %+v %v", page, err)
	}
	if _, err := store.Find(ctx, "draft-course"); !errors.Is(err, catalog.ErrNotFound) {
		t.Fatal("draft leaked")
	}
	var accepted int
	var lock sync.Mutex
	errs = make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.Create(ctx, leads.Input{Name: "Local Test", Phone: "+919476261576"}, "127.0.0.1")
			if err == nil {
				lock.Lock()
				accepted++
				lock.Unlock()
			} else if !errors.Is(err, leads.ErrRateLimited) {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if accepted != 3 {
		t.Fatalf("concurrent contact cap: got %d", accepted)
	}
	var count int
	if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.callback_requests").Scan(&count); err != nil || count != 3 {
		t.Fatalf("persisted callbacks: %d %v", count, err)
	}
	if _, err := store.Create(ctx, leads.Input{Name: "Local Test", Phone: "+919476261577", CourseSlug: "draft-course"}, "127.0.0.2"); !errors.Is(err, leads.ErrCourseUnavailable) {
		t.Fatal("draft callback reference allowed")
	}
	if err := store.EnqueueCleanup(ctx); err != nil {
		t.Fatal(err)
	}
	message, err := store.Next(ctx)
	if err != nil || message == nil || message.Kind != "prune_rate_windows" {
		t.Fatalf("PGMQ read: %v %v", message, err)
	}
	revision, done, err := store.ClaimAttempt(ctx, message.OperationKey)
	if err != nil || done {
		t.Fatalf("claim: %d %v %v", revision, done, err)
	}
	if _, _, err := store.ClaimAttempt(ctx, message.OperationKey); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("live lease stolen")
	}
	if _, err := owner.Exec(ctx, "UPDATE app.job_attempts SET lease_until=now()-interval '1 second' WHERE operation_key=$1", message.OperationKey); err != nil {
		t.Fatal(err)
	}
	newer, _, err := store.ClaimAttempt(ctx, message.OperationKey)
	if err != nil || newer <= revision {
		t.Fatal("expired lease not replaced")
	}
	if err := store.CompleteCleanup(ctx, message.OperationKey, revision); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("stale attempt committed")
	}
	if err := store.CompleteCleanup(ctx, message.OperationKey, newer); err != nil {
		t.Fatal(err)
	}
	if err := store.HandleJob(ctx, *message); err != nil {
		t.Fatalf("duplicate job: %v", err)
	}
	if err := store.Archive(ctx, *message); err != nil {
		t.Fatal(err)
	}

	var poisonID int64
	if err := owner.QueryRow(ctx, `SELECT pgmq.send('lawyerbano_jobs','{"kind":"unknown"}'::jsonb)`).Scan(&poisonID); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueCleanup(ctx); err != nil {
		t.Fatal(err)
	}
	poison, err := store.Next(ctx)
	if !errors.Is(err, jobs.ErrInvalidContract) || poison == nil || poison.ID != poisonID || poison.ReadCount != 1 {
		t.Fatalf("poison metadata lost: %+v %v", poison, err)
	}
	if err := store.Fail(ctx, *poison, "invalid_contract", true); err != nil {
		t.Fatal(err)
	}
	valid, err := store.Next(ctx)
	if err != nil || valid == nil || valid.Kind != "prune_rate_windows" {
		t.Fatalf("poison blocked valid delivery: %+v %v", valid, err)
	}
	if err := store.HandleJob(ctx, *valid); err != nil {
		t.Fatal(err)
	}
	if err := store.Archive(ctx, *valid); err != nil {
		t.Fatal(err)
	}
	var retryID int64
	if err := owner.QueryRow(ctx, `SELECT pgmq.send('lawyerbano_jobs','{"kind":"prune_rate_windows","operation_key":"retry-test"}'::jsonb)`).Scan(&retryID); err != nil {
		t.Fatal(err)
	}
	var previous *jobs.Message
	for delivery := 1; delivery <= jobs.MaxDeliveries; delivery++ {
		msg, err := store.Next(ctx)
		if err != nil || msg == nil || msg.ID != retryID || msg.ReadCount != delivery {
			t.Fatalf("retry metadata: %+v %v", msg, err)
		}
		if previous != nil {
			if err := store.Fail(ctx, *previous, "handler_failed", true); !errors.Is(err, db.ErrStaleAttempt) {
				t.Fatalf("stale delivery archived current job: %v", err)
			}
		}
		if err := store.Fail(ctx, *msg, "handler_failed", delivery == jobs.MaxDeliveries); err != nil {
			t.Fatal(err)
		}
		previous = msg
		if _, err := owner.Exec(ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=now()-interval '1 second' WHERE msg_id=$1", retryID); err != nil {
			t.Fatal(err)
		}
	}
	if msg, err := store.Next(ctx); err != nil || msg != nil {
		t.Fatalf("exhausted delivery remains live: %+v %v", msg, err)
	}
	if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.job_failures WHERE terminal AND ((msg_id=$1 AND reason='invalid_contract' AND read_count=1) OR (msg_id=$2 AND reason='handler_failed' AND read_count=5))", poisonID, retryID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("durable failure receipts: %d %v", count, err)
	}
	if _, err := pool.Exec(ctx, "SELECT * FROM app.job_failures"); err == nil {
		t.Fatal("runtime reads private failure archive")
	}
	state, err := store.State(ctx)
	if err != nil || !state.Held {
		t.Fatal("recovery barrier opened without journal")
	}

	t.Run("transaction timeout survives missing startup parameters", func(t *testing.T) {
		isolated, err := db.Open(ctx, runtimeURL)
		if err != nil {
			t.Fatal(err)
		}
		defer isolated.Close()
		if _, err := isolated.Exec(ctx, "SET statement_timeout=0; SET lock_timeout=0"); err != nil {
			t.Fatal(err)
		}
		blocker, err := owner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback(context.Background())
		if _, err := blocker.Exec(ctx, "LOCK TABLE app.courses IN ACCESS EXCLUSIVE MODE"); err != nil {
			t.Fatal(err)
		}
		bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		started := time.Now()
		_, err = db.NewStore(isolated, []byte(strings.Repeat("x", 32))).Find(bounded, "course-a")
		var pgErr *pgconn.PgError
		if time.Since(started) > 8*time.Second || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("transaction lock budget not enforced: elapsed=%v error=%v", time.Since(started), err)
		}
		short, cancelShort := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancelShort()
		started = time.Now()
		_, err = db.NewStore(isolated, []byte(strings.Repeat("x", 32))).Find(short, "course-a")
		if err == nil || time.Since(started) > 2*time.Second {
			t.Fatalf("caller cancellation ignored: %v", err)
		}
	})
	t.Run("initial migration lock honors cancellation", func(t *testing.T) {
		lockID, err := database.GenerateAdvisoryLockId("lawyerbano_test", "public", "schema_migrations")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := owner.Exec(ctx, "SELECT pg_advisory_lock($1)", lockID); err != nil {
			t.Fatal(err)
		}
		defer owner.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", lockID)
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		started := time.Now()
		err = db.Migrate(short, ownerURL)
		if err == nil || time.Since(started) > 2*time.Second {
			t.Fatalf("initial migration lock ignored cancellation: elapsed=%v err=%v", time.Since(started), err)
		}
	})
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := owner.Exec(cleanup, "UPDATE public.schema_migrations SET dirty=false"); err != nil {
			t.Error("restore disposable migration state", err)
		}
	}()
	if _, err := owner.Exec(ctx, "UPDATE public.schema_migrations SET dirty=true"); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, ownerURL); err == nil {
		t.Fatal("dirty migration accepted")
	}
}
