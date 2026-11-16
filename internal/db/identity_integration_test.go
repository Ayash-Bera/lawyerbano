package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type testEvidence struct {
	mu        sync.Mutex
	records   map[string]string
	failStage string
}

func (j *testEvidence) Verify(_ context.Context, _ int64, records []recovery.Evidence) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(records) != len(j.records) {
		return recovery.ErrHeld
	}
	for _, r := range records {
		if j.records[r.OperationID+r.Stage] != string(r.Body) {
			return recovery.ErrHeld
		}
	}
	return nil
}

func (j *testEvidence) Record(_ context.Context, e recovery.Evidence) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if e.Stage == j.failStage {
		return recovery.ErrUnavailable
	}
	key := e.OperationID + e.Stage
	b := string(e.Body)
	if old, ok := j.records[key]; ok && old != b {
		return recovery.ErrConflict
	}
	j.records[key] = b
	return nil
}

func TestDisposableIdentity(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	journal := &testEvidence{records: map[string]string{}}
	repo := db.NewIdentityStore(pool, journal)
	now := time.Now().UTC()
	key := identity.Key{Issuer: "https://test.auth0.com/", Subject: "auth0|" + uuid.NewString()}
	state, browser := sha256.Sum256([]byte(uuid.NewString())), sha256.Sum256([]byte(uuid.NewString()))
	tr := identity.Transaction{StateHash: state, BrowserHash: browser, Nonce: "nonce", Verifier: "verifier", ReturnPath: "/account", ExpiresAt: now.Add(time.Minute)}
	if err := repo.PutTransaction(ctx, tr); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TakeTransaction(ctx, state, identity.Digest{}, now); !errors.Is(err, identity.ErrTransaction) {
		t.Fatal("wrong browser accepted", err)
	}
	if _, err := repo.TakeTransaction(ctx, state, browser, now); !errors.Is(err, identity.ErrTransaction) {
		t.Fatal("failed transaction was reusable", err)
	}
	snapshot, err := repo.EnsureSecurity(ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	login := identity.LoginSession{Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true, Name: "Student"}, SecurityRevision: snapshot.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("encrypted-test-only"), CSRFToken: "csrf", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(8 * time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}}
	session, err := repo.CreateSession(ctx, login)
	if err != nil {
		t.Fatal(err)
	}
	if session.Account.ID == "" || session.Account.ProfileComplete {
		t.Fatal("unexpected profile")
	}
	profile := models.SecurityChange{OperationID: uuid.NewString(), TargetID: session.Account.ID, Kind: "profile", ExpectedRevision: 1, Name: "Local Student", Phone: "+919876543210"}
	if _, err := repo.Change(ctx, session, profile); err != nil {
		t.Fatal("complete profile", err)
	}
	if _, err := repo.Bootstrap(ctx, session.Account.ID, uuid.NewString()); err != nil {
		t.Fatal("bootstrap", err)
	}
	if _, err := repo.Bootstrap(ctx, session.Account.ID, uuid.NewString()); !errors.Is(err, db.ErrOperation) {
		t.Fatal("bootstrap repeated", err)
	}
	account, _, err := repo.AccountView(ctx, session)
	if err != nil || account.Role != "super_admin" {
		t.Fatal("bootstrap account", err)
	}
	if _, err := repo.Change(ctx, session, models.SecurityChange{OperationID: uuid.NewString(), TargetID: account.ID, Kind: "role", Role: "student", ExpectedRevision: account.Revision, Reason: "concurrency test"}); !errors.Is(err, db.ErrLastAdmin) {
		t.Fatal("last super admin removed", err)
	}
	createUser := func() identity.Session {
		t.Helper()
		p := identity.Profile{Key: identity.Key{Issuer: key.Issuer, Subject: "auth0|" + uuid.NewString()}, Email: uuid.NewString() + "@example.test", EmailVerified: true}
		ss, e := repo.EnsureSecurity(ctx, p.Key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			return identity.SecurityState{Exists: true}, nil
		})
		if e != nil {
			t.Fatal(e)
		}
		input := login
		input.Profile = p
		input.SecurityRevision = ss.Revision
		input.Session.ID = uuid.NewString()
		input.Session.Key = p.Key
		input.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
		v, e := repo.CreateSession(ctx, input)
		if e != nil {
			t.Fatal(e)
		}
		_, e = repo.Change(ctx, v, models.SecurityChange{OperationID: uuid.NewString(), TargetID: v.Account.ID, Kind: "profile", ExpectedRevision: 1, Name: "Second Local", Phone: "+919876543211"})
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	second := createUser()
	other, _, err := repo.AccountView(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Change(ctx, session, models.SecurityChange{OperationID: uuid.NewString(), TargetID: other.ID, Kind: "role", Role: "super_admin", ExpectedRevision: other.Revision, Reason: "concurrency test"}); err != nil {
		t.Fatal(err)
	}
	var adminWG sync.WaitGroup
	demotions := make(chan error, 2)
	for _, v := range []identity.Session{session, second} {
		a, _, e := repo.AccountView(ctx, v)
		if e != nil {
			t.Fatal(e)
		}
		adminWG.Add(1)
		go func(v identity.Session, a models.Account) {
			defer adminWG.Done()
			_, e := repo.Change(ctx, v, models.SecurityChange{OperationID: uuid.NewString(), TargetID: a.ID, Kind: "role", Role: "admin", ExpectedRevision: a.Revision, Reason: "concurrent self demotion"})
			demotions <- e
		}(v, a)
	}
	adminWG.Wait()
	close(demotions)
	succeeded, protected := 0, 0
	for e := range demotions {
		if e == nil {
			succeeded++
		} else if errors.Is(e, db.ErrLastAdmin) {
			protected++
		} else {
			t.Fatal(e)
		}
	}
	if succeeded != 1 || protected != 1 {
		t.Fatal("last-admin guard did not serialize separate accounts")
	}
	remaining := session
	one, _, e := repo.AccountView(ctx, session)
	if e != nil {
		t.Fatal(e)
	}
	if one.Role != "super_admin" {
		remaining = second
	}
	victim := createUser()
	victimAccount, _, e := repo.AccountView(ctx, victim)
	if e != nil {
		t.Fatal(e)
	}
	started, release := make(chan struct{}), make(chan struct{})
	lookup := make(chan error, 1)
	go func() {
		_, e := repo.EnsureSecurity(ctx, victim.Key, now.Add(6*time.Minute), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			close(started)
			<-release
			return identity.SecurityState{Exists: true}, nil
		})
		lookup <- e
	}()
	<-started
	if _, e := repo.Change(ctx, remaining, models.SecurityChange{OperationID: uuid.NewString(), TargetID: victimAccount.ID, Kind: "status", Blocked: true, ExpectedRevision: victimAccount.Revision, Reason: "block during provider lookup"}); e != nil {
		t.Fatal(e)
	}
	close(release)
	if e := <-lookup; !errors.Is(e, identity.ErrSessionStale) {
		t.Fatal("old provider response overwrote block", e)
	}
	if _, e := repo.SessionByToken(ctx, victim.AccessHash); e == nil {
		t.Fatal("blocked session survived")
	}
	conflict := login
	conflict.Profile.Key.Subject = "google-oauth2|" + uuid.NewString()
	conflict.Session.Key = conflict.Profile.Key
	conflict.Session.ID = uuid.NewString()
	conflict.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	cs, err := repo.EnsureSecurity(ctx, conflict.Profile.Key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	conflict.SecurityRevision = cs.Revision
	if _, err := repo.CreateSession(ctx, conflict); !errors.Is(err, identity.ErrEmailConflict) {
		t.Fatal("same email silently linked", err)
	}
	var wg sync.WaitGroup
	rotations := make(chan identity.Rotation, 2)
	failures := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := repo.BeginRotation(ctx, session.ID, session.Generation, session.AccessHash, now)
			if e != nil {
				failures <- e
			} else {
				rotations <- r
			}
		}()
	}
	wg.Wait()
	close(rotations)
	close(failures)
	if len(rotations) != 1 || len(failures) != 1 {
		t.Fatal("rotation claims were not serialized")
	}
	rotation := <-rotations
	if _, err := repo.SessionByToken(ctx, session.AccessHash); !errors.Is(err, identity.ErrSessionStale) {
		t.Fatal("rotating session remains usable", err)
	}
	updated, err := repo.FinishRotation(ctx, rotation, identity.SessionTokens{AccessHash: sha256.Sum256([]byte(uuid.NewString())), AccessExpiresAt: now.Add(15 * time.Minute), RefreshCiphertext: []byte("next-encrypted"), CSRFToken: "new-csrf", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Generation != 2 {
		t.Fatal("generation did not advance")
	}
	if err := repo.CheckHistory(ctx); err != nil {
		t.Fatal("confirmed retained history rejected", err)
	}
	owner, e := pgx.Connect(ctx, ownerURL)
	if e != nil {
		t.Fatal(e)
	}
	var removed []byte
	if e := owner.QueryRow(ctx, "DELETE FROM app.security_operations WHERE id=$1 RETURNING row_to_json(security_operations)", login.Session.ID).Scan(&removed); e != nil {
		t.Fatal(e)
	}
	if e := repo.CheckHistory(ctx); !errors.Is(e, identity.ErrRecoveryUnavailable) {
		t.Fatal("local rollback was not held", e)
	}
	if _, e := owner.Exec(ctx, "INSERT INTO app.security_operations SELECT * FROM json_populate_record(NULL::app.security_operations,$1::json)", removed); e != nil {
		t.Fatal(e)
	}
	if e := owner.Close(ctx); e != nil {
		t.Fatal(e)
	}
	journal.mu.Lock()
	journal.records[uuid.NewString()+"applied"] = `{"epoch":1}`
	journal.mu.Unlock()
	if err := repo.CheckHistory(ctx); !errors.Is(err, identity.ErrRecoveryUnavailable) {
		t.Fatal("retained receipt missing from restored local history accepted", err)
	}
	journal.mu.Lock()
	for key := range journal.records {
		if strings.HasSuffix(key, "applied") && journal.records[key] == `{"epoch":1}` {
			delete(journal.records, key)
		}
	}
	journal.mu.Unlock()
	if _, err := repo.SessionByToken(ctx, session.AccessHash); !errors.Is(err, identity.ErrSessionStale) {
		t.Fatal("old binding survived", err)
	}
	if _, err := repo.SessionByToken(ctx, updated.AccessHash); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.EnsureSecurity(ctx, key, now.Add(6*time.Minute), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true, PasswordReset: "new-reset"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SessionByToken(ctx, updated.AccessHash); err == nil {
		t.Fatal("password reset did not revoke")
	}
	t.Run("receipt failure prevents account activation", func(t *testing.T) {
		fresh := login
		fresh.Profile.Key.Subject = "auth0|" + uuid.NewString()
		fresh.Profile.Email = uuid.NewString() + "@example.test"
		fresh.Session.Key = fresh.Profile.Key
		fresh.Session.ID = uuid.NewString()
		fresh.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
		ss, e := repo.EnsureSecurity(ctx, fresh.Profile.Key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			return identity.SecurityState{Exists: true}, nil
		})
		if e != nil {
			t.Fatal(e)
		}
		fresh.SecurityRevision = ss.Revision
		journal.failStage = "applied"
		defer func() { journal.failStage = "" }()
		if _, e := repo.CreateSession(ctx, fresh); !errors.Is(e, identity.ErrRecoveryUnavailable) {
			t.Fatal("missing applied receipt accepted", e)
		}
		if _, e := repo.SessionByToken(ctx, fresh.Session.AccessHash); e == nil {
			t.Fatal("unconfirmed session usable")
		}
		journal.failStage = ""
		if e := repo.ReconcileApplied(ctx); e != nil {
			t.Fatal("receipt recovery", e)
		}
		if e := repo.CheckHistory(ctx); e != nil {
			t.Fatal("recovered history", e)
		}
		if _, e := repo.SessionByToken(ctx, fresh.Session.AccessHash); e != nil {
			t.Fatal("confirmed session not released", e)
		}
	})
}
