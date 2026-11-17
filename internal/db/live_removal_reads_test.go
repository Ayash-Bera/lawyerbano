package db

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"testing"
	"time"
)

func TestLiveRemovalSDKID(t *testing.T) {
	for _, value := range []string{"1", "42", "9007199254740991"} {
		if id, err := liveSDKUserID(value); err != nil || id < 1 {
			t.Fatal("canonical ID", value, id, err)
		}
	}
	for _, value := range []string{"", "0", "00", "01", "+1", "-1", " 1", "1 ", "1.0", "1e3", "9007199254740992", "opaque", "١"} {
		if _, err := liveSDKUserID(value); err == nil {
			t.Fatal("noncanonical ID", value)
		}
	}
}

func TestDisposableLiveRemovalCurrentAfterWait(t *testing.T) {
	for _, action := range []string{"request", "authorize", "evidence", "activity"} {
		for _, expiry := range []string{"current", "session", "security"} {
			t.Run(action+"/"+expiry, func(t *testing.T) {
				f := newRemovalFixture(t)
				key := uuid.NewString()
				if _, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request()); err != nil {
					t.Fatal(err)
				}
				evidence := uuid.NewString()
				in := live.RemovalEvidence{ExpectedRevision: 1, ParticipantID: f.participant, Outcome: "sdk_acknowledged"}
				if action == "evidence" {
					if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, evidence, in); err != nil {
						t.Fatal(err)
					}
				}
				boundary := scheduleNow(t, f.liveTestFixture).Add(time.Second)
				if expiry == "session" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", f.session.ID, boundary); err != nil {
						t.Fatal(err)
					}
				}
				if expiry == "security" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject, boundary.Add(-5*time.Minute)); err != nil {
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
				if err = scheduleLocks(f.ctx, tx, "class:"+f.class); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(f.ctx)
				done := make(chan error, 1)
				joined := false
				defer func() {
					cancel()
					_ = tx.Rollback(f.ctx)
					if !joined {
						<-done
					}
				}()
				go func() {
					var err error
					switch action {
					case "request":
						_, err = f.store.RequestRemoval(ctx, f.session, key, f.class, f.request())
					case "authorize":
						var value live.RemovalAuthorization
						value, err = f.store.AuthorizeRemoval(ctx, f.session, f.class, key)
						if err != nil && value.ClassID != "" {
							t.Error("authorization leaked on error")
						}
					case "evidence":
						_, err = f.store.RecordRemovalEvidence(ctx, f.session, f.class, key, evidence, in)
					case "activity":
						var value live.ClassActivity
						value, err = f.store.Activity(ctx, f.session, f.class)
						if err != nil && value.ClassID != "" {
							t.Error("activity leaked on error")
						}
					}
					done <- err
				}()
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
						t.Fatal("missing observed resource wait")
					}
					time.Sleep(5 * time.Millisecond)
				}
				if expiry != "current" {
					for scheduleNow(t, f.liveTestFixture).Before(boundary.Add(10 * time.Millisecond)) {
						time.Sleep(5 * time.Millisecond)
					}
				}
				if err = tx.Commit(f.ctx); err != nil {
					t.Fatal(err)
				}
				err, joined = <-done, true
				if expiry == "current" && err != nil {
					t.Fatal("current control", err)
				}
				if expiry != "current" && err == nil {
					t.Fatal("expired authority accepted")
				}
			})
		}
	}
}

func TestDisposableLiveRemovalStoredBinding(t *testing.T) {
	f := newRemovalFixture(t)
	key := uuid.NewString()
	if _, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request()); err != nil {
		t.Fatal(err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	o, err := scanLive(tx.QueryRow(f.ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", key))
	if err != nil {
		t.Fatal(err)
	}
	var intent liveIntent
	var r liveRemovalRequest
	if json.Unmarshal(o.Intent, &intent) != nil || json.Unmarshal(intent.Request, &r) != nil {
		t.Fatal("request fixture")
	}
	r.RequestOperationID = uuid.NewString()
	intent.Request = scheduleJSON(r)
	o.Hash = hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), intent.Request...))
	intent.RequestHash = hex.EncodeToString(o.Hash)
	o.Intent = scheduleJSON(intent)
	o.Result = scheduleJSON(liveResult{Data: scheduleJSON(r)})
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations DISABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", key, o.Hash, o.Intent, o.Result); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations ENABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	f.journal.records[key+"intent"], f.journal.records[key+"applied"] = string(o.Intent), string(liveReceipt(o))
	f.journal.mu.Unlock()
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("exact external bytes fixture", err)
	}
	if out, err := f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key); !errors.Is(err, live.ErrRecovery) || out.ClassID != "" {
		t.Fatal("foreign schedule pointer authorized", out, err)
	}
	if out, err := f.store.Activity(f.ctx, f.session, f.class); !errors.Is(err, live.ErrRecovery) || out.ClassID != "" {
		t.Fatal("foreign pointer projection", out, err)
	}
}
