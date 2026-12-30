package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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
	failID    string
	hook      func(recovery.Evidence)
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

func (j *testEvidence) Record(ctx context.Context, e recovery.Evidence) error {
	j.mu.Lock()
	hook := j.hook
	j.mu.Unlock()
	if hook != nil {
		hook(e)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if e.Stage == j.failStage && (j.failID == "" || j.failID == e.OperationID) {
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
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		owner, err := pgx.Connect(cleanup, ownerURL)
		if err != nil {
			t.Error("connect identity fixture cleanup", err)
			return
		}
		defer func() {
			if err := owner.Close(cleanup); err != nil {
				t.Error("close identity fixture cleanup", err)
			}
		}()
		if _, err := owner.Exec(cleanup, "TRUNCATE app.accounts,app.identity_security,app.security_operations,app.login_transactions,app.retired_session_tokens CASCADE; UPDATE app.security_guard SET bootstrap_complete=false WHERE singleton; UPDATE app.recovery_barrier SET held=true,epoch=1 WHERE singleton"); err != nil {
			t.Error("isolate identity fixture", err)
		}
	})
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	bootstrap, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = bootstrap.Exec(ctx, "TRUNCATE app.accounts,app.identity_security,app.security_operations,app.login_transactions,app.retired_session_tokens CASCADE; UPDATE app.security_guard SET bootstrap_complete=false WHERE singleton; UPDATE app.recovery_barrier SET held=false,epoch=1 WHERE singleton"); err != nil {
		_ = bootstrap.Close(ctx)
		t.Fatal(err)
	}
	if err = bootstrap.Close(ctx); err != nil {
		t.Fatal(err)
	}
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
	login := identity.LoginSession{AccessIssuedAt: now, Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true, Name: "Student"}, SecurityRevision: snapshot.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("encrypted-test-only"), CSRFToken: "csrf", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(8 * time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}}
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
	t.Run("current epoch rejects altered operation payload", func(t *testing.T) {
		before, _, err := repo.AccountView(ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		journal.mu.Lock()
		intent, receipt := journal.records[profile.OperationID+"intent"], journal.records[profile.OperationID+"applied"]
		journal.mu.Unlock()
		altered := profile
		altered.Name = "Altered Payload"
		if _, err := repo.Change(ctx, session, altered); !errors.Is(err, db.ErrOperation) {
			t.Fatal("altered operation payload accepted", err)
		}
		if _, err := repo.Change(ctx, session, profile); err != nil {
			t.Fatal("original operation replay rejected", err)
		}
		after, _, err := repo.AccountView(ctx, session)
		if err != nil || after.Name != before.Name || after.Phone != before.Phone || after.Revision != before.Revision {
			t.Fatal("conflicting replay changed account", err)
		}
		journal.mu.Lock()
		unchanged := intent != "" && receipt != "" && journal.records[profile.OperationID+"intent"] == intent && journal.records[profile.OperationID+"applied"] == receipt
		journal.mu.Unlock()
		if !unchanged {
			t.Fatal("conflicting replay changed original evidence")
		}
	})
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
	createUser := func(t *testing.T) identity.Session {
		t.Helper()
		p := identity.Profile{Key: identity.Key{Issuer: key.Issuer, Subject: "auth0|" + uuid.NewString()}, Email: uuid.NewString() + "@example.test", EmailVerified: true}
		ss, e := repo.EnsureSecurity(ctx, p.Key, time.Now().UTC(), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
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
	second := createUser(t)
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
	t.Run("grant receipt retains committed reconstruction facts", func(t *testing.T) {
		target := second
		if remaining.ID == second.ID {
			target = session
		}
		a, _, e := repo.AccountView(ctx, target)
		if e != nil {
			t.Fatal(e)
		}
		opID := uuid.NewString()
		change := models.SecurityChange{OperationID: opID, TargetID: a.ID, Kind: "grant", Action: "announcement.publish", Scope: models.Scope{Kind: "platform"}, ExpectedRevision: a.Revision, Reason: "receipt reconstruction"}
		out, e := repo.Change(ctx, remaining, change)
		if e != nil {
			t.Fatal(e)
		}
		journal.mu.Lock()
		body := journal.records[opID+"applied"]
		journal.mu.Unlock()
		var receiptRevision uint64
		var raw struct {
			Result json.RawMessage `json:"result"`
		}
		if e := json.Unmarshal([]byte(body), &raw); e != nil {
			t.Fatal(e)
		}
		var fields map[string]json.RawMessage
		if e := json.Unmarshal(raw.Result, &fields); e != nil {
			t.Fatal(e)
		}
		var grant struct {
			ID        string     `json:"id"`
			GrantorID string     `json:"grantor_id"`
			GranteeID string     `json:"grantee_id"`
			Action    string     `json:"action"`
			ScopeKind string     `json:"scope_kind"`
			ScopeID   string     `json:"scope_id"`
			StartsAt  time.Time  `json:"starts_at"`
			ExpiresAt *time.Time `json:"expires_at"`
		}
		if e := json.Unmarshal(fields["grant"], &grant); e != nil {
			t.Fatal(e)
		}
		if e := json.Unmarshal(fields["revision"], &receiptRevision); e != nil {
			t.Fatal(e)
		}
		permissions, e := repo.Permissions(ctx, remaining, target.Account.ID)
		if e != nil || len(permissions.Grants) != 1 {
			t.Fatal("stored grant", e)
		}
		stored := permissions.Grants[0]
		if grant.ID != stored.ID || grant.ID != opID || grant.GrantorID != remaining.Account.ID || grant.GranteeID != target.Account.ID || grant.Action != stored.Action || grant.ScopeKind != stored.Scope.Kind || grant.ScopeID != stored.Scope.ID || !grant.StartsAt.Equal(stored.StartsAt) || grant.ExpiresAt != nil || receiptRevision != out.Revision {
			t.Fatal("grant receipt cannot reconstruct exact stored grant")
		}
	})
	t.Run("rejected outcome stays canonical after authority changes", func(t *testing.T) {
		target := second
		if remaining.ID == second.ID {
			target = session
		}
		a, _, e := repo.AccountView(ctx, remaining)
		if e != nil {
			t.Fatal(e)
		}
		other, _, e := repo.AccountView(ctx, target)
		if e != nil {
			t.Fatal(e)
		}
		change := models.SecurityChange{OperationID: uuid.NewString(), TargetID: a.ID, Kind: "role", Role: "admin", ExpectedRevision: a.Revision, Reason: "stable rejected operation"}
		arrived, resume := make(chan struct{}), make(chan struct{})
		var blocked bool
		journal.mu.Lock()
		journal.hook = func(e recovery.Evidence) {
			if e.OperationID == change.OperationID && e.Stage == "applied" {
				journal.mu.Lock()
				first := !blocked
				blocked = true
				journal.mu.Unlock()
				if first {
					close(arrived)
					<-resume
				}
			}
		}
		journal.mu.Unlock()
		result := make(chan error, 1)
		go func() { _, e := repo.Change(ctx, remaining, change); result <- e }()
		select {
		case <-arrived:
		case <-ctx.Done():
			t.Fatal("rejection did not reach receipt")
		}
		if _, e := repo.Change(ctx, remaining, models.SecurityChange{OperationID: uuid.NewString(), TargetID: other.ID, Kind: "role", Role: "super_admin", ExpectedRevision: other.Revision, Reason: "new admin after rejection"}); e != nil {
			t.Fatal(e)
		}
		if _, e := repo.Change(ctx, remaining, change); !errors.Is(e, db.ErrLastAdmin) {
			t.Fatal("same operation changed rejected outcome", e)
		}
		close(resume)
		if e := <-result; !errors.Is(e, db.ErrLastAdmin) {
			t.Fatal("original rejection changed", e)
		}
		journal.mu.Lock()
		journal.hook = nil
		journal.mu.Unlock()
		current, _, e := repo.AccountView(ctx, remaining)
		if e != nil || current.Role != "super_admin" || current.Revision != a.Revision {
			t.Fatal("rejected mutation became active", e)
		}
	})
	victim := createUser(t)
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
	updated, err := repo.FinishRotation(ctx, rotation, identity.SessionTokens{AccessIssuedAt: time.Now().UTC(), AccessHash: sha256.Sum256([]byte(uuid.NewString())), AccessExpiresAt: now.Add(15 * time.Minute), RefreshCiphertext: []byte("next-encrypted"), CSRFToken: "new-csrf", Now: now})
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
	t.Run("authorization freshness after anchor wait", func(t *testing.T) {
		guard, e := owner.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer guard.Rollback(ctx)
		if _, e = guard.Exec(ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE", second.Account.ID); e != nil {
			t.Fatal(e)
		}
		result := make(chan error, 1)
		go func() { _, _, e := repo.AccountView(ctx, second); result <- e }()
		if _, e = guard.Exec(ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", second.Key.Issuer, second.Key.Subject, time.Now().Add(-6*time.Minute)); e != nil {
			t.Fatal(e)
		}
		if e = guard.Commit(ctx); e != nil {
			t.Fatal(e)
		}
		if e = <-result; !errors.Is(e, identity.ErrSecurityUnavailable) {
			t.Fatal("stale snapshot authorized after lock wait", e)
		}
		if _, e = owner.Exec(ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", second.Key.Issuer, second.Key.Subject, now); e != nil {
			t.Fatal(e)
		}
	})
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
	for _, stage := range []string{"intent", "applied"} {
		t.Run("epoch change while "+stage+" receipt waits", func(t *testing.T) {
			v := createUser(t)
			a, _, e := repo.AccountView(ctx, v)
			if e != nil {
				t.Fatal(e)
			}
			conn, e := pgx.Connect(ctx, ownerURL)
			if e != nil {
				t.Fatal(e)
			}
			defer conn.Close(ctx)
			var epoch int64
			if e := conn.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&epoch); e != nil {
				t.Fatal(e)
			}
			arrived, resume := make(chan struct{}), make(chan struct{})
			change := models.SecurityChange{OperationID: uuid.NewString(), TargetID: a.ID, Kind: "profile", ExpectedRevision: a.Revision, Name: "Epoch Candidate", Phone: "+919876543212"}
			altered := change
			altered.Name = "Altered Epoch Candidate"
			journal.mu.Lock()
			journal.hook = func(e recovery.Evidence) {
				if e.OperationID == change.OperationID && e.Stage == stage {
					close(arrived)
					<-resume
				}
			}
			journal.mu.Unlock()
			result := make(chan error, 1)
			go func() { _, e := repo.Change(ctx, v, change); result <- e }()
			select {
			case <-arrived:
			case <-ctx.Done():
				t.Fatal("receipt did not reach barrier")
			}
			var original string
			if e := conn.QueryRow(ctx, "SELECT row_to_json(o)::text FROM app.security_operations o WHERE id=$1", change.OperationID).Scan(&original); e != nil {
				t.Fatal(e)
			}
			if _, e := conn.Exec(ctx, "UPDATE app.recovery_barrier SET epoch=epoch+1 WHERE singleton"); e != nil {
				t.Fatal(e)
			}
			close(resume)
			defer func() {
				journal.mu.Lock()
				journal.hook = nil
				journal.mu.Unlock()
				if _, e := conn.Exec(ctx, "UPDATE app.recovery_barrier SET epoch=$1 WHERE singleton", epoch); e != nil {
					t.Error(e)
					return
				}
				if stage == "applied" {
					if e := repo.ReconcileApplied(ctx); e != nil {
						t.Error("fixture receipt recovery", e)
						return
					}
				}
				if _, e := repo.Change(ctx, v, altered); !errors.Is(e, db.ErrOperation) {
					t.Error("restored epoch accepted altered payload", e)
				}
				if _, e := repo.Change(ctx, v, change); e != nil {
					t.Error("fixture recovery failed", e)
				}
			}()
			if e := <-result; !errors.Is(e, identity.ErrRecoveryUnavailable) {
				t.Fatal("changed epoch acknowledged", e)
			}
			journal.mu.Lock()
			journal.hook = nil
			journal.mu.Unlock()
			if _, e := repo.Change(ctx, v, change); !errors.Is(e, identity.ErrRecoveryUnavailable) {
				t.Fatal("retry relabelled old intent", e)
			}
			if _, e := repo.Change(ctx, v, altered); !errors.Is(e, identity.ErrRecoveryUnavailable) {
				t.Fatal("altered retry escaped old epoch", e)
			}
			var retained string
			if e := conn.QueryRow(ctx, "SELECT row_to_json(o)::text FROM app.security_operations o WHERE id=$1", change.OperationID).Scan(&retained); e != nil || retained != original {
				t.Fatal("old epoch changed original operation", e)
			}
			var pending bool
			if e := conn.QueryRow(ctx, "SELECT security_pending IS NOT NULL FROM app.accounts WHERE id=$1", a.ID).Scan(&pending); e != nil {
				t.Fatal(e)
			}
			if pending != (stage == "applied") {
				t.Fatal("epoch barrier lost pending state")
			}
		})
	}
	t.Run("idle expiry during authorization lock wait", func(t *testing.T) {
		v := createUser(t)
		conn, e := pgx.Connect(ctx, ownerURL)
		if e != nil {
			t.Fatal(e)
		}
		defer conn.Close(ctx)
		tx, e := conn.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		if _, e := tx.Exec(ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE", v.Account.ID); e != nil {
			t.Fatal(e)
		}
		deadline := time.Now().UTC().Add(60 * time.Millisecond).Truncate(time.Microsecond)
		if _, e := tx.Exec(ctx, "UPDATE app.identity_sessions SET idle_expires_at=$2 WHERE id=$1", v.ID, deadline); e != nil {
			t.Fatal(e)
		}
		result := make(chan error, 1)
		go func() { _, e := repo.TouchSession(ctx, v.ID, v.Generation, time.Now()); result <- e }()
		<-time.After(100 * time.Millisecond)
		if e := tx.Commit(ctx); e != nil {
			t.Fatal(e)
		}
		if e := <-result; !errors.Is(e, identity.ErrSessionStale) {
			t.Fatal("expired idle extended", e)
		}
		var stored time.Time
		if e := conn.QueryRow(ctx, "SELECT idle_expires_at FROM app.identity_sessions WHERE id=$1", v.ID).Scan(&stored); e != nil || !stored.Equal(deadline) {
			t.Fatal("idle deadline changed", e)
		}
	})
	for _, failure := range []string{"intent unavailable", "cancel after prepare"} {
		t.Run(failure+" settles without replay", func(t *testing.T) {
			fresh := login
			fresh.Profile.Key.Subject = "auth0|" + uuid.NewString()
			fresh.Profile.Email = uuid.NewString() + "@example.test"
			fresh.Session.Key = fresh.Profile.Key
			fresh.Session.ID = uuid.NewString()
			fresh.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
			ss, e := repo.EnsureSecurity(ctx, fresh.Profile.Key, time.Now(), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
				return identity.SecurityState{Exists: true}, nil
			})
			if e != nil {
				t.Fatal(e)
			}
			fresh.SecurityRevision = ss.Revision
			request, cancel := context.WithCancel(ctx)
			journal.mu.Lock()
			if failure == "intent unavailable" {
				journal.failStage = "intent"
			} else {
				journal.hook = func(e recovery.Evidence) {
					if e.OperationID == fresh.Session.ID && e.Stage == "intent" {
						cancel()
					}
				}
			}
			journal.mu.Unlock()
			_, e = repo.CreateSession(request, fresh)
			cancel()
			if !errors.Is(e, identity.ErrRecoveryUnavailable) {
				t.Fatal("failed intent activated", e)
			}
			journal.mu.Lock()
			journal.failStage = ""
			journal.hook = nil
			journal.mu.Unlock()
			conn, e := pgx.Connect(ctx, ownerURL)
			if e != nil {
				t.Fatal(e)
			}
			defer conn.Close(ctx)
			if _, e := conn.Exec(ctx, "UPDATE app.security_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", fresh.Session.ID); e != nil {
				t.Fatal(e)
			}
			if e := repo.ReconcileApplied(ctx); e != nil {
				t.Fatal("abandoned intent not settled", e)
			}
			if e := repo.CheckHistory(ctx); e != nil {
				t.Fatal("settled history still held", e)
			}
			var count int
			if e := conn.QueryRow(ctx, "SELECT count(*) FROM app.identity_sessions WHERE id=$1", fresh.Session.ID).Scan(&count); e != nil || count != 0 {
				t.Fatal("aborted login was replayed", e)
			}
			if _, e := repo.CreateSession(ctx, fresh); !errors.Is(e, db.ErrOperation) {
				t.Fatal("aborted operation became reusable", e)
			}
			fresh.Session.ID = uuid.NewString()
			fresh.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
			if _, e := repo.CreateSession(ctx, fresh); e != nil {
				t.Fatal("fresh login after settlement", e)
			}
		})
	}
	t.Run("unknown target does not leave a recovery operation", func(t *testing.T) {
		actor := remaining
		if actor.ID == session.ID {
			actor = updated
		}
		// The first account was deliberately revoked by the password-reset test.
		if actor.Account.ID == session.Account.ID {
			actor = second
		}
		change := models.SecurityChange{OperationID: uuid.NewString(), TargetID: uuid.NewString(), Kind: "status", Blocked: true, ExpectedRevision: 1, Reason: "unknown target"}
		if _, e := repo.Change(ctx, actor, change); !errors.Is(e, db.ErrNotFound) {
			t.Fatal("unknown target not terminal", e)
		}
		conn, e := pgx.Connect(ctx, ownerURL)
		if e != nil {
			t.Fatal(e)
		}
		defer conn.Close(ctx)
		var count int
		if e := conn.QueryRow(ctx, "SELECT count(*) FROM app.security_operations WHERE id=$1", change.OperationID).Scan(&count); e != nil || count != 0 {
			t.Fatal("unknown target left prepared residue", e)
		}
		if e := repo.CheckHistory(ctx); e != nil {
			t.Fatal("unknown target blocked history", e)
		}
		target := createUser(t)
		change.OperationID = uuid.NewString()
		change.TargetID = target.Account.ID
		change.ExpectedRevision = 2
		journal.mu.Lock()
		journal.hook = func(e recovery.Evidence) {
			if e.OperationID == change.OperationID && e.Stage == "intent" {
				if _, err := conn.Exec(ctx, "DELETE FROM app.authorization_anchors WHERE account_id=$1", target.Account.ID); err != nil {
					t.Error(err)
				}
			}
		}
		journal.mu.Unlock()
		_, e = repo.Change(ctx, actor, change)
		journal.mu.Lock()
		journal.hook = nil
		journal.mu.Unlock()
		if !errors.Is(e, db.ErrNotFound) {
			t.Fatal("locked missing target not canonical", e)
		}
		if e := repo.CheckHistory(ctx); e != nil {
			t.Fatal("missing target race left history held", e)
		}
	})
}
