package db

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestLiveViewsInputBoundary(t *testing.T) {
	r := NewLiveRepository(nil)
	for _, call := range []func() error{
		func() error { _, e := r.Class(nil, identity.Session{}, uuid.NewString()); return e },
		func() error { _, e := r.StaffClass(context.Background(), identity.Session{}, "bad"); return e },
		func() error {
			_, e := r.Classes(context.Background(), identity.Session{}, scheduling.ClassFilter{})
			return e
		},
		func() error {
			_, e := r.StaffClasses(context.Background(), identity.Session{}, scheduling.ClassFilter{Limit: 101})
			return e
		},
		func() error {
			_, e := r.Classes(context.Background(), identity.Session{}, scheduling.ClassFilter{Limit: 1, Cursor: uuid.Nil.String()})
			return e
		},
		func() error {
			_, e := r.Classes(context.Background(), identity.Session{}, scheduling.ClassFilter{Limit: 1, From: time.Now()})
			return e
		},
	} {
		if err := call(); !errors.Is(err, live.ErrValidation) {
			t.Fatal("invalid input reached storage", err)
		}
	}
	if _, err := r.Class(context.Background(), identity.Session{}, uuid.NewString()); !errors.Is(err, live.ErrUnavailable) {
		t.Fatal("missing dependency", err)
	}
}

func TestDisposableLiveViewsListScopeAndCursor(t *testing.T) {
	f := newScheduleFixture(t)
	f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{MerchantContext: "local"})
	f.assign(t, f.instructor, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
	ids := []string{}
	for i := range 3 {
		c := f.change(f.start.Add(time.Duration(i) * 2 * time.Hour))
		scheduleConfirm(t, f, c)
		ids = append(ids, c.OperationID)
	}
	sort.Strings(ids)
	r := NewLiveRepository(f.store)
	actor := eventSession(t, f, f.instructor)
	filter := scheduling.ClassFilter{BatchID: f.batch, Limit: 1}
	for i, id := range ids {
		page, err := r.Classes(f.ctx, actor, filter)
		if err != nil || len(page.Classes) != 1 || page.Classes[0].ID != id || page.Classes[0].Capacity.EntitledStudents == nil || *page.Classes[0].Capacity.EntitledStudents != 0 {
			t.Fatal("sorted scoped cursor", page, err)
		}
		if i < 2 {
			if page.NextCursor == nil || *page.NextCursor != id {
				t.Fatal("cursor did not identify last authorized row", page.NextCursor)
			}
			filter.Cursor = *page.NextCursor
		} else if page.NextCursor != nil {
			t.Fatal("terminal cursor", page.NextCursor)
		}
	}
	page, err := r.Classes(f.ctx, actor, scheduling.ClassFilter{Limit: 20, From: f.start.Add(time.Hour), To: f.start.Add(2 * time.Hour)})
	if err != nil || page.Classes == nil || len(page.Classes) != 0 {
		t.Fatal("exclusive overlap edges", page, err)
	}
	other := scheduleAccount(t, f.liveTestFixture, "instructor")
	f.assign(t, other, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
	page, err = r.Classes(f.ctx, eventSession(t, f, other), scheduling.ClassFilter{Limit: 20})
	if err != nil || page.Classes == nil || len(page.Classes) != 0 || page.NextCursor != nil {
		t.Fatal("batch assignment alone revealed another teacher's classes", page, err)
	}
}

func TestDisposableLiveViewsCurrentAuthorityAfterWait(t *testing.T) {
	for _, expiry := range []string{"current", "session", "security", "assignment"} {
		t.Run(expiry, func(t *testing.T) {
			f, class, _ := eventScheduleFixture(t)
			actor := eventSession(t, f, f.instructor)
			boundary := scheduleNow(t, f.liveTestFixture).Add(time.Second)
			if expiry == "session" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", actor.ID, boundary); err != nil {
					t.Fatal(err)
				}
			}
			if expiry == "security" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", actor.Key.Issuer, actor.Key.Subject, boundary.Add(-5*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			if expiry == "assignment" {
				course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, assignment := range course.Assignments {
					if assignment.AccountID != f.instructor {
						continue
					}
					current, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_revoke", CourseID: f.course, AssignmentID: assignment.ID, ExpectedRevision: current.Revision, Reason: "Replace bounded current assignment"}); err != nil {
						t.Fatal(err)
					}
				}
				boundary = scheduleNow(t, f.liveTestFixture).Add(2 * time.Second)
				f.assign(t, f.instructor, boundary.Add(-time.Minute), boundary)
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
			if err = scheduleLocks(f.ctx, tx, "class:"+class); err != nil {
				t.Fatal(err)
			}
			type result struct {
				class scheduling.Class
				err   error
			}
			ctx, cancel := context.WithCancel(f.ctx)
			done := make(chan result, 1)
			joined := false
			defer func() {
				cancel()
				_ = tx.Rollback(f.ctx)
				if !joined {
					<-done
				}
			}()
			go func() { c, e := NewLiveRepository(f.store).Class(ctx, actor, class); done <- result{c, e} }()
			deadline := time.Now().Add(3 * time.Second)
			for {
				var waiting bool
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND $1=ANY(pg_blocking_pids(pid)))", locker.PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case got := <-done:
					joined = true
					t.Fatal("view did not reach observed lock wait", got.err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("view lock not reached")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if expiry != "current" {
				for time.Now().Before(boundary.Add(10 * time.Millisecond)) {
					time.Sleep(5 * time.Millisecond)
				}
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			got := <-done
			joined = true
			if expiry != "current" {
				want := identity.ErrSessionStale
				if expiry == "security" {
					want = identity.ErrSecurityUnavailable
				}
				if expiry == "assignment" {
					want = live.ErrNotFound
				}
				if !errors.Is(got.err, want) || got.class.ID != "" {
					t.Fatal("expired current authority returned metadata", got)
				}
			} else if got.err != nil || got.class.ID != class {
				t.Fatal("current positive after wait", got)
			}
		})
	}
}

func TestDisposableLiveViewsCurrentAfterCapacityWait(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "expired"}[expired], func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			c := f.change(f.start.Add(2 * time.Hour))
			scheduleConfirm(t, f.scheduleFixture, c)
			boundary := scheduleNow(t, f.liveTestFixture).Add(2 * time.Second)
			if expired {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", f.session.ID, boundary); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, "SELECT order_id FROM app.purchase_enrollments WHERE order_id=$1 FOR UPDATE", o.Order.ID); err != nil {
				t.Fatal(err)
			}
			type result struct {
				class scheduling.Class
				err   error
			}
			ctx, cancel := context.WithCancel(f.ctx)
			done := make(chan result, 1)
			joined := false
			defer func() {
				cancel()
				_ = tx.Rollback(f.ctx)
				if !joined {
					<-done
				}
			}()
			go func() {
				v, e := NewLiveRepository(f.store).Class(ctx, f.session, c.OperationID)
				done <- result{v, e}
			}()
			deadline := time.Now().Add(time.Second)
			for {
				var waiting bool
				if err = tx.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("capacity row wait not reached")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if expired {
				for scheduleNow(t, f.liveTestFixture).Before(boundary) {
					time.Sleep(5 * time.Millisecond)
				}
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			got := <-done
			joined = true
			if expired {
				if !errors.Is(got.err, identity.ErrSessionStale) || got.class.ID != "" {
					t.Fatal("expired authority survived cohort wait", got)
				}
			} else if got.err != nil || got.class.ID != c.OperationID || got.class.Capacity.EntitledStudents == nil || *got.class.Capacity.EntitledStudents != 1 {
				t.Fatal("current capacity after observed wait", got)
			}
		})
	}
}

func TestDisposableLiveViewsActualEvidence(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	r := NewLiveRepository(f.store)
	instructor := eventSession(t, f, f.instructor)
	admin := scheduleSession(t, f, "admin")
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	read := func(session identity.Session) scheduling.Class {
		t.Helper()
		c, err := r.Class(f.ctx, session, class)
		if err != nil {
			t.Fatal("current metadata", err)
		}
		if c.ID != class || c.State != scheduling.Scheduled || c.Capacity.EntitledStudents == nil || *c.Capacity.EntitledStudents != 0 || c.Blockers == nil {
			t.Fatalf("metadata: %+v", c)
		}
		return c
	}
	before := read(instructor)
	if !before.AllowedActions.Start || before.AllowedActions.Teach || before.ActualStartedAt != nil {
		t.Fatal("pre-event actions", before.AllowedActions)
	}
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err := service.Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Local teaching evidence"}); err != nil {
		t.Fatal(err)
	}
	recordedAt := scheduleNow(t, f.liveTestFixture).Truncate(time.Millisecond)
	id, _, _ = eventIngest(t, f.liveTestFixture, inbox, "recording.started", recordedAt, eventObject(start))
	if err := service.Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []identity.Session{f.session, instructor, admin} {
		c := read(actor)
		if c.ActualStartedAt == nil || !c.ActualStartedAt.Equal(start) || c.ActualEndedAt != nil || c.TeachingState != "teaching" || c.RecordingStatus != "recording" || c.RecordingEvidenceAt == nil || !c.RecordingEvidenceAt.Equal(recordedAt) {
			t.Fatalf("event projection: %+v", c)
		}
		if actor.ID == admin.ID {
			if c.AllowedActions != (scheduling.Actions{}) {
				t.Fatal("admin actions", c.AllowedActions)
			}
		} else if !c.AllowedActions.Teach || !c.AllowedActions.Start || c.AllowedActions.Join {
			t.Fatal("staff live actions", c.AllowedActions)
		}
	}
	change := scheduling.Change{OperationID: uuid.NewString(), ClassID: class, Kind: "reconcile", ExpectedRevision: 1, Reason: "Confirm same provider schedule"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, change); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadScheduleWork(f.ctx, change.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, change.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	endedAt := scheduleNow(t, f.liveTestFixture).Truncate(time.Millisecond)
	object := eventObject(start)
	object["end_time"] = endedAt.Format(time.RFC3339Nano)
	id, _, _ = eventIngest(t, f.liveTestFixture, inbox, "meeting.ended", endedAt, object)
	if err = service.Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	c := read(instructor)
	if c.Revision != 2 || c.ActualEndedAt == nil || !c.ActualEndedAt.Equal(endedAt) || c.TeachingState != "ended" || c.AllowedActions.Join || c.AllowedActions.Start || c.AllowedActions.Teach {
		t.Fatalf("same-meeting historical end: %+v", c)
	}
}

func TestDisposableLiveViewsMetadataOutsideAdmission(t *testing.T) {
	f := newScheduleFixture(t)
	f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{MerchantContext: "local"})
	f.assign(t, f.instructor, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
	sub := scheduleAccount(t, f.liveTestFixture, "instructor")
	scheduleReadyHost(t, f.liveTestFixture, sub, "view-substitute")
	f.assign(t, sub, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
	c := f.change(f.start)
	c.Proposal.SubstituteID = &sub
	scheduleConfirm(t, f, c)
	r := NewLiveRepository(f.store)
	for _, id := range []string{f.instructor, sub} {
		session := eventSession(t, f, id)
		got, err := r.Class(f.ctx, session, c.OperationID)
		if err != nil || got.ID != c.OperationID || got.AllowedActions != (scheduling.Actions{}) {
			t.Fatal("outside entry window metadata", got, err)
		}
	}
	foreign := eventSession(t, f, scheduleAccount(t, f.liveTestFixture, "instructor"))
	if got, err := r.Class(f.ctx, foreign, c.OperationID); !errors.Is(err, live.ErrNotFound) || got.ID != "" {
		t.Fatal("unassigned metadata", got, err)
	}
	if _, err := r.StaffClass(f.ctx, eventSession(t, f, f.instructor), c.OperationID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("instructor platform read", err)
	}
	// A provider result can hold a schedule without revoking current assignment visibility.
	reconcile := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: c.OperationID, ExpectedRevision: 1, Reason: "Review provider state"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, reconcile); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordScheduleResult(f.ctx, reconcile.OperationID, scheduling.Result{Outcome: "held", ReasonCode: "provider_active", ObservedAt: scheduleNow(t, f.liveTestFixture)}); err != nil {
		t.Fatal(err)
	}
	got, err := r.Class(f.ctx, eventSession(t, f, sub), c.OperationID)
	if err != nil || got.State != scheduling.Held || got.AllowedActions != (scheduling.Actions{}) {
		t.Fatal("held schedule visibility", got, err)
	}
}

func TestDisposableLiveViewsStaffRecovery(t *testing.T) {
	for _, unavailable := range []string{"live", "finance", "missing_finance"} {
		t.Run(unavailable, func(t *testing.T) {
			f := newScheduleFixture(t)
			journal := &liveTestJournal{records: map[string]string{}}
			f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, journal, PaymentOptions{MerchantContext: "local"})
			c := f.change(f.start)
			scheduleConfirm(t, f, c)
			switch unavailable {
			case "live":
				delete(f.journal.records, c.OperationID+"applied")
			case "finance":
				journal.records["unexpected"] = "synthetic"
			case "missing_finance":
				f.store.payments = nil
			}
			r := NewLiveRepository(f.store)
			for _, actor := range []identity.Session{f.session, scheduleSession(t, f, "admin")} {
				got, err := r.StaffClass(f.ctx, actor, c.OperationID)
				if err != nil || got.ID != c.OperationID || got.AllowedActions != (scheduling.Actions{}) || got.Capacity.EntitledStudents != nil {
					t.Fatal("staff recovery metadata", got, err)
				}
				found := false
				for _, b := range got.Blockers {
					found = found || b == "recovery_required"
				}
				if !found {
					t.Fatal("missing recovery blocker")
				}
				page, err := r.Classes(f.ctx, actor, scheduling.ClassFilter{Limit: 20})
				if err != nil || len(page.Classes) != 1 || !reflect.DeepEqual(page.Classes[0].AllowedActions, scheduling.Actions{}) {
					t.Fatal("ordinary staff recovery", page, err)
				}
			}
		})
	}
}
