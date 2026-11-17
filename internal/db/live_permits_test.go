package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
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

func TestLivePermitRejectsInvalidInputBeforeDatabase(t *testing.T) {
	s := &LiveStore{}
	session := identity.Session{ID: uuid.NewString(), Account: identity.Account{ID: uuid.NewString()}}
	key, class := uuid.NewString(), uuid.NewString()
	for _, input := range []live.PermitRequest{{}, {ExpectedRevision: 1, Purpose: "host"}, {ExpectedRevision: 9007199254740992, Purpose: "join"}} {
		if out, err := s.IssuePermit(context.Background(), session, key, class, input); err != live.ErrValidation || out.ID != "" {
			t.Fatal("invalid issue input", out, err)
		}
	}
	if out, err := s.Permit(context.Background(), session, "invalid"); err != live.ErrValidation || out.ID != "" {
		t.Fatal("invalid permit ID", out, err)
	}
	if out, err := s.ConsumePermit(context.Background(), session, "invalid"); err != live.ErrValidation || out.PermitID != "" {
		t.Fatal("invalid consume ID", err)
	}
	if out, err := s.LoadConsumedPermit(context.Background(), session, "invalid"); err != live.ErrValidation || out.PermitID != "" {
		t.Fatal("invalid work ID", err)
	}
}

func TestDisposableLiveAccessSchema(t *testing.T) {
	f := newLiveTestFixture(t)
	for _, table := range []string{"live_permit_requests", "live_permit_consumptions", "live_registration_requests", "live_registration_heads", "live_registration_dispatches", "live_registration_results", "live_registration_result_heads", "live_registration_bindings", "live_registration_permits"} {
		var count int
		if err := f.store.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&count); err != nil {
			t.Fatal("required private persistence", table, err)
		}
		var enabled, forced bool
		if err := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&enabled, &forced); err != nil || !enabled || !forced {
			t.Fatal("forced RLS", table, err)
		}
		if _, err := f.store.pool.Exec(f.ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime deletion allowed", table)
		}
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, path := range []string{"migrations/000022_live_access.down.sql", "migrations/000022_live_access.up.sql"} {
		body, e := migrations.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(f.ctx, string(body)); e != nil {
			t.Fatal("transactional migration", path, e)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.store.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.live_permit_requests").Scan(&count); err != nil {
		t.Fatal("restored grants", err)
	}
}

func accessPermitFixture(t *testing.T, substitute ...bool) (scheduleFixture, string) {
	t.Helper()
	f := newScheduleFixture(t)
	f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{MerchantContext: "local"})
	f.assign(t, f.instructor, scheduleNow(t, f.liveTestFixture).Add(-time.Hour), f.start.Add(24*time.Hour))
	c := f.change(f.start)
	if len(substitute) != 0 && substitute[0] {
		id := scheduleAccount(t, f.liveTestFixture, "instructor")
		scheduleReadyHost(t, f.liveTestFixture, id, "substitute-main")
		f.assign(t, id, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
		c.Proposal.SubstituteID = &id
	}
	scheduleConfirm(t, f, c)
	// These matching local receipts model a schedule confirmed before its entry window.
	from := f.start.Format(time.RFC3339Nano)
	until := f.start.Add(time.Hour).Format(time.RFC3339Nano)
	now := scheduleNow(t, f.liveTestFixture).Truncate(time.Minute)
	to := now.Add(time.Minute).Format(time.RFC3339Nano)
	toEnd := now.Add(time.Hour + time.Minute).Format(time.RFC3339Nano)
	replace := func(b []byte) []byte {
		b = bytes.ReplaceAll(b, []byte(until), []byte(toEnd))
		return bytes.ReplaceAll(b, []byte(from), []byte(to))
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, table := range []string{"live_operations", "schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results", "schedule_reservations", "schedule_result_heads", "classes"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(f.ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE resource_kind='class' AND resource_id=$1 ORDER BY id", c.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	var ops []liveOperation
	for rows.Next() {
		o, e := scanLive(rows)
		if e != nil {
			t.Fatal(e)
		}
		ops = append(ops, o)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, o := range ops {
		var in liveIntent
		if err = json.Unmarshal(o.Intent, &in); err != nil {
			t.Fatal(err)
		}
		in.Request = replace(in.Request)
		oldID := o.ID
		if o.Kind == "schedule_result" {
			var result scheduleResult
			if err = json.Unmarshal(in.Request, &result); err != nil {
				t.Fatal(err)
			}
			o.ID = scheduleKey("result", result.RequestID, result)
			in.OperationID = o.ID
		}
		o.Hash = hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), in.Request...))
		in.RequestHash = hex.EncodeToString(o.Hash)
		o.Intent, o.Result = scheduleJSON(in), replace(o.Result)
		if oldID != o.ID {
			_, err = tx.Exec(f.ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body,result_body,state,confirmed_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'confirmed',clock_timestamp()); UPDATE app.classes SET result_id=NULL WHERE result_id=$10; UPDATE app.schedule_results SET operation_id=$1 WHERE operation_id=$10; UPDATE app.schedule_result_heads SET operation_id=$1 WHERE operation_id=$10; UPDATE app.classes SET result_id=$1 WHERE id=$5; DELETE FROM app.live_operations WHERE id=$10", pgx.QueryExecModeSimpleProtocol, o.ID, o.Kind, o.ActorID, o.ResourceKind, o.ResourceID, o.Epoch, o.Hash, o.Intent, o.Result, oldID)
			delete(f.journal.records, oldID+"intent")
			delete(f.journal.records, oldID+"applied")
		} else {
			_, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", o.ID, o.Hash, o.Intent, o.Result)
		}
		if err != nil {
			t.Fatal(err)
		}
		f.journal.records[o.ID+"intent"], f.journal.records[o.ID+"applied"] = string(o.Intent), string(liveReceipt(o))
	}
	for _, table := range []string{"schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results"} {
		if _, err = tx.Exec(f.ctx, "UPDATE app."+table+" SET body=convert_to(replace(replace(convert_from(body,'UTF8'),$1,$2),$3,$4),'UTF8')", until, toEnd, from, to); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.schedule_reservations SET starts_at=starts_at+($2::timestamptz-$3::timestamptz),ends_at=ends_at+($2::timestamptz-$3::timestamptz) WHERE class_id=$1", c.OperationID, now.Add(time.Minute), f.start); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"live_operations", "schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results", "schedule_reservations", "schedule_result_heads", "classes"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("synthetic schedule evidence", err)
	}
	l, err := f.store.learningProof(f.ctx)
	if err != nil {
		t.Fatal("synthetic financial proof", err)
	}
	p, err := f.store.proof(f.ctx, "", "")
	if err != nil {
		t.Fatal("synthetic live proof", err)
	}
	if err = withTxErr(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) error {
		if e := f.store.checkProof(ctx, tx, p); e != nil {
			return e
		}
		_, e := f.store.liveAccessAt(ctx, tx, f.session, c.OperationID, 1, "start", l, true)
		return e
	}); err != nil {
		t.Fatal("synthetic current-window authority", err)
	}
	return f, c.OperationID
}

func TestDisposableLivePermitOneUse(t *testing.T) {
	f, class := accessPermitFixture(t)
	key := uuid.NewString()
	in := live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}
	p, err := f.store.IssuePermit(f.ctx, f.session, key, class, in)
	if err != nil || p.ID != key || p.Status != "issued" || p.ClassID != class {
		t.Fatal("issue", p, err)
	}
	replay, err := f.store.IssuePermit(f.ctx, f.session, key, class, in)
	if err != nil || replay != p {
		t.Fatal("immutable replay", replay, err)
	}
	if _, err = f.store.IssuePermit(f.ctx, f.session, uuid.NewString(), class, in); !errors.Is(err, live.ErrConflict) {
		t.Fatal("competing permit", err)
	}
	changed := in
	changed.ExpectedRevision++
	if _, err = f.store.IssuePermit(f.ctx, f.session, key, class, changed); !errors.Is(err, live.ErrConflict) {
		t.Fatal("changed key payload", err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, e := f.store.ConsumePermit(f.ctx, f.session, key)
			if e == nil && (w.PermitID != key || w.ProviderUserID != "owner-main" || w.RegistrantID != "" || w.ConsumedAt.IsZero()) {
				e = errors.New("wrong credential work")
			}
			results <- e
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for e := range results {
		if e == nil {
			wins++
		} else if !errors.Is(e, live.ErrPermitConsumed) && !errors.Is(e, live.ErrRecovery) {
			t.Fatal(e)
		}
	}
	if wins != 1 {
		t.Fatal("consume winners", wins)
	}
	w, err := f.store.LoadConsumedPermit(f.ctx, f.session, key)
	if err != nil || w.PermitID != key || !w.PermitExpiresAt.Equal(p.ExpiresAt) {
		t.Fatal("consumed work", err)
	}
	status, err := f.store.Permit(f.ctx, f.session, key)
	if err != nil || status.Status != "consumed" || !status.ExpiresAt.Equal(p.ExpiresAt) {
		t.Fatal("status", status, err)
	}
	if _, err = f.store.ConsumePermit(f.ctx, f.session, key); !errors.Is(err, live.ErrPermitConsumed) {
		t.Fatal("second consume", err)
	}
}

func TestDisposableLivePermitConcurrentIssue(t *testing.T) {
	f, class := accessPermitFixture(t)
	results := make(chan error, 4)
	var group sync.WaitGroup
	for range 4 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := f.store.IssuePermit(f.ctx, f.session, uuid.NewString(), class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"})
			results <- err
		}()
	}
	group.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if !errors.Is(err, live.ErrRecovery) && !errors.Is(err, live.ErrConflict) {
			t.Fatal(err)
		}
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_permit_requests WHERE class_id=$1", class).Scan(&count); err != nil || count != 1 || wins != 1 {
		t.Fatal("competing allocation", count, wins, err)
	}
}

func TestDisposableLivePermitVerificationOutsideGuards(t *testing.T) {
	for _, drift := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged", true: "changed_stamp"}[drift], func(t *testing.T) {
			f, class := accessPermitFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			f.journal.verify = func() { once.Do(func() { close(entered); <-release }) }
			ctx, cancel := context.WithCancel(f.ctx)
			done := make(chan error, 1)
			joined, released := false, false
			defer func() {
				cancel()
				if !released {
					close(release)
				}
				if !joined {
					<-done
				}
			}()
			go func() {
				_, err := f.store.IssuePermit(ctx, f.session, uuid.NewString(), class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"})
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("verification did not block")
			}
			guardCtx, stop := context.WithTimeout(f.ctx, time.Second)
			err := withTxErr(guardCtx, f.store.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, _, e := f.store.lock(ctx, tx); e != nil {
					return e
				}
				if _, _, e := f.store.payments.lock(ctx, tx); e != nil {
					return e
				}
				return nil
			})
			stop()
			if err != nil {
				t.Fatal("verification retained guards", err)
			}
			if drift {
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.live_guard SET revision=revision+1 WHERE singleton"); err != nil {
					t.Fatal(err)
				}
			}
			close(release)
			released = true
			err = <-done
			joined = true
			if drift && !errors.Is(err, live.ErrRecovery) || !drift && err != nil {
				t.Fatal("guarded proof comparison", err)
			}
		})
	}
}

func TestDisposableLivePermitReceiptRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f, class := accessPermitFixture(t)
			key := uuid.NewString()
			in := live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}
			f.journal.fail = stage
			if out, err := f.store.IssuePermit(f.ctx, f.session, key, class, in); !errors.Is(err, checkout.ErrPending) || out.ID != "" {
				t.Fatal("pending issue", out, err)
			}
			var issued, expires time.Time
			if err := f.owner.QueryRow(f.ctx, "SELECT issued_at,expires_at FROM app.live_permit_requests WHERE operation_id=$1", key).Scan(&issued, &expires); err != nil || expires.Sub(issued) != 60*time.Second {
				t.Fatal("reserved lifetime", err)
			}
			f.journal.fail = ""
			out, err := f.store.IssuePermit(f.ctx, f.session, key, class, in)
			if err != nil || !out.ExpiresAt.Equal(expires) || out.Status != "issued" {
				t.Fatal("same expiry recovery", out, err)
			}
		})
	}
}

func TestDisposableLivePermitPendingDeniedStatus(t *testing.T) {
	f, class := accessPermitFixture(t)
	id := uuid.NewString()
	input := live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}
	f.journal.fail = "intent"
	if p, err := f.store.IssuePermit(f.ctx, f.session, id, class, input); !errors.Is(err, checkout.ErrPending) || p.ID != "" {
		t.Fatal("pending issue", p.ID, err)
	}
	pending, err := f.store.Permit(f.ctx, f.session, id)
	if err != nil || pending.Status != "pending" || pending.ExpiresAt.IsZero() {
		t.Fatal("safe pending status", pending, err)
	}
	scheduleAbort(t, f, id)
	denied, err := f.store.Permit(f.ctx, f.session, id)
	if err != nil || denied.Status != "denied" || !denied.ExpiresAt.Equal(pending.ExpiresAt) {
		t.Fatal("safe denied status", denied, err)
	}
	if p, err := f.store.IssuePermit(f.ctx, f.session, id, class, input); !errors.Is(err, identity.ErrForbidden) || p.ID != "" {
		t.Fatal("denied issue replay", p.ID, err)
	}
}

func TestDisposableLivePermitConsumeReceiptRecovery(t *testing.T) {
	f, class := accessPermitFixture(t)
	id := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, f.session, id, class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}); err != nil {
		t.Fatal(err)
	}
	f.journal.fail = "applied"
	if w, err := f.store.ConsumePermit(f.ctx, f.session, id); !errors.Is(err, checkout.ErrPending) || w.PermitID != "" {
		t.Fatal("uncertain consumption", w.PermitID, err)
	}
	f.journal.fail = ""
	if w, err := f.store.ConsumePermit(f.ctx, f.session, id); !errors.Is(err, live.ErrPermitConsumed) || w.PermitID != "" {
		t.Fatal("consumption recovery releases nothing", err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("consumption receipt must settle", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_permit_consumptions WHERE permit_id=$1", id).Scan(&count); err != nil || count != 1 {
		t.Fatal("single consumption", count, err)
	}
}

func TestDisposableLivePermitAuthority(t *testing.T) {
	for _, change := range []string{"blocked", "reset", "role", "session", "refresh"} {
		t.Run(change, func(t *testing.T) {
			f, class := accessPermitFixture(t)
			id := uuid.NewString()
			p, err := f.store.IssuePermit(f.ctx, f.session, id, class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"})
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "blocked":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
			case "reset":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET password_reset='changed' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject)
			case "role":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", f.session.Account.ID)
			case "session":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp() WHERE id=$1", f.session.ID)
			case "refresh":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET revision=revision+1,checked_at=clock_timestamp() WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject)
			}
			if err != nil {
				t.Fatal(err)
			}
			w, err := f.store.ConsumePermit(f.ctx, f.session, id)
			if change == "refresh" {
				if err != nil || !w.PermitExpiresAt.Equal(p.ExpiresAt) {
					t.Fatal("semantic refresh", err)
				}
			} else if err == nil || w.PermitID != "" {
				t.Fatal("lost authority released work", err)
			}
		})
	}
}

func TestDisposableLivePermitStaffIsolation(t *testing.T) {
	f, class := accessPermitFixture(t)
	instructor := f.session
	instructor.ID, instructor.Account.ID, instructor.Key.Subject = uuid.NewString(), f.instructor, "local|"+f.instructor
	instructor.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.identity_sessions(id,account_id,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at) VALUES($1,$2,$3,$4,'local',$5,$5,$5)", instructor.ID, instructor.Account.ID, instructor.AccessHash[:], []byte("synthetic"), instructor.AccessExpiresAt); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, instructor, id, class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}); err != nil {
		t.Fatal("primary own start", err)
	}
	w, err := f.store.ConsumePermit(f.ctx, instructor, id)
	if err != nil || w.ProviderUserID != "instructor-main" || w.RegistrantID != "" {
		t.Fatal("own provider identity", err)
	}
	for _, role := range []string{"student", "admin", "instructor", "super_admin"} {
		foreign := scheduleSession(t, f, role)
		if w, err := f.store.LoadConsumedPermit(f.ctx, foreign, id); err == nil || w.PermitID != "" {
			t.Fatal("foreign work", role, err)
		}
		if p, err := f.store.IssuePermit(f.ctx, foreign, uuid.NewString(), class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}); err == nil || p.ID != "" {
			t.Fatal("foreign host permit", role, err)
		}
	}
}

func TestDisposableLivePermitSubstitute(t *testing.T) {
	f, class := accessPermitFixture(t, true)
	c, err := f.store.StaffClass(f.ctx, f.session, class)
	if err != nil || c.SubstituteID == nil {
		t.Fatal("substitute fixture", err)
	}
	session := f.session
	session.ID, session.Account.ID = uuid.NewString(), *c.SubstituteID
	session.Key.Subject = "local|" + session.Account.ID
	session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	if _, err = f.owner.Exec(f.ctx, "INSERT INTO app.identity_sessions(id,account_id,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at) VALUES($1,$2,$3,$4,'local',$5,$5,$5)", session.ID, session.Account.ID, session.AccessHash[:], []byte("synthetic"), session.AccessExpiresAt); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if _, err = f.store.IssuePermit(f.ctx, session, id, class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}); err != nil {
		t.Fatal("substitute own start", err)
	}
	w, err := f.store.ConsumePermit(f.ctx, session, id)
	if err != nil || w.ProviderUserID != "substitute-main" || w.RegistrantID != "" {
		t.Fatal("substitute provider binding", err)
	}
}

func TestDisposableLivePermitLateAuthority(t *testing.T) {
	for _, phase := range []string{"issue", "consume", "reload"} {
		t.Run(phase, func(t *testing.T) {
			f, class := accessPermitFixture(t)
			id := uuid.NewString()
			input := live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}
			if phase != "issue" {
				if _, err := f.store.IssuePermit(f.ctx, f.session, id, class, input); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "reload" {
				if _, err := f.store.ConsumePermit(f.ctx, f.session, id); err != nil {
					t.Fatal(err)
				}
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
					t.Fatal(err)
				}
				if w, err := f.store.LoadConsumedPermit(f.ctx, f.session, id); err == nil || w.PermitID != "" {
					t.Fatal("post-consumption authority loss", err)
				}
				return
			}
			f.journal.record = func(e recovery.Evidence) {
				if e.Kind == "permit_"+phase && e.Stage == "intent" {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET password_reset='late-change' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject); err != nil {
						t.Error(err)
					}
				}
			}
			if phase == "issue" {
				if p, err := f.store.IssuePermit(f.ctx, f.session, id, class, input); err == nil || p.ID != "" {
					t.Fatal("late issue authority loss", err)
				}
			} else if w, err := f.store.ConsumePermit(f.ctx, f.session, id); err == nil || w.PermitID != "" {
				t.Fatal("late consumption authority loss", err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_permit_consumptions WHERE permit_id=$1", id).Scan(&count); err != nil || count != 0 {
				t.Fatal("authority loss consumed permit", count, err)
			}
		})
	}
}

func TestDisposableLivePermitClassEvidence(t *testing.T) {
	for _, change := range []string{"revision", "ended", "receipt"} {
		t.Run(change, func(t *testing.T) {
			f, class := accessPermitFixture(t)
			id := uuid.NewString()
			if _, err := f.store.IssuePermit(f.ctx, f.session, id, class, live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.ConsumePermit(f.ctx, f.session, id); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "revision":
				c := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: class, ExpectedRevision: 1, Reason: "Synthetic revision after consumption"}
				if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
					t.Fatal(err)
				}
				w, err := f.store.LoadScheduleWork(f.ctx, c.OperationID)
				if err != nil {
					t.Fatal(err)
				}
				if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, scheduleMeeting(t, f, w)); err != nil {
					t.Fatal(err)
				}
			case "ended":
				w, err := f.store.LoadConsumedPermit(f.ctx, f.session, id)
				if err != nil {
					t.Fatal(err)
				}
				now := scheduleNow(t, f.liveTestFixture)
				start, end := now.Add(-time.Minute), now.Add(-time.Second)
				e := live.ProviderEvent{ReceiptID: uuid.NewString(), Event: "meeting.ended", AccountID: w.ProviderAccountID, MeetingID: w.MeetingID, OwnerID: w.ExpectedMeeting.OwnerID, OccurrenceID: "synthetic-ended", Supported: true, EventAt: now, StartedAt: &start, EndedAt: &end}
				body := liveAppliedEvent{ClassID: class, ClassRevision: 1, Event: e}
				if _, err = f.store.critical(f.ctx, liveCommand{ID: uuid.NewString(), Kind: "webhook_apply", ActorID: f.session.Account.ID, ResourceKind: "webhook", ResourceID: e.ReceiptID, Payload: body}, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return body, nil }); err != nil {
					t.Fatal(err)
				}
			case "receipt":
				delete(f.journal.records, id+"applied")
			}
			if w, err := f.store.LoadConsumedPermit(f.ctx, f.session, id); err == nil || w.PermitID != "" {
				t.Fatal("changed class evidence released work", err)
			}
		})
	}
}

func TestDisposableLivePermitExpiry(t *testing.T) {
	f, class := accessPermitFixture(t)
	id := uuid.NewString()
	input := live.PermitRequest{ExpectedRevision: 1, Purpose: "start"}
	if _, err := f.store.IssuePermit(f.ctx, f.session, id, class, input); err != nil {
		t.Fatal(err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	v, err := permitAt(f.ctx, tx, id)
	if err != nil {
		t.Fatal(err)
	}
	now, err := scheduleClock(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	v.Allocation.IssuedAt = now.Add(-61 * time.Second)
	v.Allocation.Work.PermitExpiresAt = v.Allocation.IssuedAt.Add(live.PermitLifetime)
	o := v.Operation
	var intent liveIntent
	if err = json.Unmarshal(o.Intent, &intent); err != nil {
		t.Fatal(err)
	}
	intent.Request = scheduleJSON(v.Allocation)
	o.Hash = hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), intent.Request...))
	intent.RequestHash = hex.EncodeToString(o.Hash)
	o.Intent = scheduleJSON(intent)
	o.Result = scheduleJSON(liveResult{Data: scheduleJSON(v.Allocation)})
	for _, table := range []string{"live_operations", "live_permit_requests"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_permit_requests SET issued_at=$2,expires_at=$3,body=$4 WHERE operation_id=$1", id, v.Allocation.IssuedAt, v.Allocation.Work.PermitExpiresAt, scheduleJSON(v.Allocation)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", id, o.Hash, o.Intent, o.Result); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"live_operations", "live_permit_requests"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.records[id+"intent"], f.journal.records[id+"applied"] = string(o.Intent), string(liveReceipt(o))
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("synthetic prior permit receipt", err)
	}
	if w, err := f.store.ConsumePermit(f.ctx, f.session, id); !errors.Is(err, live.ErrPermitExpired) || w.PermitID != "" {
		t.Fatal("expired consumption", err)
	}
	for _, read := range []func() (live.Permit, error){func() (live.Permit, error) { return f.store.Permit(f.ctx, f.session, id) }, func() (live.Permit, error) { return f.store.IssuePermit(f.ctx, f.session, id, class, input) }} {
		p, e := read()
		if e != nil || p.Status != "expired" || !p.ExpiresAt.Equal(v.Allocation.Work.PermitExpiresAt) {
			t.Fatal("immutable expiry replay", p, e)
		}
	}
}
