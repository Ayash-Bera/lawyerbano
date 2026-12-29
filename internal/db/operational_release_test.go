package db_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type operationalTestJournal struct {
	*testEvidence
	verifies atomic.Int64
	final    func(context.Context) error
}

func (j *operationalTestJournal) Verify(ctx context.Context, epoch int64, records []recovery.Evidence) error {
	if err := j.testEvidence.Verify(ctx, epoch, records); err != nil {
		return err
	}
	if j.verifies.Add(1) == 4 && j.final != nil {
		return j.final(ctx)
	}
	return nil
}

type operationalFixture struct {
	ctx      context.Context
	owner    *pgx.Conn
	pool     *pgxpool.Pool
	accounts *db.IdentityStore
	store    *db.OperationalStore
	session  identity.Session
	journal  *operationalTestJournal
}

func newOperationalFixture(t *testing.T) operationalFixture {
	t.Helper()
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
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
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_, err := owner.Exec(cleanup, "TRUNCATE app.accounts,app.identity_security,app.security_operations,app.operational_observations CASCADE; UPDATE app.security_guard SET bootstrap_complete=false; UPDATE app.recovery_barrier SET held=true,epoch=1")
		if err != nil {
			t.Error(err)
		}
		if err := owner.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	f := operationalFixture{ctx: ctx, owner: owner, pool: pool, journal: &operationalTestJournal{testEvidence: &testEvidence{records: map[string]string{}}}}
	f.accounts = db.NewIdentityStore(pool, f.journal)
	f.store = db.NewOperationalStore(pool, f.accounts)
	f.exec(t, "TRUNCATE app.accounts,app.identity_security,app.security_operations,app.operational_observations CASCADE; UPDATE app.security_guard SET bootstrap_complete=false; UPDATE app.recovery_barrier SET held=false,epoch=1")
	now := time.Now().UTC()
	key := identity.Key{Issuer: "https://operations.invalid/", Subject: "local|" + uuid.NewString()}
	security, err := f.accounts.EnsureSecurity(ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	})
	if err != nil {
		t.Fatalf("prepare operational security: %v", err)
	}
	f.session, err = f.accounts.CreateSession(ctx, identity.LoginSession{AccessIssuedAt: now, Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true, Name: "Local operations"}, SecurityRevision: security.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("local-test-only"), CSRFToken: "local", AccessExpiresAt: now.Add(time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}})
	if err != nil {
		t.Fatalf("create operational session: %v", err)
	}
	f.exec(t, "UPDATE app.accounts SET name='Local operations',phone='+919876543210' WHERE id=$1", f.session.Account.ID)
	if _, err := f.accounts.Bootstrap(ctx, f.session.Account.ID, uuid.NewString()); err != nil {
		t.Fatalf("bootstrap operational account: %v", err)
	}
	f.exec(t, "UPDATE app.recovery_barrier SET held=false")
	if err := f.store.WriteObservation(ctx, observability.Observation{Key: observability.Key{Signal: observability.WorkerHeartbeat, Component: observability.Main}, Value: 1, ObservedAt: now.Add(-time.Second), Complete: true}); err != nil {
		t.Fatal(err)
	}
	f.journal.verifies.Store(0)
	return f
}

func (f operationalFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, time.Second)
	defer cancel()
	if _, err := f.owner.Exec(ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f operationalFixture) request(ctx context.Context) <-chan *httptest.ResponseRecorder {
	router := chi.NewRouter()
	api.MountOperations(router, &api.IdentityOptions{Service: financeWireAuth{accounts: f.accounts, session: f.session}, Accounts: f.accounts}, &api.OperationalOptions{Repository: f.store, Rules: []observability.Rule{{Key: observability.Key{Signal: observability.WorkerHeartbeat, Component: observability.Main}, Threshold: 10, MaxAge: 30 * time.Second}}})
	request := httptest.NewRequest(http.MethodGet, "/v1/operations/signals", nil).WithContext(ctx)
	request.AddCookie(&http.Cookie{Name: "lb_session", Value: "wire-local-" + f.session.ID})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		done <- response
	}()
	return done
}

func (f operationalFixture) pauseFinal(t *testing.T) (<-chan struct{}, chan<- struct{}) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	f.journal.final = func(ctx context.Context) error {
		close(entered)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return entered, release
}

func operationalEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("final journal verification not reached")
	}
}

func operationalResponse(t *testing.T, done <-chan *httptest.ResponseRecorder, want int, code string) {
	t.Helper()
	select {
	case response := <-done:
		if response.Code != want || !strings.Contains(response.Body.String(), code) {
			t.Fatalf("response %d %s", response.Code, response.Body.String())
		}
		if !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("operational response cached")
		}
		if want != 200 && strings.Contains(response.Body.String(), `"signals"`) {
			t.Fatal("denied response exposed buffered snapshot")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bounded operational response did not finish")
	}
}

func TestDisposableOperationalFinalJournal(t *testing.T) {
	for _, tc := range []struct {
		name, query, code string
		status            int
	}{
		{"fresh", "SELECT 1", `"evidence":"fresh"`, 200},
		{"same epoch hold", "UPDATE app.recovery_barrier SET held=true", "recovery_unavailable", 503},
		{"epoch drift", "UPDATE app.recovery_barrier SET epoch=epoch+1", "recovery_unavailable", 503},
		{"proof drift", "UPDATE app.security_operations SET result_body=convert_to('{\"test_drift\":true}','UTF8') WHERE id=(SELECT id FROM app.security_operations ORDER BY id LIMIT 1)", "recovery_unavailable", 503},
		{"original hash drift", "UPDATE app.security_operations SET request_hash=decode(repeat('01',32),'hex') WHERE id=(SELECT id FROM app.security_operations ORDER BY id LIMIT 1)", "recovery_unavailable", 503},
		{"original actor drift", "UPDATE app.security_operations SET actor_id='00000000-0000-4000-8000-000000000001' WHERE id=(SELECT id FROM app.security_operations ORDER BY id LIMIT 1)", "recovery_unavailable", 503},
		{"original result bytes drift", "UPDATE app.security_operations SET result_body=convert_to(' ','UTF8')||result_body WHERE id=(SELECT id FROM app.security_operations ORDER BY id LIMIT 1)", "recovery_unavailable", 503},
		{"role changed", "UPDATE app.accounts SET role='admin' WHERE role='super_admin'", "forbidden", 403},
		{"revoked", "UPDATE app.identity_sessions SET revoked=true", "session_stale", 401},
		{"generation changed", "UPDATE app.identity_sessions SET generation=generation+1", "session_stale", 401},
		{"token changed", "UPDATE app.identity_sessions SET access_hash=decode(repeat('02',32),'hex')", "session_stale", 401},
		{"blocked", "UPDATE app.accounts SET blocked=true WHERE role='super_admin'", "session_stale", 401},
		{"unverified", "UPDATE app.accounts SET email_verified=false WHERE role='super_admin'", "forbidden", 403},
		{"profile incomplete", "UPDATE app.accounts SET phone='' WHERE role='super_admin'", "forbidden", 403},
		{"security stale", "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '10 minutes'", "identity_unavailable", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOperationalFixture(t)
			entered, release := f.pauseFinal(t)
			done := f.request(f.ctx)
			operationalEntered(t, entered)
			f.exec(t, tc.query)
			close(release)
			operationalResponse(t, done, tc.status, tc.code)
		})
	}
}

func TestDisposableOperationalFinalSQLWait(t *testing.T) {
	for _, lifetime := range []string{"fresh", "access_expires_at", "absolute_expires_at", "idle_expires_at", "original_idle"} {
		t.Run(lifetime, func(t *testing.T) {
			f := newOperationalFixture(t)
			deadline := time.Now().UTC().Add(time.Second)
			column := lifetime
			if column == "original_idle" {
				column = "idle_expires_at"
			}
			if column != "fresh" {
				f.exec(t, "UPDATE app.identity_sessions SET "+column+"=$1", deadline)
			}
			entered, release := f.pauseFinal(t)
			done := f.request(f.ctx)
			operationalEntered(t, entered)
			if !time.Now().Before(deadline) {
				t.Fatal("session expired before final SQL wait")
			}
			if lifetime == "original_idle" {
				f.exec(t, "UPDATE app.identity_sessions SET idle_expires_at=clock_timestamp()+interval '30 minutes'")
			}
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(f.ctx)
			if _, err = tx.Exec(f.ctx, "SELECT issuer FROM app.identity_security FOR UPDATE"); err != nil {
				t.Fatal(err)
			}
			close(release)
			reached := false
			for range 100 {
				var waiting bool
				err = f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pid<>pg_backend_pid() AND usename=current_user AND wait_event_type='Lock' AND query LIKE '%identity_security%FOR SHARE%')`).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				if waiting {
					reached = true
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !reached {
				t.Fatal("post-session final SQL wait not reached")
			}
			if lifetime != "fresh" {
				timer := time.NewTimer(time.Until(deadline) + 20*time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-f.ctx.Done():
					t.Fatal(f.ctx.Err())
				}
				var expired bool
				if err := tx.QueryRow(f.ctx, "SELECT clock_timestamp()>$1", deadline).Scan(&expired); err != nil || !expired {
					t.Fatal("deadline did not pass at reached wait", err)
				}
			}
			if err := tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			if lifetime == "fresh" {
				operationalResponse(t, done, 200, `"evidence":"fresh"`)
			} else {
				operationalResponse(t, done, 401, "session_stale")
			}
		})
	}
}

func TestDisposableOperationalReleaseCancellation(t *testing.T) {
	f := newOperationalFixture(t)
	entered, _ := f.pauseFinal(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	done := f.request(ctx)
	operationalEntered(t, entered)
	cancel()
	operationalResponse(t, done, 503, "recovery_unavailable")
}

func TestDisposableOperationalReleaseDeadline(t *testing.T) {
	f := newOperationalFixture(t)
	entered, _ := f.pauseFinal(t)
	ctx, cancel := context.WithTimeout(f.ctx, 300*time.Millisecond)
	defer cancel()
	done := f.request(ctx)
	operationalEntered(t, entered)
	operationalResponse(t, done, 503, "recovery_unavailable")
	if ctx.Err() != context.DeadlineExceeded {
		t.Fatal("final verification did not preserve caller deadline")
	}
}
