package db

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func scheduleNow(t *testing.T, f liveTestFixture) time.Time {
	t.Helper()
	var now time.Time
	if err := f.owner.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now.UTC()
}

func scheduleReadyHost(t *testing.T, f liveTestFixture, account, user string) (string, string) {
	t.Helper()
	id, request := uuid.NewString(), uuid.NewString()
	if _, err := f.store.ChangeHost(f.ctx, f.session, request, id, scheduling.HostChange{AccountID: account, ProviderUserID: user, Label: "Synthetic host", Enabled: true, Reason: "Local reservation fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordHostFacts(f.ctx, request, scheduleFacts(t, f, user)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetHostReadiness(f.ctx, f.session, uuid.NewString(), id, scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: scheduleNow(t, f), ApprovalReference: "synthetic-approval", Reason: "Local storage observation"}); err != nil {
		t.Fatal(err)
	}
	return id, request
}

func TestDisposableScheduleHostReplayAfterWait(t *testing.T) {
	for _, method := range []string{"change", "readiness"} {
		for _, expiry := range []string{"current", "session", "security", "host_security"} {
			t.Run(method+"/"+expiry, func(t *testing.T) {
				f := newLiveTestFixture(t)
				id, request := uuid.NewString(), uuid.NewString()
				hostAccount := f.session.Account.ID
				if expiry == "host_security" {
					hostAccount = scheduleAccount(t, f, "instructor")
				}
				change := scheduling.HostChange{AccountID: hostAccount, ProviderUserID: "wait-host", Label: "Wait host", Enabled: true, Reason: "Current authority fixture"}
				if _, err := f.store.ChangeHost(f.ctx, f.session, request, id, change); err != nil {
					t.Fatal(err)
				}
				replay := func(ctx context.Context) error {
					_, err := f.store.ChangeHost(ctx, f.session, request, id, change)
					return err
				}
				if method == "readiness" {
					approval := scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: scheduleNow(t, f), ApprovalReference: "wait-approval", Reason: "Current readiness fixture"}
					request = uuid.NewString()
					if _, err := f.store.SetHostReadiness(f.ctx, f.session, request, id, approval); err != nil {
						t.Fatal(err)
					}
					replay = func(ctx context.Context) error {
						_, err := f.store.SetHostReadiness(ctx, f.session, request, id, approval)
						return err
					}
				}
				var before int
				if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&before); err != nil {
					t.Fatal(err)
				}
				boundary := scheduleNow(t, f).Add(2 * time.Second)
				if expiry == "session" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", f.session.ID, boundary); err != nil {
						t.Fatal(err)
					}
				} else if expiry == "security" || expiry == "host_security" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security s SET checked_at=$2 FROM app.accounts a WHERE a.id=$1 AND s.issuer=a.provider_issuer AND s.subject=a.provider_subject", hostAccount, boundary.Add(-5*time.Minute)); err != nil {
						t.Fatal(err)
					}
				}
				locker, err := pgx.Connect(f.ctx, f.owner.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				defer locker.Close(f.ctx)
				tx, err := locker.Begin(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(f.ctx)
				if err = scheduleLocks(f.ctx, tx, "host:"+id); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(f.ctx)
				done, joined := make(chan error, 1), false
				defer func() {
					cancel()
					_ = tx.Rollback(f.ctx)
					if !joined {
						<-done
					}
				}()
				go func() { done <- replay(ctx) }()
				deadline := time.Now().Add(time.Second)
				for {
					var waiting bool
					if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND $1=ANY(pg_blocking_pids(pid)))", locker.PgConn().PID()).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					if waiting {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("replay did not wait on host resource")
					}
					time.Sleep(10 * time.Millisecond)
				}
				if expiry != "current" {
					for scheduleNow(t, f).Before(boundary.Add(20 * time.Millisecond)) {
						time.Sleep(10 * time.Millisecond)
					}
				}
				if err = tx.Commit(f.ctx); err != nil {
					t.Fatal(err)
				}
				err, joined = <-done, true
				switch expiry {
				case "current":
					if err != nil {
						t.Fatalf("current replay: %v", err)
					}
				case "session":
					if !errors.Is(err, identity.ErrSessionStale) {
						t.Fatalf("expired session replay: %v", err)
					}
				case "security", "host_security":
					if !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrSecurityUnavailable) {
						t.Fatalf("expired security replay: %v", err)
					}
				}
				var after int
				if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&after); err != nil || before != after {
					t.Fatalf("replay mutated operation history: %d %d %v", before, after, err)
				}
			})
		}
	}
}

func TestDisposableScheduleHostReceiptAndAbort(t *testing.T) {
	f := newLiveTestFixture(t)
	id, request := uuid.NewString(), uuid.NewString()
	change := scheduling.HostChange{AccountID: f.session.Account.ID, ProviderUserID: "receipt-host", Label: "Synthetic host", Enabled: true, Reason: "Local receipt fixture"}
	f.journal.fail = "intent"
	if _, err := f.store.ChangeHost(f.ctx, f.session, request, id, change); !errors.Is(err, checkout.ErrPending) {
		t.Fatalf("intent failure: %v", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.host_accounts").Scan(&count); err != nil || count != 0 {
		t.Fatalf("visible before receipt: %d %v", count, err)
	}
	if _, err := f.store.ChangeHost(f.ctx, f.session, uuid.NewString(), id, change); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("unresolved successor: %v", err)
	}
	// The operator ages only this disposable operation to exercise canonical abort.
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations DISABLE TRIGGER live_operation_immutable"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", request); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations ENABLE TRIGGER live_operation_immutable"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.fail = ""
	if err := f.store.ReconcileLive(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ChangeHost(f.ctx, f.session, request, id, change); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("aborted key revived: %v", err)
	}
	if _, err := f.store.ChangeHost(f.ctx, f.session, uuid.NewString(), id, change); err != nil {
		t.Fatalf("explicit successor: %v", err)
	}
}

func TestDisposableScheduleHostRefresh(t *testing.T) {
	for _, capacity := range []int{100, 101} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			f := newLiveTestFixture(t)
			id, _ := scheduleReadyHost(t, f, f.session.Account.ID, "refresh-host")
			if _, err := f.store.accounts.EnsureSecurity(f.ctx, f.session.Key, scheduleNow(t, f), 0, func(context.Context) (identity.SecurityState, error) {
				return identity.SecurityState{Exists: true}, nil
			}); err != nil {
				t.Fatal(err)
			}
			h, err := f.store.Host(f.ctx, f.session, id)
			if err != nil || h.Status != "ready" {
				t.Fatalf("harmless security refresh: %+v %v", h, err)
			}
			request := uuid.NewString()
			if _, err = f.store.ChangeHost(f.ctx, f.session, request, id, scheduling.HostChange{ExpectedRevision: 1, AccountID: f.session.Account.ID, ProviderUserID: "refresh-host", Label: "Refreshed host", Enabled: true, Reason: "Refresh current provider facts"}); err != nil {
				t.Fatal(err)
			}
			facts := scheduleFacts(t, f, "refresh-host")
			facts.Capacity = &capacity
			if err = f.store.RecordHostFacts(f.ctx, request, facts); err != nil {
				t.Fatal(err)
			}
			h, err = f.store.Host(f.ctx, f.session, id)
			if err != nil {
				t.Fatal(err)
			}
			if capacity == 100 && (h.Status != "ready" || h.StorageAvailable == nil || !*h.StorageAvailable) {
				t.Fatalf("same capacity lost approval: %+v", h)
			}
			if capacity != 100 && (h.Status == "ready" || h.StorageAvailable != nil) {
				t.Fatalf("changed capacity retained approval: %+v", h)
			}
		})
	}
}

func TestDisposableScheduleHostResetRefresh(t *testing.T) {
	f := newLiveTestFixture(t)
	id, _ := scheduleReadyHost(t, f, f.session.Account.ID, "reset-host")
	marker := "reset-" + uuid.NewString()
	security, err := f.store.accounts.EnsureSecurity(f.ctx, f.session.Key, scheduleNow(t, f), 0, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true, PasswordReset: marker}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Host(f.ctx, f.session, id); err == nil {
		t.Fatal("old session survived reset")
	}
	login := f.session
	login.ID = uuid.NewString()
	login.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	login.RefreshCiphertext = []byte("synthetic-reauthentication")
	login.CSRFToken = "local"
	login.PasswordResetBaseline = marker
	f.session, err = f.store.accounts.CreateSession(f.ctx, identity.LoginSession{
		Profile:          identity.Profile{Key: login.Key, Email: "local@example.test", EmailVerified: true, Name: "Local staff"},
		SecurityRevision: security.Revision, Session: login,
		AccessIssuedAt: scheduleNow(t, f),
	})
	if err != nil {
		t.Fatal(err)
	}
	request := uuid.NewString()
	change := scheduling.HostChange{ExpectedRevision: 1, AccountID: f.session.Account.ID, ProviderUserID: "reset-host", Label: "Refreshed host", Enabled: true, Reason: "Refresh after verified reset"}
	if _, err = f.store.ChangeHost(f.ctx, f.session, request, id, change); err != nil {
		t.Fatal(err)
	}
	h, err := f.store.Host(f.ctx, f.session, id)
	if err != nil || h.StorageAvailable != nil || h.Status != "unchecked" {
		t.Fatalf("approval after reset: %+v %v", h, err)
	}
	page, err := f.store.Hosts(f.ctx, f.session, "", 100)
	if err != nil || len(page.Hosts) != 1 || page.Hosts[0].StorageAvailable != nil {
		t.Fatalf("host list after reset: %+v %v", page, err)
	}
	check, err := f.store.LoadHostCheck(f.ctx, request)
	if err != nil || check.Authority.PasswordReset != marker {
		t.Fatalf("new check baseline: %+v %v", check, err)
	}
	if err = f.store.RecordHostFacts(f.ctx, request, scheduleFacts(t, f, "reset-host")); err != nil {
		t.Fatal(err)
	}
	h, err = f.store.Host(f.ctx, f.session, id)
	if err != nil || h.StorageAvailable != nil || h.Status == "ready" {
		t.Fatalf("same capacity revived old approval: %+v %v", h, err)
	}
	if _, err = f.store.SetHostReadiness(f.ctx, f.session, uuid.NewString(), id, scheduling.HostReadiness{ExpectedRevision: 2, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: scheduleNow(t, f), ApprovalReference: "fresh-reset-approval", Reason: "Approve current identity binding"}); err != nil {
		t.Fatal(err)
	}
	h, err = f.store.Host(f.ctx, f.session, id)
	if err != nil || h.Status != "ready" || h.StorageAvailable == nil || !*h.StorageAvailable {
		t.Fatalf("fresh readiness: %+v %v", h, err)
	}
	change.ExpectedRevision = 2
	request = uuid.NewString()
	if _, err = f.store.ChangeHost(f.ctx, f.session, request, id, change); err != nil {
		t.Fatalf("subsequent explicit refresh: %v", err)
	}
	if err = f.store.RecordHostFacts(f.ctx, request, scheduleFacts(t, f, "reset-host")); err != nil {
		t.Fatal(err)
	}
	h, err = f.store.Host(f.ctx, f.session, id)
	if err != nil || h.Status != "ready" {
		t.Fatalf("unchanged baseline lost new approval: %+v %v", h, err)
	}
}

func TestDisposableScheduleHostAuthorityDuringIntent(t *testing.T) {
	f := newLiveTestFixture(t)
	id, request := uuid.NewString(), uuid.NewString()
	f.journal.record = func(e recovery.Evidence) {
		if e.OperationID == request && e.Stage == "intent" {
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
				t.Error(err)
			}
		}
	}
	_, err := f.store.ChangeHost(f.ctx, f.session, request, id, scheduling.HostChange{AccountID: f.session.Account.ID, ProviderUserID: "blocked-host", Label: "Synthetic host", Enabled: true, Reason: "Authority change fixture"})
	if !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrSessionStale) {
		t.Fatalf("authority lost during intent: %v", err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.host_accounts").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unauthorized host appeared: %d %v", count, err)
	}
}

func TestDisposableScheduleHostHistoryAndPrivileges(t *testing.T) {
	f := newLiveTestFixture(t)
	id, request := scheduleReadyHost(t, f, f.session.Account.ID, "history-host")
	f.journal.mu.Lock()
	receipt := f.journal.records[request+"applied"]
	delete(f.journal.records, request+"applied")
	f.journal.mu.Unlock()
	h, err := f.store.Host(f.ctx, f.session, id)
	if err != nil || h.Status != "held" {
		t.Fatalf("metadata under missing history: %+v %v", h, err)
	}
	if _, err = f.store.LoadHostCheck(f.ctx, request); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("work without applied evidence: %v", err)
	}
	f.journal.mu.Lock()
	f.journal.records[request+"applied"] = receipt
	f.journal.mu.Unlock()
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.host_requests SET body=body WHERE operation_id=$1", request); err == nil {
		t.Fatal("owner mutated immutable history")
	}
	if _, err = f.store.pool.Exec(f.ctx, "DELETE FROM app.host_accounts WHERE id=$1", id); err == nil {
		t.Fatal("runtime deleted host")
	}
	if _, err = f.store.pool.Exec(f.ctx, "UPDATE app.host_observations SET body=body"); err == nil {
		t.Fatal("runtime mutated observation")
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for i := len(entries) - 1; i >= 0; i-- {
		name := entries[i].Name()
		if strings.HasSuffix(name, ".down.sql") && name > "000021_zz" {
			body, err := migrations.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, string(body)); err != nil {
				t.Fatal("remove dependent migration in rollback transaction", name, err)
			}
		}
	}
	for _, path := range []string{"migrations/000021_scheduling.down.sql", "migrations/000021_scheduling.up.sql"} {
		body, err := migrations.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatalf("transaction down/up: %v", err)
		}
	}
}

func scheduleFacts(t *testing.T, f liveTestFixture, user string) live.HostFacts {
	t.Helper()
	yes, capacity := true, 100
	return live.HostFacts{UserID: user, AccountID: f.store.options.ProviderAccountID, Email: user + "@example.test", Active: true, Licensed: true, Capacity: &capacity,
		CloudRecording: &yes, AutomaticCloudRecording: &yes, ParticipantNotice: &yes, HostConfirmation: &yes, VoiceNotice: &yes, ObservedAt: scheduleNow(t, f)}
}

func TestDisposableScheduleHostReadiness(t *testing.T) {
	f := newLiveTestFixture(t)
	opID, hostID := uuid.NewString(), uuid.NewString()
	change := scheduling.HostChange{AccountID: f.session.Account.ID, ProviderUserID: "owner-one", Label: "Local teaching host", Enabled: true, Reason: "Local host fixture"}
	op, err := f.store.ChangeHost(f.ctx, f.session, opID, hostID, change)
	if err != nil || op.Status != "confirmed" || op.ResourceID == nil || *op.ResourceID != hostID {
		t.Fatalf("create host: %+v %v", op, err)
	}
	h, err := f.store.Host(f.ctx, f.session, hostID)
	if err != nil || h.Revision != 1 || h.Capacity != nil || h.StorageAvailable != nil || h.CloudRecording != nil || h.Status == "ready" {
		t.Fatalf("unknown readiness: %+v %v", h, err)
	}
	check, err := f.store.LoadHostCheck(f.ctx, opID)
	if err != nil || check.HostID != hostID || check.HostRevision != 1 || check.ProviderUserID != change.ProviderUserID || check.ProviderAccountID != f.store.options.ProviderAccountID || check.Authority.AccountID != f.session.Account.ID {
		t.Fatalf("frozen host check: %+v %v", check, err)
	}
	facts := scheduleFacts(t, f, change.ProviderUserID)
	if err := f.store.RecordHostFacts(f.ctx, opID, facts); err != nil {
		t.Fatal(err)
	}
	h, err = f.store.Host(f.ctx, f.session, hostID)
	if err != nil || h.StorageAvailable != nil || h.Status == "ready" {
		t.Fatalf("provider facts inferred storage: %+v %v", h, err)
	}
	readiness := scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, ObservedAt: scheduleNow(t, f), ApprovalReference: "synthetic-approval", Reason: "Local storage check"}
	if _, err := f.store.SetHostReadiness(f.ctx, f.session, uuid.NewString(), hostID, readiness); err != nil {
		t.Fatal(err)
	}
	h, err = f.store.Host(f.ctx, f.session, hostID)
	if err != nil || h.StorageAvailable == nil || *h.StorageAvailable || h.Status == "ready" || h.Capacity == nil || *h.Capacity != 80 {
		t.Fatalf("explicit storage false: %+v %v", h, err)
	}
	readiness.StorageAvailable = true
	readiness.ObservedAt = scheduleNow(t, f)
	if _, err := f.store.SetHostReadiness(f.ctx, f.session, uuid.NewString(), hostID, readiness); err != nil {
		t.Fatal(err)
	}
	h, err = f.store.Host(f.ctx, f.session, hostID)
	if err != nil || h.Status != "ready" || h.Capacity == nil || *h.Capacity != 80 {
		t.Fatalf("ready: %+v %v", h, err)
	}
	if err := f.store.RecordHostFacts(f.ctx, opID, facts); err != nil {
		t.Fatalf("exact observation replay: %v", err)
	}
	changed := facts
	changed.Email = "changed@example.test"
	if err := f.store.RecordHostFacts(f.ctx, opID, changed); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("first observation changed: %v", err)
	}
	page, err := f.store.Hosts(f.ctx, f.session, "", 100)
	if err != nil || page.Hosts == nil || len(page.Hosts) != 1 || page.Hosts[0].ID != hostID || page.NextCursor != nil {
		t.Fatalf("host page: %+v %v", page, err)
	}
}

func TestDisposableScheduleHostAuthorityAndBinding(t *testing.T) {
	f := newLiveTestFixture(t)
	change := scheduling.HostChange{AccountID: f.session.Account.ID, ProviderUserID: "owner-two", Label: "Local host", Enabled: true, Reason: "Local host fixture"}
	opID, hostID := uuid.NewString(), uuid.NewString()
	if _, err := f.store.ChangeHost(f.ctx, f.session, opID, hostID, change); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ChangeHost(f.ctx, f.session, uuid.NewString(), uuid.NewString(), change); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("duplicate binding: %v", err)
	}
	facts := scheduleFacts(t, f, change.ProviderUserID)
	facts.AccountID = "foreign-provider-account"
	if err := f.store.RecordHostFacts(f.ctx, opID, facts); !errors.Is(err, live.ErrValidation) {
		t.Fatalf("foreign provider facts: %v", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Host(f.ctx, f.session, hostID); err != nil {
		t.Fatalf("admin metadata: %v", err)
	}
	if _, err := f.store.LoadHostCheck(f.ctx, opID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("background actor role change: %v", err)
	}
	if _, err := f.store.ChangeHost(f.ctx, f.session, uuid.NewString(), uuid.NewString(), change); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("admin write: %v", err)
	}
}

func TestScheduleHostValidationWithoutDatabase(t *testing.T) {
	store := &LiveStore{}
	_, err := store.ChangeHost(context.Background(), identity.Session{}, "bad", "bad", scheduling.HostChange{})
	if !errors.Is(err, live.ErrValidation) {
		t.Fatalf("invalid IDs: %v", err)
	}
	_, err = store.SetHostReadiness(context.Background(), identity.Session{}, "bad", "bad", scheduling.HostReadiness{})
	if !errors.Is(err, live.ErrValidation) {
		t.Fatalf("invalid readiness: %v", err)
	}
}
