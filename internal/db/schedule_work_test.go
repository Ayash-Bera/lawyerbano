package db

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func scheduleAbort(t *testing.T, f scheduleFixture, id string) {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"ALTER TABLE app.live_operations DISABLE TRIGGER live_operation_immutable", nil},
		{"UPDATE app.live_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", []any{id}},
		{"ALTER TABLE app.live_operations ENABLE TRIGGER live_operation_immutable", nil},
	} {
		if _, err = tx.Exec(f.ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.fail = ""
	if err = f.store.ReconcileLive(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableScheduleWorkDispatchAbortSuccessor(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	original, err := f.store.LoadScheduleWork(f.ctx, c.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	f.journal.fail = "intent"
	if _, sent, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID); !errors.Is(err, checkout.ErrPending) || sent {
		t.Fatalf("dispatch intent loss: %v %v", sent, err)
	}
	f.journal.fail = ""
	next := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: c.OperationID, ExpectedRevision: 1, Reason: "Recover proven dispatch abort"}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, next); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("pending dispatch successor: %v", err)
	}
	scheduleAbort(t, f, scheduleDispatchID(c.OperationID))
	if _, sent, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID); !errors.Is(err, live.ErrConflict) || sent {
		t.Fatalf("aborted original key: %v %v", sent, err)
	}
	f.journal.mu.Lock()
	abortReceipt := f.journal.records[scheduleDispatchID(c.OperationID)+"applied"]
	f.journal.mu.Unlock()
	if _, err = f.store.ScheduleChange(f.ctx, f.session, f.change(f.start)); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("abort released reservation: %v", err)
	}
	contender := next
	contender.OperationID = uuid.NewString()
	type outcome struct {
		id  string
		err error
	}
	start, results := make(chan struct{}), make(chan outcome, 2)
	for _, change := range []scheduling.Change{next, contender} {
		go func(change scheduling.Change) {
			<-start
			_, err := f.store.ScheduleChange(f.ctx, f.session, change)
			results <- outcome{change.OperationID, err}
		}(change)
	}
	close(start)
	winner, wins := "", 0
	for range 2 {
		got := <-results
		if got.err == nil {
			winner, wins = got.id, wins+1
		} else if !errors.Is(got.err, live.ErrRecovery) && !errors.Is(got.err, live.ErrConflict) {
			t.Errorf("successor: %v", got.err)
		}
	}
	if wins != 1 {
		t.Fatalf("explicit dispatch successor winners: %d", wins)
	}
	w, err := f.store.LoadScheduleWork(f.ctx, winner)
	if err != nil {
		t.Fatal(err)
	}
	expected := original
	expected.OperationID, expected.ClassRevision = winner, 2
	expected.DispatchRecovery = true
	if !reflect.DeepEqual(w, expected) {
		t.Fatalf("successor changed original work: %+v", w)
	}
	if _, sent, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID); err == nil || sent {
		t.Fatalf("stale dispatch: %v %v", sent, err)
	}
	if _, sent, err := f.store.ClaimScheduleDispatch(f.ctx, winner); err != nil || !sent {
		t.Fatalf("fresh dispatch: %v %v", sent, err)
	}
	if _, sent, err := f.store.ClaimScheduleDispatch(f.ctx, winner); err != nil || sent {
		t.Fatalf("repeated dispatch: %v %v", sent, err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.schedule_dispatches WHERE mutation_id=$1", c.OperationID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("dispatch permissions: %d %v", count, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, winner, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	readOnly := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: c.OperationID, ExpectedRevision: 2, Reason: "Verify recovered dispatch without resend"}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, readOnly); err != nil {
		t.Fatal(err)
	}
	w, sent, err := f.store.ClaimScheduleDispatch(f.ctx, readOnly.OperationID)
	if err != nil || sent || !w.Reconciliation || !w.Dispatched || w.DispatchRecovery || w.MutationOperationID != c.OperationID {
		t.Fatalf("recovered dispatch read-only reconciliation: %+v %v %v", w, sent, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, readOnly.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	unchanged := abortReceipt != "" && abortReceipt == f.journal.records[scheduleDispatchID(c.OperationID)+"applied"]
	f.journal.mu.Unlock()
	if !unchanged {
		t.Fatal("original abort receipt changed")
	}
}

func TestDisposableScheduleWorkDispatchAppliedSuccessor(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	f.journal.fail = "applied"
	if _, sent, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID); !errors.Is(err, checkout.ErrPending) || sent {
		t.Fatalf("applied receipt loss: %v %v", sent, err)
	}
	f.journal.fail = ""
	next := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: c.OperationID, ExpectedRevision: 1, Reason: "Recover uncertain dispatch receipt"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, next); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("unconfirmed permission bypassed: %v", err)
	}
	if err := f.store.ReconcileLive(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, next); err != nil {
		t.Fatal(err)
	}
	w, sent, err := f.store.ClaimScheduleDispatch(f.ctx, next.OperationID)
	if err != nil || sent || !w.Reconciliation || !w.Dispatched {
		t.Fatalf("second mutation permission: %+v %v %v", w, sent, err)
	}
}

func TestDisposableScheduleWorkResultAbortRecovery(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	w, _, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	result := scheduleMeeting(t, f, w)
	f.journal.fail = "intent"
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, result); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	reconcile := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: c.OperationID, ExpectedRevision: 1, Reason: "Recover confirmed result abort"}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, reconcile); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("unresolved result bypassed: %v", err)
	}
	f.journal.fail = ""
	f.journal.mu.Lock()
	saved := f.journal.records[c.OperationID+"applied"]
	delete(f.journal.records, c.OperationID+"applied")
	f.journal.mu.Unlock()
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, result); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("missing predecessor evidence: %v", err)
	}
	f.journal.mu.Lock()
	f.journal.records[c.OperationID+"applied"] = saved
	f.journal.mu.Unlock()
	body := scheduleResult{RequestID: c.OperationID, Result: result}
	scheduleAbort(t, f, scheduleKey("result", c.OperationID, body))
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, result); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("aborted result revived: %v", err)
	}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, reconcile); err != nil {
		t.Fatalf("explicit recovery: %v", err)
	}
	w, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, reconcile.OperationID)
	if err != nil || dispatch || !w.Reconciliation {
		t.Fatal(dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, reconcile.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
}

func scheduleSession(t *testing.T, f scheduleFixture, role string) identity.Session {
	t.Helper()
	id := scheduleAccount(t, f.liveTestFixture, role)
	session := f.session
	session.ID, session.Account.ID = uuid.NewString(), id
	session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	session.Key.Subject = "local|" + id
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.identity_sessions(id,account_id,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at) VALUES($1,$2,$3,$4,'local',$5,$5,$5)", session.ID, id, session.AccessHash[:], []byte("synthetic"), session.AccessExpiresAt); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestDisposableScheduleWorkNewRecoveryActor(t *testing.T) {
	f := newScheduleFixture(t)
	actor := scheduleSession(t, f, "super_admin")
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, actor, c); err != nil {
		t.Fatal(err)
	}
	w, _, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, scheduling.Result{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: scheduleNow(t, f.liveTestFixture)}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", actor.Account.ID); err != nil {
		t.Fatal(err)
	}
	reconcile := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: c.OperationID, ExpectedRevision: 1, Reason: "New authorized observer"}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, reconcile); err != nil {
		t.Fatal(err)
	}
	got, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, reconcile.OperationID)
	if err != nil || dispatch || got.Authority.AccountID != f.session.Account.ID || got.CorrelationID != w.CorrelationID || got.MutationOperationID != c.OperationID {
		t.Fatalf("new observer: %+v %v %v", got, dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, reconcile.OperationID, scheduleMeeting(t, f, got)); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableScheduleWorkSecurityAndDelivery(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.accounts.EnsureSecurity(f.ctx, f.session.Key, scheduleNow(t, f.liveTestFixture), 0, func(context.Context) (identity.SecurityState, error) {
		return identity.SecurityState{Exists: true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID); err != nil {
		t.Fatal(err)
	}
	w, _, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID)
	if err != nil {
		t.Fatalf("harmless refresh/browser expiry: %v", err)
	}
	ctx := context.WithValue(f.ctx, paymentDeliveryKey{}, jobs.Message{})
	if _, err := f.store.LoadScheduleWork(ctx, c.OperationID); err == nil {
		t.Fatal("stale delivery loaded work")
	}
	if err := f.store.RecordScheduleResult(ctx, c.OperationID, scheduleMeeting(t, f, w)); err == nil {
		t.Fatal("stale delivery recorded result")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET password_reset='changed' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.LoadScheduleWork(f.ctx, c.OperationID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("reset admitted work: %v", err)
	}
	if err := f.store.RecordScheduleResult(f.ctx, c.OperationID, scheduleMeeting(t, f, w)); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("reset admitted result: %v", err)
	}
}

func TestDisposableScheduleWorkAuthorityAfterWait(t *testing.T) {
	for _, change := range []string{"blocked", "stale"} {
		t.Run(change, func(t *testing.T) {
			f := newScheduleFixture(t)
			c := f.change(f.start)
			if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
				t.Fatal(err)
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
			if _, err = tx.Exec(f.ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE", f.session.Account.ID); err != nil {
				t.Fatal(err)
			}
			var xid string
			if err = tx.QueryRow(f.ctx, "SELECT pg_current_xact_id()::text").Scan(&xid); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			workCtx, stop := context.WithCancel(f.ctx)
			joined := false
			defer func() {
				stop()
				_ = tx.Rollback(f.ctx)
				if !joined {
					<-done
				}
			}()
			go func() { _, err := f.store.LoadScheduleWork(workCtx, c.OperationID); done <- err }()
			deadline := time.Now().Add(3 * time.Second)
			for {
				var waiting bool
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='transactionid' AND NOT granted AND transactionid::text=$1)", xid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("work did not wait on account anchor")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if change == "blocked" {
				_, err = tx.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
			} else {
				_, err = tx.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '5 minutes' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			err = <-done
			joined = true
			if !errors.Is(err, identity.ErrForbidden) {
				t.Fatalf("authority after wait: %v", err)
			}
		})
	}
}

func TestDisposableScheduleWorkStateIntegrity(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.pool.Exec(f.ctx, "UPDATE app.classes SET provider_meeting_id='foreign' WHERE id=$1", c.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.LoadScheduleWork(f.ctx, c.OperationID); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("foreign meeting binding loaded: %v", err)
	}
}

func TestDisposableScheduleWorkSubstituteInterval(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	scheduleConfirm(t, f, c)
	sub := scheduleAccount(t, f.liveTestFixture, "instructor")
	scheduleReadyHost(t, f.liveTestFixture, sub, "interval-sub")
	from, until := f.start.Add(10*time.Minute), f.start.Add(20*time.Minute)
	f.assign(t, sub, from, until)
	change := scheduling.Change{OperationID: uuid.NewString(), Kind: "substitute", ClassID: c.OperationID, ExpectedRevision: 1, Proposal: scheduling.Proposal{SubstituteID: &sub}, EffectiveFrom: from, EffectiveUntil: until, Reason: "Bound substitute interval"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, change); err != nil {
		t.Fatal(err)
	}
	w, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, change.OperationID)
	if err != nil || !dispatch || w.ProviderOwnerID != "owner-main" || !w.EffectiveFrom.Equal(from) || !w.EffectiveUntil.Equal(until) {
		t.Fatal(w, dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, change.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	var start, end time.Time
	if err = f.owner.QueryRow(f.ctx, "SELECT starts_at,ends_at FROM app.schedule_reservations WHERE request_id=$1 AND resource_kind='person' AND resource_id=$2", change.OperationID, sub).Scan(&start, &end); err != nil || !start.Equal(from) || !end.Equal(until) {
		t.Fatal(start, end, err)
	}
}

func TestDisposableScheduleWorkActions(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	scheduleConfirm(t, f, c)
	view, err := f.store.StaffClass(f.ctx, f.session, c.OperationID)
	if err != nil || !view.AllowedActions.Reschedule || !view.AllowedActions.Cancel || !view.AllowedActions.Substitute || view.AllowedActions.Join || view.AllowedActions.Start {
		t.Fatalf("staff actions: %+v %v", view.AllowedActions, err)
	}
	admin := scheduleSession(t, f, "admin")
	view, err = f.store.StaffClass(f.ctx, admin, c.OperationID)
	if err != nil || view.AllowedActions != (scheduling.Actions{}) {
		t.Fatalf("admin actions: %+v %v", view.AllowedActions, err)
	}
}

func TestScheduleRetirementBoundary(t *testing.T) {
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	old := scheduleClaim{Kind: "host", ID: uuid.NewString(), Start: now, End: now.Add(time.Hour)}
	for _, test := range []struct {
		name  string
		clock time.Time
		next  []scheduleClaim
		want  bool
	}{
		{"before preparation", now.Add(-time.Nanosecond), nil, true},
		{"at preparation", now, nil, false},
		{"past scheduled end", old.End.Add(time.Hour), nil, false},
		{"continuous retained coverage", old.End, []scheduleClaim{old}, true},
		{"shortened coverage", now, []scheduleClaim{{Kind: old.Kind, ID: old.ID, Start: old.Start.Add(time.Nanosecond), End: old.End}}, false},
		{"different person", now, []scheduleClaim{{Kind: old.Kind, ID: uuid.NewString(), Start: old.Start, End: old.End}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := scheduleCanRetire(test.clock, old, test.next); got != test.want {
				t.Fatalf("retirement=%v want %v", got, test.want)
			}
		})
	}
}

func TestDisposableScheduleWorkOldResultCannotReleaseNewGeneration(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	scheduleConfirm(t, f, c)
	var oldResult string
	if err := f.owner.QueryRow(f.ctx, "SELECT result_id FROM app.classes WHERE id=$1", c.OperationID).Scan(&oldResult); err != nil {
		t.Fatal(err)
	}
	change := f.change(f.start.Add(4 * time.Hour))
	change.Kind, change.ClassID, change.ExpectedRevision = "reschedule", c.OperationID, 1
	if _, err := f.store.ScheduleChange(f.ctx, f.session, change); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.pool.Exec(f.ctx, "UPDATE app.schedule_reservations SET released_by=$2 WHERE request_id=$1", change.OperationID, oldResult); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.LoadScheduleWork(f.ctx, change.OperationID); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("old result released new work: %v", err)
	}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, f.change(change.Proposal.StartsAt)); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("old result released calendar: %v", err)
	}
}

func scheduleMeeting(t *testing.T, f scheduleFixture, w scheduling.Work) scheduling.Result {
	t.Helper()
	no := false
	approval := 1
	cloud := "cloud"
	now := scheduleNow(t, f.liveTestFixture)
	alternatives := []string{}
	seen := map[string]bool{w.ProviderOwnerID: true}
	for _, person := range []struct{ id, email string }{{w.ProviderInstructorID, w.ProviderInstructorEmail}, {w.ProviderSubstituteID, w.ProviderSubstituteEmail}} {
		if person.id != "" && !seen[person.id] {
			alternatives = append(alternatives, person.email)
			seen[person.id] = true
		}
	}
	id := w.ProviderMeetingID
	if id == "" {
		id = "123456789"
	}
	return scheduling.Result{Outcome: "scheduled", ObservedAt: now, Meeting: live.MeetingSnapshot{ID: id, OwnerID: w.ProviderOwnerID, Topic: w.Proposal.Title, Correlation: w.CorrelationID, Status: "waiting", Timezone: "UTC", Type: 2, StartsAt: w.Proposal.StartsAt, DurationMinutes: int(w.Proposal.EndsAt.Sub(w.Proposal.StartsAt) / time.Minute), ObservedAt: now, Settings: live.MeetingSettings{UsePMI: &no, JoinBeforeHost: &no, ApprovalType: &approval, AutoRecording: &cloud, AlternativeHosts: alternatives, RegistrantNotifications: &no, RegistrantConfirmation: &no, AlternativeHostNotifications: &no}}}
}
func TestDisposableScheduleWorkDispatchAndResult(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadScheduleWork(f.ctx, c.OperationID)
	if err != nil || w.OperationID != c.OperationID || w.MutationOperationID != c.OperationID || w.ClassID != c.OperationID || w.ClassRevision != 1 || w.ProviderInstructorEmail != "instructor-main@example.test" || w.Dispatched || w.Reconciliation || w.CorrelationID == "" {
		t.Fatalf("frozen work: %+v %v", w, err)
	}
	pending, err := f.store.PendingScheduleWork(f.ctx, 100)
	if err != nil || pending == nil || len(pending) != 1 {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	result := scheduleMeeting(t, f, w)
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, result); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("result before dispatch: %v", err)
	}
	claimed, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID)
	if err != nil || !dispatch || !claimed.Dispatched {
		t.Fatalf("first claim: %+v %v %v", claimed, dispatch, err)
	}
	if _, again, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID); err != nil || again {
		t.Fatalf("repeat mutation permission: %v %v", again, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, result); err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, result); err != nil {
		t.Fatalf("same result replay: %v", err)
	}
	changed := result
	changed.Meeting.ID = "987654321"
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, changed); err == nil {
		t.Fatal("changed first meeting identity")
	}
	view, err := f.store.StaffClass(f.ctx, f.session, c.OperationID)
	if err != nil || view.State != scheduling.Scheduled || view.Revision != 1 {
		t.Fatalf("scheduled class: %+v %v", view, err)
	}
	pending, err = f.store.PendingScheduleWork(f.ctx, 100)
	if err != nil || pending == nil || len(pending) != 0 {
		t.Fatalf("terminal work redispatched: %+v %v", pending, err)
	}
}
func TestDisposableScheduleWorkUnknownAndReconcile(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	original, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID)
	if err != nil || !dispatch {
		t.Fatal(dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, scheduling.Result{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: scheduleNow(t, f.liveTestFixture)}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, f.change(f.start)); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("unknown claims released: %v", err)
	}
	reconcile := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: c.OperationID, ExpectedRevision: 1, Reason: "Explicit provider reconciliation"}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, reconcile); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadScheduleWork(f.ctx, reconcile.OperationID)
	if err != nil || !w.Reconciliation || !w.Dispatched || w.MutationOperationID != c.OperationID || w.Kind != "create" || w.CorrelationID != original.CorrelationID || w.ClassRevision != 2 {
		t.Fatalf("reconciliation generation: %+v %v", w, err)
	}
	if _, err = f.store.LoadScheduleWork(f.ctx, c.OperationID); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("old generation loaded: %v", err)
	}
	if _, dispatch, err = f.store.ClaimScheduleDispatch(f.ctx, reconcile.OperationID); err != nil || dispatch {
		t.Fatalf("reconciliation mutates provider: %v %v", dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, reconcile.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
}
func TestDisposableScheduleWorkClaimReceiptLoss(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	f.journal.fail = "applied"
	if _, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID); !errors.Is(err, checkout.ErrPending) || dispatch {
		t.Fatalf("unconfirmed dispatch permission: %v %v", dispatch, err)
	}
	f.journal.fail = ""
	if _, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID); err != nil || dispatch {
		t.Fatalf("applied recovery redispatch: %v %v", dispatch, err)
	}
}
func TestScheduleWorkValidationWithoutDatabase(t *testing.T) {
	s := &LiveStore{}
	if _, err := s.LoadScheduleWork(context.Background(), "bad"); !errors.Is(err, live.ErrValidation) {
		t.Fatal(err)
	}
	if _, _, err := s.ClaimScheduleDispatch(context.Background(), "bad"); !errors.Is(err, live.ErrValidation) {
		t.Fatal(err)
	}
	if err := s.RecordScheduleResult(context.Background(), "bad", scheduling.Result{}); !errors.Is(err, live.ErrValidation) {
		t.Fatal(err)
	}
}

func scheduleConfirm(t *testing.T, f scheduleFixture, c scheduling.Change) scheduling.Work {
	t.Helper()
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	w, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, c.OperationID)
	if err != nil || !dispatch {
		t.Fatalf("dispatch: %v %v", dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, c.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	return w
}
func TestDisposableScheduleWorkRescheduleClaims(t *testing.T) {
	f := newScheduleFixture(t)
	original := f.change(f.start)
	scheduleConfirm(t, f, original)
	update := f.change(f.start.Add(4 * time.Hour))
	update.Kind = "reschedule"
	update.ClassID = original.OperationID
	update.ExpectedRevision = 1
	if _, err := f.store.ScheduleChange(f.ctx, f.session, update); err != nil {
		t.Fatal(err)
	}
	w, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, update.OperationID)
	if err != nil || !dispatch || w.ProviderMeetingID == "" {
		t.Fatalf("update dispatch: %+v %v %v", w, dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, update.OperationID, scheduling.Result{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: scheduleNow(t, f.liveTestFixture)}); err != nil {
		t.Fatal(err)
	}
	for _, start := range []time.Time{f.start, update.Proposal.StartsAt} {
		if _, err = f.store.ScheduleChange(f.ctx, f.session, f.change(start)); !errors.Is(err, live.ErrConflict) {
			t.Fatalf("unknown update released %v: %v", start, err)
		}
	}
	reconcile := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: original.OperationID, ExpectedRevision: 2, Reason: "Resolve uncertain reschedule"}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, reconcile); err != nil {
		t.Fatal(err)
	}
	recovered, err := f.store.LoadScheduleWork(f.ctx, reconcile.OperationID)
	if err != nil || recovered.MutationOperationID != update.OperationID || recovered.CorrelationID != w.CorrelationID || recovered.ProviderOwnerID != w.ProviderOwnerID {
		t.Fatalf("frozen reschedule recovery: %+v %v", recovered, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, reconcile.OperationID, scheduleMeeting(t, f, recovered)); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, f.change(f.start)); err != nil {
		t.Fatalf("confirmed update retained old interval: %v", err)
	}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, f.change(update.Proposal.StartsAt)); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("confirmed update lost new interval: %v", err)
	}
}
func TestDisposableScheduleWorkCancelAndReplace(t *testing.T) {
	f := newScheduleFixture(t)
	original := f.change(f.start)
	scheduleConfirm(t, f, original)
	cancel := scheduling.Change{OperationID: uuid.NewString(), Kind: "cancel", ClassID: original.OperationID, ExpectedRevision: 1, Reason: "Cancel local scheduled class"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, cancel); err != nil {
		t.Fatal(err)
	}
	w, dispatch, err := f.store.ClaimScheduleDispatch(f.ctx, cancel.OperationID)
	if err != nil || !dispatch {
		t.Fatal(dispatch, err)
	}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, f.change(f.start)); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("cancel intent released reservations: %v", err)
	}
	observed := scheduleNow(t, f.liveTestFixture)
	result := scheduling.Result{Outcome: "canceled", ReasonCode: "provider_absent", ObservedAt: observed, Meeting: live.MeetingSnapshot{ID: w.ProviderMeetingID, OwnerID: w.ProviderOwnerID, Status: "absent", ObservedAt: observed}}
	if err = f.store.RecordScheduleResult(f.ctx, cancel.OperationID, result); err != nil {
		t.Fatal(err)
	}
	replacement := f.change(f.start.Add(3 * time.Hour))
	replacement.Kind = "replace"
	replacement.ClassID = original.OperationID
	replacement.ExpectedRevision = 2
	op, err := f.store.ScheduleChange(f.ctx, f.session, replacement)
	if err != nil || op.ResourceID == nil || *op.ResourceID != replacement.OperationID {
		t.Fatalf("replacement resource: %+v %v", op, err)
	}
	old, err := f.store.StaffClass(f.ctx, f.session, original.OperationID)
	if err != nil || old.State != scheduling.Canceled || old.Revision != 3 {
		t.Fatalf("old class before replacement result: %+v %v", old, err)
	}
	w, dispatch, err = f.store.ClaimScheduleDispatch(f.ctx, replacement.OperationID)
	if err != nil || !dispatch {
		t.Fatal(dispatch, err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, replacement.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	old, err = f.store.StaffClass(f.ctx, f.session, original.OperationID)
	if err != nil || old.State != scheduling.Replaced || old.ReplacementID == nil || *old.ReplacementID != replacement.OperationID {
		t.Fatalf("replacement link: %+v %v", old, err)
	}
	current, err := f.store.StaffClass(f.ctx, f.session, replacement.OperationID)
	if err != nil || current.ReplacesID == nil || *current.ReplacesID != original.OperationID || current.Revision != 1 {
		t.Fatalf("replacement source link: %+v %v", current, err)
	}
}
func TestScheduleResultRefusesLateReleaseAndForeignEvidence(t *testing.T) {
	start := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	w := scheduling.Work{Kind: "cancel", ProviderMeetingID: "123", ProviderOwnerID: "owner", Proposal: scheduling.Proposal{StartsAt: start, EndsAt: start.Add(time.Hour)}}
	boundary := start.Add(-scheduling.PrepareWindow)
	r := scheduling.Result{Outcome: "canceled", ReasonCode: "provider_absent", ObservedAt: boundary, Meeting: live.MeetingSnapshot{ID: "123", OwnerID: "owner", Status: "absent", ObservedAt: boundary}}
	if err := validateScheduleResult(w, r, boundary); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("release at preparation boundary: %v", err)
	}
	r.ObservedAt = boundary.Add(-time.Second)
	r.Meeting.ObservedAt = r.ObservedAt
	if err := validateScheduleResult(w, r, r.ObservedAt); err != nil {
		t.Fatalf("strictly earlier cancellation: %v", err)
	}
	r.Outcome = "unknown"
	r.ReasonCode = "readback_mismatch"
	if err := validateScheduleResult(w, r, r.ObservedAt); !errors.Is(err, live.ErrValidation) {
		t.Fatalf("foreign uncertainty snapshot retained: %v", err)
	}
}
