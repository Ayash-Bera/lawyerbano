package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type liveTestJournal struct {
	mu      sync.Mutex
	records map[string]string
	fail    string
	verify  func()
	record  func(recovery.Evidence)
}

func (j *liveTestJournal) Verify(ctx context.Context, _ int64, want []recovery.Evidence) error {
	j.mu.Lock()
	hook := j.verify
	j.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(want) != len(j.records) {
		return recovery.ErrHeld
	}
	for _, r := range want {
		if j.records[r.OperationID+r.Stage] != string(r.Body) {
			return recovery.ErrHeld
		}
	}
	return nil
}
func (j *liveTestJournal) Record(ctx context.Context, r recovery.Evidence) error {
	if len(r.Body) > 128<<10 || !json.Valid(r.Body) {
		return recovery.ErrConflict
	}
	j.mu.Lock()
	hook := j.record
	j.mu.Unlock()
	if hook != nil {
		hook(r)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.fail == r.Stage {
		return recovery.ErrUnavailable
	}
	key := r.OperationID + r.Stage
	if previous, ok := j.records[key]; ok && previous != string(r.Body) {
		return recovery.ErrConflict
	}
	j.records[key] = string(r.Body)
	return nil
}

type liveTestFixture struct {
	ctx     context.Context
	owner   *pgx.Conn
	store   *LiveStore
	journal *liveTestJournal
	session identity.Session
}

func newLiveTestFixture(t *testing.T) liveTestFixture {
	t.Helper()
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	if err := Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	pool, err := Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := func() {
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := owner.Exec(c, "TRUNCATE app.courses,app.accounts,app.identity_security,app.security_operations,app.financial_operations,app.live_operations CASCADE; UPDATE app.recovery_barrier SET held=true,epoch=1; UPDATE app.live_guard SET revision=1"); err != nil {
			t.Error(err)
		}
	}
	cleanup()
	t.Cleanup(func() { cleanup(); owner.Close(context.Background()) })
	security := &liveTestJournal{records: map[string]string{}}
	accounts := NewIdentityStore(pool, security)
	journal := &liveTestJournal{records: map[string]string{}}
	store := NewLiveStore(pool, accounts, nil, journal, LiveOptions{ProviderAccountID: "local-synthetic-account"})
	id := uuid.NewString()
	now := time.Now().UTC()
	session := identity.Session{ID: uuid.NewString(), Key: identity.Key{Issuer: "https://live.invalid/", Subject: "local|" + id}, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), AccessExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Hour)}
	session.Account.ID = id
	statements := []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO app.accounts(id,provider_issuer,provider_subject,role,email,email_verified,name,phone) VALUES($1,$2,$3,'super_admin','local@example.test',true,'Local staff','+919876543210')", []any{id, session.Key.Issuer, session.Key.Subject}},
		{"INSERT INTO app.authorization_anchors(account_id) VALUES($1)", []any{id}},
		{"INSERT INTO app.identity_security(issuer,subject,exists_at_provider,checked_at) VALUES($1,$2,true,clock_timestamp())", []any{session.Key.Issuer, session.Key.Subject}},
		{"INSERT INTO app.identity_sessions(id,account_id,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at) VALUES($1,$2,$3,$4,'local',$5,$5,$5)", []any{session.ID, id, session.AccessHash[:], []byte("synthetic"), session.AccessExpiresAt}},
		{"UPDATE app.recovery_barrier SET held=false", nil},
	}
	for _, statement := range statements {
		if _, err = owner.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	return liveTestFixture{ctx, owner, store, journal, session}
}
func (f liveTestFixture) auth(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
	_, a, e := f.store.browserActor(ctx, tx, f.session, "super_admin")
	return a, e
}
func (f liveTestFixture) command() liveCommand {
	return liveCommand{ID: uuid.NewString(), Kind: "local_test", ActorID: f.session.Account.ID, ResourceKind: "class", ResourceID: uuid.NewString(), Payload: map[string]string{"title": "Local class"}}
}

func TestDisposableLiveCriticalReplayAndEvidence(t *testing.T) {
	for _, stage := range []string{"", "intent", "applied"} {
		t.Run("receipt_"+stage, func(t *testing.T) {
			f := newLiveTestFixture(t)
			c := f.command()
			calls := 0
			apply := func(context.Context, pgx.Tx) (any, error) { calls++; return map[string]string{"id": c.ResourceID}, nil }
			f.journal.fail = stage
			result, err := f.store.critical(f.ctx, c, f.auth, nil, apply)
			if stage == "" {
				if err != nil || len(result) == 0 || calls != 1 {
					t.Fatal("complete", string(result), calls, err)
				}
			} else {
				if !errors.Is(err, checkout.ErrPending) || result != nil {
					t.Fatal("uncertain receipt", err)
				}
				if err = f.store.CheckHistory(f.ctx); !errors.Is(err, live.ErrRecovery) {
					t.Fatal("pending history", err)
				}
				if _, err = f.store.critical(f.ctx, f.command(), f.auth, nil, apply); !errors.Is(err, live.ErrRecovery) {
					t.Fatal("unresolved predecessor allowed new work", err)
				}
			}
			f.journal.fail = ""
			result, err = f.store.critical(f.ctx, c, f.auth, nil, apply)
			if err != nil || len(result) == 0 || calls != 1 {
				t.Fatal("replay repeated apply", calls, err)
			}
			if err = f.store.CheckHistory(f.ctx); err != nil {
				t.Fatal(err)
			}
			receipt, err := f.store.Operation(f.ctx, f.session, c.ID)
			if err != nil || receipt.Status != "confirmed" || receipt.ResourceID == nil || *receipt.ResourceID != c.ResourceID {
				t.Fatal("receipt binding", receipt, err)
			}
			c.Payload = map[string]string{"title": "Changed"}
			if _, err = f.store.critical(f.ctx, c, f.auth, nil, apply); !errors.Is(err, live.ErrConflict) {
				t.Fatal("changed request", err)
			}
			c.Payload = map[string]string{"title": "Local class"}
			f.journal.mu.Lock()
			delete(f.journal.records, c.ID+"applied")
			f.journal.mu.Unlock()
			if _, err = f.store.critical(f.ctx, c, f.auth, nil, apply); !errors.Is(err, live.ErrRecovery) {
				t.Fatal("missing confirmed evidence", err)
			}
			if calls != 1 {
				t.Fatal("reapplied without evidence")
			}
		})
	}
}

func TestDisposableLiveCompleteReceiptLimit(t *testing.T) {
	for _, extra := range []int{0, 1} {
		t.Run([]string{"boundary", "one_byte_over"}[extra], func(t *testing.T) {
			f := newLiveTestFixture(t)
			c := f.command()
			base := liveOperation{Epoch: 1, Result: []byte(`{"data":""}`)}
			n := (128 << 10) - len(liveReceipt(base)) + extra
			value := strings.Repeat("x", n)
			candidate, err := json.Marshal(liveResult{Data: json.RawMessage(`"` + value + `"`)})
			if err != nil {
				t.Fatal(err)
			}
			base.Result = candidate
			if got := len(liveReceipt(base)); got != (128<<10)+extra {
				t.Fatal("incorrect boundary fixture", got)
			}
			calls := 0
			apply := func(ctx context.Context, tx pgx.Tx) (any, error) {
				calls++
				_, err := tx.Exec(ctx, "UPDATE app.accounts SET name='Receipt boundary applied' WHERE id=$1", f.session.Account.ID)
				return value, err
			}
			for i := 0; i < 2; i++ {
				result, err := f.store.critical(f.ctx, c, f.auth, nil, apply)
				if extra == 0 && (err != nil || len(result) != n+2) {
					t.Fatal("fitting receipt did not confirm/replay", err)
				}
				if extra == 1 && (!errors.Is(err, live.ErrValidation) || result != nil) {
					t.Fatal("oversized receipt did not reject safely", err)
				}
			}
			if calls != 1 {
				t.Fatal("replay repeated domain work", calls)
			}
			var name, state string
			if err = f.owner.QueryRow(f.ctx, "SELECT name FROM app.accounts WHERE id=$1", f.session.Account.ID).Scan(&name); err != nil {
				t.Fatal(err)
			}
			wantName := "Receipt boundary applied"
			if extra == 1 {
				wantName = "Local staff"
			}
			if name != wantName {
				t.Fatal("domain rollback boundary", name)
			}
			if err = f.owner.QueryRow(f.ctx, "SELECT state FROM app.live_operations WHERE id=$1", c.ID).Scan(&state); err != nil || state != "confirmed" {
				t.Fatal("unconfirmable operation", state, err)
			}
			if err = f.store.ReconcileLive(f.ctx); err != nil {
				t.Fatal("receipt recovery", err)
			}
			if _, err = f.store.critical(f.ctx, f.command(), f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return "successor", nil }); err != nil {
				t.Fatal("successor fenced after terminal result", err)
			}
		})
	}
}
func TestDisposableLiveVerificationReleasesGuardsAndRejectsChangedProof(t *testing.T) {
	for _, change := range []string{"none", "revision", "epoch"} {
		t.Run(change, func(t *testing.T) {
			f := newLiveTestFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			f.journal.verify = func() { once.Do(func() { close(entered); <-release }) }
			done := make(chan error, 1)
			var calls atomic.Int32
			go func() {
				_, err := f.store.critical(f.ctx, f.command(), f.auth, nil, func(context.Context, pgx.Tx) (any, error) { calls.Add(1); return nil, nil })
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("verification did not start")
			}
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(f.ctx, "SET LOCAL lock_timeout='250ms'; SELECT singleton FROM app.security_guard FOR UPDATE; SELECT app.lock_recovery_epoch(); SELECT app.lock_live_guard()")
			if err != nil {
				close(release)
				t.Fatal("journal wait retained guards", err)
			}
			if change == "revision" {
				_, err = tx.Exec(f.ctx, "UPDATE app.live_guard SET revision=revision+1")
			}
			if change == "epoch" {
				_, err = tx.Exec(f.ctx, "UPDATE app.recovery_barrier SET epoch=epoch+1")
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			close(release)
			err = <-done
			if change == "none" {
				if err != nil || calls.Load() != 1 {
					t.Fatal("live control", err, calls.Load())
				}
			} else if !errors.Is(err, live.ErrRecovery) || calls.Load() != 0 {
				t.Fatal("stale proof applied", err, calls.Load())
			}
		})
	}
}
func TestDisposableLiveSemanticAuthorityAndFinalClock(t *testing.T) {
	for _, change := range []string{"refresh", "reset", "role", "deadline"} {
		t.Run(change, func(t *testing.T) {
			f := newLiveTestFixture(t)
			c := f.command()
			calls := 0
			apply := func(context.Context, pgx.Tx) (any, error) { calls++; return nil, nil }
			var once sync.Once
			f.journal.record = func(e recovery.Evidence) {
				if e.Stage == "applied" {
					once.Do(func() {
						var sql string
						switch change {
						case "refresh":
							sql = "UPDATE app.identity_security SET revision=revision+1,checked_at=clock_timestamp()"
						case "reset":
							sql = "UPDATE app.identity_security SET password_reset='new-baseline'"
						case "role":
							sql = "UPDATE app.accounts SET role='student'"
						case "deadline":
							sql = "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second'"
						}
						if _, err := f.owner.Exec(f.ctx, sql); err != nil {
							t.Error(err)
						}
					})
				}
			}
			_, err := f.store.critical(f.ctx, c, f.auth, nil, apply)
			if change == "refresh" {
				if err != nil {
					t.Fatal("same-state refresh", err)
				}
			} else if err == nil {
				t.Fatal("changed authority returned result")
			}
			if calls != 1 {
				t.Fatal("apply count", calls)
			}
			if change == "reset" {
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET password_reset_baseline='new-baseline'"); err != nil {
					t.Fatal(err)
				}
				if _, err = f.store.critical(f.ctx, c, f.auth, nil, apply); !errors.Is(err, identity.ErrForbidden) {
					t.Fatal("fresh session revived original authority", err)
				}
			}
		})
	}
}
func TestDisposableLiveCanonicalAbortAndImmutableSchema(t *testing.T) {
	f := newLiveTestFixture(t)
	c := f.command()
	authority, err := withTx(f.ctx, f.store.pool, f.auth)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(c.Payload)
	hash := hashBytes(append([]byte(c.Kind+"|"+c.ActorID+"|"+c.ResourceKind+"|"+c.ResourceID+"|"), body...))
	in, _ := json.Marshal(liveIntent{Epoch: 1, OperationID: c.ID, Kind: c.Kind, ActorID: c.ActorID, ResourceKind: c.ResourceKind, ResourceID: c.ResourceID, RequestHash: hex.EncodeToString(hash), Authority: authority, Request: body})
	if _, err = f.owner.Exec(f.ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body,created_at) VALUES($1,$2,$3,$4,$5,1,$6,$7,clock_timestamp()-interval '3 minutes')", c.ID, c.Kind, c.ActorID, c.ResourceKind, c.ResourceID, hash, in); err != nil {
		t.Fatal(err)
	}
	if err = f.store.ReconcileLive(f.ctx); err != nil {
		t.Fatal("canonical abort", err)
	}
	var state string
	var result []byte
	if err = f.store.pool.QueryRow(f.ctx, "SELECT state,result_body FROM app.live_operations WHERE id=$1", c.ID).Scan(&state, &result); err != nil || state != "confirmed" || !strings.Contains(string(result), "operation_aborted") {
		t.Fatal(state, string(result), err)
	}
	if _, err = f.store.critical(f.ctx, c, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { t.Error("aborted operation applied"); return nil, nil }); !errors.Is(err, live.ErrConflict) {
		t.Fatal("abort replay", err)
	}
	for _, sql := range []string{"DELETE FROM app.live_operations", "UPDATE app.live_operations SET kind='forged'", "UPDATE app.live_operations SET state='prepared',result_body=NULL,confirmed_at=NULL", "UPDATE app.live_operations SET result_body=convert_to('{}','UTF8')", "UPDATE app.live_guard SET revision=revision+1"} {
		if _, err = f.store.pool.Exec(f.ctx, sql); err == nil {
			t.Fatal("runtime changed immutable evidence", sql)
		}
	}
	if _, err = f.store.critical(f.ctx, f.command(), f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return nil, nil }); err != nil {
		t.Fatal("new work after abort", err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for i := len(entries) - 1; i >= 0; i-- {
		name := entries[i].Name()
		if strings.HasSuffix(name, ".down.sql") && name > "000020_zz" {
			body, err := migrations.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, string(body)); err != nil {
				t.Fatal("remove dependent migration in rollback transaction", name, err)
			}
		}
	}
	for _, path := range []string{"migrations/000020_live_foundation.down.sql", "migrations/000020_live_foundation.up.sql"} {
		body, err := migrations.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatal("transactional down/up", path, err)
		}
	}
}

func TestDisposableLiveAfterIntentAuthorityAndEvidence(t *testing.T) {
	for _, change := range []string{"role", "security_evidence", "live_evidence"} {
		t.Run(change, func(t *testing.T) {
			f := newLiveTestFixture(t)
			prior := f.command()
			if _, err := f.store.critical(f.ctx, prior, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return nil, nil }); err != nil {
				t.Fatal(err)
			}
			command := f.command()
			f.journal.record = func(e recovery.Evidence) {
				if e.Stage != "intent" || e.OperationID != command.ID {
					return
				}
				switch change {
				case "role":
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='student'"); err != nil {
						t.Error(err)
					}
				case "security_evidence":
					journal := f.store.accounts.journal.(*liveTestJournal)
					journal.mu.Lock()
					journal.records["unexpected"] = "orphan"
					journal.mu.Unlock()
				case "live_evidence":
					f.journal.mu.Lock()
					delete(f.journal.records, prior.ID+"applied")
					f.journal.mu.Unlock()
				}
			}
			calls := 0
			data, err := f.store.critical(f.ctx, command, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { calls++; return nil, nil })
			if err == nil || calls != 0 || len(data) != 0 {
				t.Fatal("changed authority/evidence applied", calls, err)
			}
		})
	}
}
