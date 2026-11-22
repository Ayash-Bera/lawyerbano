package db

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/passwordchange"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func passwordDelivery(t *testing.T, sink passwordchange.Sink, key identity.Key, reset, delivered time.Time) int {
	t.Helper()
	secret := bytes.Repeat([]byte{7}, 32)
	h, err := passwordchange.NewReceiver(passwordchange.ReceiverOptions{Tenant: "local", Issuer: key.Issuer, ConnectionID: "database", Deployment: "local-drill", Keys: map[string][]byte{"test": secret}, Sink: sink})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"version": passwordchange.Version, "kind": passwordchange.Kind, "tenant": "local", "issuer": key.Issuer, "connection_id": "database", "strategy": "auth0", "subject": key.Subject, "reset_at": reset.UTC().Format("2006-01-02T15:04:05.000Z"), "deployment": "local-drill"})
	ts := strconv.FormatInt(delivered.Unix(), 10)
	digest := sha256.Sum256(body)
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "lawyerbano.password-changed.hmac.v1\nPOST\n%s\n%s\n%s\n%x\n", passwordchange.Path, passwordchange.Version, ts, digest)
	req := httptest.NewRequest(http.MethodPost, passwordchange.Path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-LB-Password-Key-ID", "test")
	req.Header.Set("X-LB-Password-Timestamp", ts)
	req.Header.Set("X-LB-Password-Signature", hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

func TestPasswordChangeAdapterSQL(t *testing.T) {
	if os.Getenv("TEST_PASSWORD_ADAPTER") != "1" {
		t.Skip("explicit disposable adapter lane required")
	}
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("confined target required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	pool, err := Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	fixture := func(t *testing.T) (*IdentityStore, identity.LoginSession, *reviewTestJournal) {
		exec(t, "TRUNCATE app.accounts,app.identity_security,app.security_operations CASCADE; UPDATE app.recovery_barrier SET held=false,epoch=1")
		j := &reviewTestJournal{records: map[string]recovery.Evidence{}}
		s := NewIdentityStore(pool, j)
		now := time.Now().UTC()
		key := identity.Key{Issuer: "https://password.example/", Subject: "auth0|" + uuid.NewString()}
		security, err := s.EnsureSecurity(ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			return identity.SecurityState{Exists: true, PasswordReset: now.Add(-time.Hour).Format(time.RFC3339Nano)}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		login := identity.LoginSession{Profile: identity.Profile{Key: key, Name: "Local", Email: uuid.NewString() + "@example.test", EmailVerified: true}, SecurityRevision: security.Revision, AccessIssuedAt: now.Add(-time.Minute), Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("local"), CSRFToken: "local", AccessExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Hour), PasswordResetBaseline: security.PasswordReset}}
		login.Session, err = s.CreateSession(ctx, login)
		if err != nil {
			t.Fatal(err)
		}
		return s, login, j
	}
	t.Run("monotonic original floor and revoked sessions", func(t *testing.T) {
		s, login, j := fixture(t)
		reset := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Millisecond)
		if code := passwordDelivery(t, s, login.Session.Key, reset, time.Now()); code != 204 {
			t.Fatal("event", code)
		}
		if err := s.CheckHistory(ctx); err != nil {
			t.Fatal(err)
		}
		var floor time.Time
		var revision int
		var original string
		var checked *time.Time
		var revoked bool
		if err := owner.QueryRow(ctx, "SELECT password_reset_floor_at,password_reset_floor_revision,password_reset_floor_operation_id,checked_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", login.Session.Key.Issuer, login.Session.Key.Subject).Scan(&floor, &revision, &original, &checked); err != nil || !floor.Equal(reset) || revision != 1 || checked != nil {
			t.Fatal("floor", err)
		}
		if err := owner.QueryRow(ctx, "SELECT revoked FROM app.identity_sessions WHERE id=$1", login.Session.ID).Scan(&revoked); err != nil || !revoked {
			t.Fatal("session survived", err)
		}
		count := len(j.records)
		if code := passwordDelivery(t, s, login.Session.Key, reset, time.Now()); code != 204 || len(j.records) != count {
			t.Fatal("original replay charged", code)
		}
		if code := passwordDelivery(t, s, login.Session.Key, reset.Add(-time.Second), time.Now()); code != 204 {
			t.Fatal("late", code)
		}
		var later string
		var laterRevision int
		if err := owner.QueryRow(ctx, "SELECT password_reset_floor_operation_id,password_reset_floor_revision FROM app.identity_security WHERE issuer=$1 AND subject=$2", login.Session.Key.Issuer, login.Session.Key.Subject).Scan(&later, &laterRevision); err != nil || later != original || laterRevision != revision {
			t.Fatal("late event replaced lineage", err)
		}
		delete(j.records, original+"applied")
		if code := passwordDelivery(t, s, login.Session.Key, reset, time.Now()); code == 204 {
			t.Fatal("unverified confirmed replay")
		}
	})
	t.Run("lookup started before event cannot overwrite", func(t *testing.T) {
		s, login, _ := fixture(t)
		reset := time.Now().UTC().Add(-time.Second).Truncate(time.Millisecond)
		exec(t, "UPDATE app.identity_security SET checked_at=NULL WHERE issuer=$1 AND subject=$2", login.Session.Key.Issuer, login.Session.Key.Subject)
		_, err := s.EnsureSecurity(ctx, login.Session.Key, time.Now(), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			if code := passwordDelivery(t, s, login.Session.Key, reset, time.Now()); code != 204 {
				t.Fatal(code)
			}
			return identity.SecurityState{Exists: true, PasswordReset: reset.Add(-time.Hour).Format(time.RFC3339Nano)}, nil
		})
		if err == nil {
			t.Fatal("old lookup committed")
		}
		var checked *time.Time
		if err := owner.QueryRow(ctx, "SELECT checked_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", login.Session.Key.Issuer, login.Session.Key.Subject).Scan(&checked); err != nil || checked != nil {
			t.Fatal("old lookup restored freshness", err)
		}
	})
	t.Run("original transaction survives and rejects stale session", func(t *testing.T) {
		s, login, _ := fixture(t)
		binding := identity.ReauthenticationBinding{SessionID: login.Session.ID, Generation: login.Session.Generation, Key: login.Session.Key}
		transaction := identity.Transaction{StateHash: sha256.Sum256([]byte(uuid.NewString())), BrowserHash: sha256.Sum256([]byte(uuid.NewString())), Nonce: "local", Verifier: "local", ReturnPath: "/account/security", ExpiresAt: time.Now().Add(time.Minute), Reauthentication: &binding}
		if err := s.PutTransaction(ctx, transaction); err != nil {
			t.Fatal(err)
		}
		got, err := s.TakeTransaction(ctx, transaction.StateHash, transaction.BrowserHash, time.Now())
		if err != nil || got.Reauthentication == nil || *got.Reauthentication != binding {
			t.Fatal("original durable binding", err)
		}
		if _, err := s.TakeTransaction(ctx, transaction.StateHash, transaction.BrowserHash, time.Now()); err == nil {
			t.Fatal("transaction reused")
		}
		login.Reauthentication = got.Reauthentication
		login.Session.ID = uuid.NewString()
		login.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
		exec(t, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", binding.SessionID)
		if _, err := s.CreateSession(ctx, login); err == nil {
			t.Fatal("revoked original reauthentication accepted")
		}
		var count int
		if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.identity_sessions WHERE id=$1", login.Session.ID).Scan(&count); err != nil || count != 0 {
			t.Fatal("created replacement session", err)
		}
	})
	t.Run("unknown subject and held admission", func(t *testing.T) {
		s, login, _ := fixture(t)
		unknown := login.Session.Key
		unknown.Subject = "auth0|unknown"
		if code := passwordDelivery(t, s, unknown, time.Now().Add(-time.Second), time.Now()); code != 204 {
			t.Fatal(code)
		}
		var count int
		if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.identity_security WHERE issuer=$1 AND subject=$2", unknown.Issuer, unknown.Subject).Scan(&count); err != nil || count != 0 {
			t.Fatal("unknown event created identity", err)
		}
		exec(t, "UPDATE app.recovery_barrier SET held=true")
		if code := passwordDelivery(t, s, login.Session.Key, time.Now().Add(-time.Second), time.Now()); code == 204 {
			t.Fatal("hold bypassed")
		}
	})
	for _, proof := range []bool{false, true} {
		for _, size := range []int{0, 128 << 10, (128 << 10) + 1} {
			t.Run(fmt.Sprintf("prepared result nullness proof=%t bytes=%d", proof, size), func(t *testing.T) {
				s, login, j := fixture(t)
				id := uuid.NewString()
				corrupt := bytes.Repeat([]byte{'x'}, size)
				applies, writes := 0, 0
				var authorize func(context.Context, pgx.Tx) error
				if proof {
					authorize = func(ctx context.Context, tx pgx.Tx) error {
						_, err := s.currentActor(ctx, tx, login.Session, false)
						return err
					}
				}
				invoke := func() error {
					_, err := s.criticalWithAuthority(ctx, id, "profile", login.Session.Account.ID, "", struct{}{}, func(context.Context, pgx.Tx) (operationResult, error) {
						applies++
						return operationResult{AccountID: login.Session.Account.ID}, nil
					}, authorize)
					return err
				}
				j.write = func(e recovery.Evidence) {
					if e.OperationID == id && e.Stage == "intent" {
						writes++
						if _, err := pool.Exec(ctx, "UPDATE app.security_operations SET result_body=$2 WHERE id=$1", id, corrupt); err != nil {
							t.Fatal(err)
						}
					}
				}
				if err := invoke(); !errors.Is(err, identity.ErrRecoveryUnavailable) {
					t.Errorf("prepared corruption did not hold: %v", err)
				}
				var state string
				var result []byte
				var confirmed *time.Time
				if err := owner.QueryRow(ctx, "SELECT state,result_body,confirmed_at FROM app.security_operations WHERE id=$1", id).Scan(&state, &result, &confirmed); err != nil {
					t.Fatal(err)
				}
				if writes != 1 || applies != 0 || state != "prepared" || confirmed != nil || result == nil || !bytes.Equal(result, corrupt) {
					t.Errorf("corruption overwritten: writes=%d applies=%d state=%s bytes=%d confirmed=%t", writes, applies, state, len(result), confirmed != nil)
				}
				if _, err := scanSecurityOriginal(owner.QueryRow(ctx, "SELECT "+boundedSecurityColumns+" FROM app.security_operations WHERE id=$1", id)); !errors.Is(err, identity.ErrRecoveryUnavailable) {
					t.Errorf("direct scan accepted prepared corruption: %v", err)
				}
				if _, err := withTx(ctx, pool, func(ctx context.Context, tx pgx.Tx) (securityHistory, error) {
					return securityHistoryForOperationAt(ctx, tx, id)
				}); !errors.Is(err, identity.ErrRecoveryUnavailable) {
					t.Errorf("history scan accepted prepared corruption: %v", err)
				}
				if t.Failed() {
					return
				}
				j.write = nil
				exec(t, "UPDATE app.security_operations SET result_body=NULL WHERE id=$1", id)
				if err := invoke(); err != nil || applies != 1 {
					t.Fatal("genuine NULL original resume", applies, err)
				}
				count := len(j.records)
				if err := invoke(); err != nil || applies != 1 || len(j.records) != count {
					t.Fatal("original replay charged or reapplied", applies, err)
				}
			})
		}
	}
	for _, stage := range []string{"intent", "applied"} {
		for _, scope := range []string{"own", "prior"} {
			for _, field := range []string{"actor_id", "request_hash", "result_body"} {
				if scope == "own" && stage == "intent" && field == "result_body" {
					continue
				}
				t.Run("original security metadata "+stage+" "+scope+" "+field, func(t *testing.T) {
					s, login, j := fixture(t)
					id, victim := uuid.NewString(), ""
					applies := 0
					authorize := func(ctx context.Context, tx pgx.Tx) error {
						_, err := s.currentActor(ctx, tx, login.Session, false)
						return err
					}
					invoke := func(key string) error {
						_, err := s.criticalWithAuthority(ctx, key, "profile", login.Session.Account.ID, "", struct{}{}, func(context.Context, pgx.Tx) (operationResult, error) {
							if key == id {
								applies++
							}
							return operationResult{AccountID: login.Session.Account.ID}, nil
						}, authorize)
						return err
					}
					if scope == "prior" {
						victim = uuid.NewString()
						if err := invoke(victim); err != nil {
							t.Fatal(err)
						}
					} else {
						victim = id
					}
					var actor string
					var hash, result []byte
					changed := false
					j.write = func(e recovery.Evidence) {
						if changed || e.OperationID != id || e.Stage != stage {
							return
						}
						changed = true
						if err := owner.QueryRow(ctx, "SELECT actor_id,request_hash,result_body FROM app.security_operations WHERE id=$1", victim).Scan(&actor, &hash, &result); err != nil {
							t.Fatal(err)
						}
						switch field {
						case "actor_id":
							exec(t, "UPDATE app.security_operations SET actor_id=NULL WHERE id=$1", victim)
						case "request_hash":
							exec(t, "UPDATE app.security_operations SET request_hash=decode(repeat('01',32),'hex') WHERE id=$1", victim)
						case "result_body":
							exec(t, "UPDATE app.security_operations SET result_body=result_body||convert_to(' ','UTF8') WHERE id=$1", victim)
						}
					}
					if err := invoke(id); err == nil {
						t.Fatal("original security metadata rebased")
					}
					if !changed || stage == "intent" && applies != 0 {
						t.Fatal("intent substitution reached apply")
					}
					j.write = nil
					exec(t, "UPDATE app.security_operations SET actor_id=$2,request_hash=$3,result_body=$4 WHERE id=$1", victim, actor, hash, result)
					if err := invoke(id); err != nil {
						t.Fatal("original resume", err)
					}
					count := len(j.records)
					if err := invoke(id); err != nil || applies != 1 || len(j.records) != count {
						t.Fatal("original replay changed result or charge", applies, err)
					}
				})
			}
		}
	}
	for _, stage := range []string{"intent", "applied"} {
		for _, change := range []string{"logout", "generation", "expiry"} {
			t.Run("reauthentication after "+stage+" "+change, func(t *testing.T) {
				s, login, j := fixture(t)
				original := login.Session.ID
				login.Reauthentication = &identity.ReauthenticationBinding{SessionID: original, Generation: login.Session.Generation, Key: login.Session.Key}
				login.Session.ID = uuid.NewString()
				login.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
				changed := false
				j.write = func(e recovery.Evidence) {
					if changed || e.OperationID != login.Session.ID || e.Stage != stage {
						return
					}
					changed = true
					switch change {
					case "logout":
						exec(t, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", original)
					case "generation":
						exec(t, "UPDATE app.identity_sessions SET generation=generation+1 WHERE id=$1", original)
					case "expiry":
						exec(t, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", original)
					}
				}
				if _, err := s.CreateSession(ctx, login); err == nil || !changed {
					t.Fatal("changed original session accepted", changed, err)
				}
				if _, err := s.SessionByToken(ctx, login.Session.AccessHash); err == nil {
					t.Fatal("replacement became usable after original changed")
				}
				j.write = nil
				if err := s.ReconcileApplied(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := s.SessionByToken(ctx, login.Session.AccessHash); err == nil {
					t.Fatal("reconciliation bypassed original reauthentication")
				}
			})
		}
	}
	t.Run("durable same identity replacement", func(t *testing.T) {
		s, login, j := fixture(t)
		original := login.Session
		binding := identity.ReauthenticationBinding{SessionID: original.ID, Generation: original.Generation, Key: original.Key}
		transaction := identity.Transaction{StateHash: sha256.Sum256([]byte(uuid.NewString())), BrowserHash: sha256.Sum256([]byte(uuid.NewString())), Nonce: "local", Verifier: "local", ReturnPath: "/account/security", ExpiresAt: time.Now().Add(time.Minute), Reauthentication: &binding}
		if err := s.PutTransaction(ctx, transaction); err != nil {
			t.Fatal(err)
		}
		got, err := s.TakeTransaction(ctx, transaction.StateHash, transaction.BrowserHash, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		login.Reauthentication = got.Reauthentication
		login.Session.ID = uuid.NewString()
		login.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
		next, err := s.CreateSession(ctx, login)
		if err != nil || next.ID != login.Session.ID || next.Key != original.Key || next.Account.ID != original.Account.ID {
			t.Fatal("same original identity", next.ID, err)
		}
		count := len(j.records)
		if _, err := s.CreateSession(ctx, login); err != nil || len(j.records) != count {
			t.Fatal("same original replay", err)
		}
		exec(t, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", original.ID)
		if _, err := s.CreateSession(ctx, login); err == nil {
			t.Fatal("confirmed replay ignored original logout")
		}
	})
	t.Run("original binding rechecked during final read proof", func(t *testing.T) {
		s, login, j := fixture(t)
		original := login.Session.ID
		login.Reauthentication = &identity.ReauthenticationBinding{SessionID: original, Generation: login.Session.Generation, Key: login.Session.Key}
		login.Session.ID = uuid.NewString()
		login.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
		confirmedReads := 0
		j.verified = func() {
			var confirmed bool
			if err := owner.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.security_operations WHERE id=$1 AND state='confirmed')", login.Session.ID).Scan(&confirmed); err != nil {
				t.Fatal(err)
			}
			if confirmed {
				confirmedReads++
				if confirmedReads == 2 {
					exec(t, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", original)
				}
			}
		}
		if _, err := s.CreateSession(ctx, login); err == nil || confirmedReads != 2 {
			t.Fatal("original lost after final proof", confirmedReads, err)
		}
	})
	t.Run("original token issue time versus confirmed floor", func(t *testing.T) {
		s, login, _ := fixture(t)
		reset := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Second).Add(500 * time.Millisecond)
		if code := passwordDelivery(t, s, login.Session.Key, reset, time.Now()); code != 204 {
			t.Fatal(code)
		}
		security, err := s.EnsureSecurity(ctx, login.Session.Key, time.Now(), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			return identity.SecurityState{Exists: true, PasswordReset: reset.Format(time.RFC3339Nano)}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		login.SecurityRevision = security.Revision
		login.Session.PasswordResetBaseline = security.PasswordReset
		for _, issued := range []time.Time{{}, reset.Add(-time.Second), reset.Add(400 * time.Millisecond), time.Now().Add(time.Hour), reset.Add(time.Second)} {
			login.Session.ID = uuid.NewString()
			login.Session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
			login.AccessIssuedAt = issued
			_, err := s.CreateSession(ctx, login)
			want := issued.Equal(reset.Add(time.Second))
			if (err == nil) != want {
				t.Fatal("original issue time", issued, err)
			}
		}
	})
	t.Run("delivery freshness after original journal wait", func(t *testing.T) {
		s, login, j := fixture(t)
		reset := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
		waited := false
		j.write = func(e recovery.Evidence) {
			if waited || e.Kind != passwordchange.Kind || e.Stage != "intent" {
				return
			}
			waited = true
			timer := time.NewTimer(1100 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		if code := passwordDelivery(t, s, login.Session.Key, reset, time.Now().Add(-299*time.Second)); code == 204 || !waited {
			t.Fatal("expired delivery accepted", code)
		}
		var count int
		if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.security_operations WHERE kind='password_changed'").Scan(&count); err != nil || count != 1 {
			t.Fatal("original registration", count, err)
		}
		j.write = nil
		if code := passwordDelivery(t, s, login.Session.Key, reset, time.Now()); code != 204 {
			t.Fatal("fresh delivery of original", code)
		}
		if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.security_operations WHERE kind='password_changed'").Scan(&count); err != nil || count != 1 {
			t.Fatal("retry charged again", count, err)
		}
	})
	t.Run("exact global security capacity and journal inventory", func(t *testing.T) {
		s, login, j := fixture(t)
		var count int
		if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.security_operations").Scan(&count); err != nil {
			t.Fatal(err)
		}
		batch := &pgx.Batch{}
		for ; count < 499; count++ {
			id := uuid.NewString()
			body := json.RawMessage(`{}`)
			hash := sha256.Sum256([]byte("profile|" + login.Session.Account.ID + "||{}"))
			intent, err := json.Marshal(map[string]any{"operation_id": id, "kind": "profile", "actor_id": login.Session.Account.ID, "target_id": "", "epoch": 1, "request_sha256": hex.EncodeToString(hash[:]), "request": body})
			if err != nil {
				t.Fatal(err)
			}
			result := []byte(`{}`)
			batch.Queue("INSERT INTO app.security_operations(id,kind,actor_id,request_hash,intent_body,result_body,state,confirmed_at) VALUES($1,'profile',$2,$3,$4,$5,'confirmed',now())", id, login.Session.Account.ID, hash[:], intent, result)
			intentHash := sha256.Sum256(intent)
			receipt, _ := json.Marshal(map[string]any{"epoch": 1, "intent_sha256": hex.EncodeToString(intentHash[:]), "result": json.RawMessage(result)})
			for _, e := range []recovery.Evidence{{OperationID: id, Kind: "profile", Stage: "intent", Body: intent}, {OperationID: id, Kind: "profile", Stage: "applied", Body: receipt}} {
				if err := j.Record(ctx, e); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := owner.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatal(err)
		}
		authorize := func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.currentActor(ctx, tx, login.Session, false)
			return err
		}
		invoke := func(id string) error {
			_, err := s.criticalWithAuthority(ctx, id, "profile", login.Session.Account.ID, "", struct{}{}, func(context.Context, pgx.Tx) (operationResult, error) { return operationResult{}, nil }, authorize)
			return err
		}
		original := uuid.NewString()
		if err := invoke(original); err != nil {
			t.Fatal("operation500", err)
		}
		if len(j.records) != 1000 {
			t.Fatal("journal1000", len(j.records))
		}
		if err := invoke(original); err != nil {
			t.Fatal("replay at capacity", err)
		}
		if err := invoke(uuid.NewString()); err == nil {
			t.Fatal("operation501 admitted")
		}
		if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.security_operations").Scan(&count); err != nil || count != 500 {
			t.Fatal("charge conservation", count, err)
		}
		extra := recovery.Evidence{OperationID: uuid.NewString(), Kind: "profile", Stage: "intent", Body: []byte(`{"epoch":1}`)}
		if err := j.Record(ctx, extra); err != nil {
			t.Fatal(err)
		}
		if _, err := s.prepareSecurityProof(ctx, ""); err == nil {
			t.Fatal("journal1001 accepted")
		}
	})
}
