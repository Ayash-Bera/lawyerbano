package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/google/uuid"
)

func teachingStore(f scheduleFixture) *TeachingStore {
	return NewTeachingStore(f.store.pool, f.store.accounts, f.store.payments, f.journal)
}
func teachingBatchAssignment(t *testing.T, f scheduleFixture, instructor string, end *time.Time) string {
	t.Helper()
	c, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	_, err = f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: id, Kind: "assignment_create", CourseID: f.course, ExpectedRevision: c.Revision, Reason: "Synthetic teaching assignment", Assignment: catalog.InstructorAssignment{AccountID: instructor, Scope: models.Scope{Kind: "batch", ID: f.batch}, StartsAt: scheduleNow(t, f.liveTestFixture).Add(-time.Hour), ExpiresAt: end}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTeachingInputBoundary(t *testing.T) {
	s := NewTeachingStore(nil, nil, nil, nil)
	if _, err := s.Batches(context.Background(), identity.Session{}, teaching.Query{}); !errors.Is(err, teaching.ErrValidation) {
		t.Fatal(err)
	}
	if _, err := s.BatchRoster(context.Background(), identity.Session{}, "bad", teaching.Query{Limit: 20}); !errors.Is(err, teaching.ErrValidation) {
		t.Fatal(err)
	}
	if _, err := s.ClassRoster(context.Background(), identity.Session{}, uuid.NewString(), "", teaching.Query{Limit: 20}); !errors.Is(err, teaching.ErrValidation) {
		t.Fatal(err)
	}
	if _, err := s.Batches(context.Background(), identity.Session{}, teaching.Query{Limit: 20}); !errors.Is(err, teaching.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestDisposableTeachingScopeAndPagination(t *testing.T) {
	f := newCapacityFixture(t)
	s := teachingStore(f.scheduleFixture)
	actor := eventSession(t, f.scheduleFixture, f.instructor)
	q := teaching.Query{Limit: 1}
	if page, err := s.Batches(f.ctx, actor, q); err != nil || len(page.Items) != 0 {
		t.Fatal("course assignment promoted to batch", page, err)
	}
	if page, err := s.BatchRoster(f.ctx, actor, f.batch, q); !errors.Is(err, teaching.ErrNotFound) || len(page.Items) != 0 {
		t.Fatal("course-only roster", page, err)
	}
	teachingBatchAssignment(t, f.scheduleFixture, f.instructor, nil)
	students := []identity.Session{f.student, scheduleSession(t, f.scheduleFixture, "student"), scheduleSession(t, f.scheduleFixture, "student")}
	want := []string{}
	for _, student := range students {
		f.purchase(t, student)
		want = append(want, student.Account.ID)
	}
	sort.Strings(want)
	var got []string
	for i := 0; i < 3; i++ {
		page, err := s.BatchRoster(f.ctx, actor, f.batch, q)
		if err != nil || len(page.Items) != 1 {
			t.Fatal("page", page, err)
		}
		got = append(got, page.Items[0].AccountID)
		raw, _ := json.Marshal(page)
		for _, field := range []string{"email", "phone", "grade", "payment", "order_id"} {
			if strings.Contains(string(raw), field) {
				t.Fatal("excess roster data", string(raw))
			}
		}
		if i < 2 {
			if page.NextCursor == nil || *page.NextCursor != page.Items[0].AccountID {
				t.Fatal("cursor", page)
			}
			q.After = *page.NextCursor
		} else if page.NextCursor != nil {
			t.Fatal("terminal cursor", page)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("stable order", got, want)
	}
	q = teaching.Query{Limit: 20}
	if page, err := s.Batches(f.ctx, actor, q); err != nil || len(page.Items) != 1 || page.Items[0].ID != f.batch {
		t.Fatal("assigned overview", page, err)
	}
	for _, staff := range []identity.Session{f.session, scheduleSession(t, f.scheduleFixture, "admin")} {
		if page, err := s.BatchRoster(f.ctx, staff, f.batch, q); err != nil || len(page.Items) != 3 {
			t.Fatal("staff read", page, err)
		}
	}
	outsider := scheduleSession(t, f.scheduleFixture, "instructor")
	if page, err := s.BatchRoster(f.ctx, outsider, f.batch, q); !errors.Is(err, teaching.ErrNotFound) || len(page.Items) != 0 {
		t.Fatal("foreign batch", page, err)
	}
	if _, err := s.BatchRoster(f.ctx, actor, uuid.NewString(), q); !errors.Is(err, teaching.ErrNotFound) {
		t.Fatal("missing batch", err)
	}
	if _, err := s.BatchRoster(f.ctx, f.student, f.batch, q); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("learner viewed roster", err)
	}
	withoutLive := NewTeachingStore(f.store.pool, f.store.accounts, f.pay, nil)
	if page, err := withoutLive.BatchRoster(f.ctx, actor, f.batch, q); err != nil || len(page.Items) != 3 {
		t.Fatal("batch coupled to live provider", page, err)
	}
	if _, err := withoutLive.Classes(f.ctx, actor, q); err == nil {
		t.Fatal("class accepted absent journal")
	}
}

func TestDisposableTeachingClassSubstituteScope(t *testing.T) {
	var sub string
	f, class, _ := eventScheduleFixtureAfter(t, nil, func(f scheduleFixture, change *scheduling.Change) {
		sub = scheduleAccount(t, f.liveTestFixture, "instructor")
		scheduleReadyHost(t, f.liveTestFixture, sub, "teaching-substitute")
		f.assign(t, sub, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
		change.Proposal.SubstituteID = &sub
	})
	c, err := f.store.StaffClass(f.ctx, f.session, class)
	if err != nil || c.Revision != 1 || c.SubstituteID == nil || *c.SubstituteID != sub {
		t.Fatal("substitute fixture", err)
	}
	now := scheduleNow(t, f.liveTestFixture)
	if now.Before(c.StartsAt) || !now.Before(c.EndsAt) {
		t.Fatal("substitute fixture window is not already open")
	}
	s := teachingStore(f)
	actor := eventSession(t, f, sub)
	q := teaching.Query{Limit: 20}
	if page, err := s.Classes(f.ctx, actor, q); err != nil || len(page.Items) != 1 || page.Items[0].ID != class {
		t.Fatal("substitute overview", page, err)
	}
	if page, err := s.ClassRoster(f.ctx, actor, f.batch, class, q); err != nil || page.ClassID == nil || *page.ClassID != class || page.Items == nil {
		t.Fatal("class roster", page, err)
	}
	if page, err := s.Batches(f.ctx, actor, q); err != nil || len(page.Items) != 0 {
		t.Fatal("substitute batch overview", page, err)
	}
	if _, err := s.BatchRoster(f.ctx, actor, f.batch, q); !errors.Is(err, teaching.ErrNotFound) {
		t.Fatal("class expanded to batch", err)
	}
	if _, err := s.ClassRoster(f.ctx, actor, uuid.NewString(), class, q); !errors.Is(err, teaching.ErrNotFound) {
		t.Fatal("foreign ancestry", err)
	}
	if _, err := s.ClassRoster(f.ctx, actor, f.batch, uuid.NewString(), q); !errors.Is(err, teaching.ErrNotFound) {
		t.Fatal("foreign class", err)
	}
	outsider := scheduleSession(t, f, "instructor")
	f.assign(t, outsider.Account.ID, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
	if page, err := s.ClassRoster(f.ctx, outsider, f.batch, class, q); !errors.Is(err, teaching.ErrNotFound) || len(page.Items) != 0 {
		t.Fatal("unassigned teacher", page, err)
	}
}

func TestDisposableTeachingSubstituteBeforeWindow(t *testing.T) {
	f, class := accessPermitFixture(t, true)
	s := teachingStore(f)
	c, err := f.store.StaffClass(f.ctx, f.session, class)
	if err != nil || c.SubstituteID == nil {
		t.Fatal("substitute fixture", err)
	}
	actor := eventSession(t, f, *c.SubstituteID)
	q := teaching.Query{Limit: 20}
	if _, err := s.ClassRoster(f.ctx, f.session, f.batch, class, q); err != nil {
		t.Fatal("staff positive", err)
	}
	if page, err := s.ClassRoster(f.ctx, actor, f.batch, class, q); !errors.Is(err, teaching.ErrNotFound) || len(page.Items) != 0 {
		t.Fatal("future substitute", page, err)
	}
	if page, err := s.Classes(f.ctx, actor, q); err != nil || len(page.Items) != 0 {
		t.Fatal("future overview", page, err)
	}
}

func TestDisposableTeachingCorruptPurchaseAndAssignment(t *testing.T) {
	for _, tamper := range []string{"assignment", "purchase", "history"} {
		t.Run(tamper, func(t *testing.T) {
			f := newCapacityFixture(t)
			s := teachingStore(f.scheduleFixture)
			actor := eventSession(t, f.scheduleFixture, f.instructor)
			assignment := teachingBatchAssignment(t, f.scheduleFixture, f.instructor, nil)
			o := f.purchase(t, f.student)
			q := teaching.Query{Limit: 20}
			if _, err := s.BatchRoster(f.ctx, actor, f.batch, q); err != nil {
				t.Fatal("positive", err)
			}
			var err error
			switch tamper {
			case "assignment":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET starts_at=starts_at-interval '1 second' WHERE id=$1", assignment)
			case "purchase":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET payment_id='foreign-payment' WHERE order_id=$1", o.Order.ID)
			case "history":
				f.evidence.mu.Lock()
				f.evidence.records["foreignintent"] = "{}"
				f.evidence.mu.Unlock()
			}
			if err != nil {
				t.Fatal(err)
			}
			if page, err := s.BatchRoster(f.ctx, actor, f.batch, q); err == nil || len(page.Items) != 0 {
				t.Fatal("unproved roster returned", page, err)
			}
		})
	}
}

func TestDisposableTeachingFinalAuthorityAfterRosterWait(t *testing.T) {
	for _, expiry := range []string{"current", "assignment", "session", "security", "enrollment"} {
		t.Run(expiry, func(t *testing.T) {
			f := newCapacityFixture(t)
			s := teachingStore(f.scheduleFixture)
			actor := eventSession(t, f.scheduleFixture, f.instructor)
			o := f.purchase(t, f.student)
			boundary := scheduleNow(t, f.liveTestFixture).Add(2 * time.Second)
			var end *time.Time
			if expiry == "assignment" {
				end = &boundary
			}
			teachingBatchAssignment(t, f.scheduleFixture, f.instructor, end)
			if expiry == "session" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", actor.ID, boundary); err != nil {
					t.Fatal(err)
				}
			}
			if expiry == "enrollment" {
				f.historicalPurchase(t, o.Order.ID, boundary.AddDate(-5, 0, 0))
			}
			if expiry == "security" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=$2 WHERE subject=$1", actor.Key.Subject, boundary.Add(-identity.SecurityFreshness)); err != nil {
					t.Fatal(err)
				}
			}
			q := teaching.Query{Limit: 20}
			if page, err := s.BatchRoster(f.ctx, actor, f.batch, q); err != nil || len(page.Items) != 1 {
				t.Fatal("positive before wait", page, err)
			}
			lock, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(f.ctx)
			if _, err = lock.Exec(f.ctx, "SELECT id FROM app.checkout_orders WHERE id=$1 FOR UPDATE", o.Order.ID); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			type result struct {
				page teaching.RosterPage
				err  error
			}
			done := make(chan result, 1)
			joined := false
			defer func() {
				cancel()
				_ = lock.Rollback(f.ctx)
				if !joined {
					<-done
				}
			}()
			go func() { page, err := s.BatchRoster(ctx, actor, f.batch, q); done <- result{page, err} }()
			deadline := time.Now().Add(time.Second)
			for {
				var waiting bool
				if err = lock.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case got := <-done:
					joined = true
					t.Fatal("request never waited", got.err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("no observed row wait")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if expiry != "current" {
				for time.Now().Before(boundary.Add(10 * time.Millisecond)) {
					time.Sleep(5 * time.Millisecond)
				}
			}
			if err = lock.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			got := <-done
			joined = true
			if expiry == "current" {
				if got.err != nil || len(got.page.Items) != 1 {
					t.Fatal("current positive after wait", got)
				}
			} else if got.err == nil || len(got.page.Items) != 0 {
				t.Fatal("expired authority returned roster", got)
			}
		})
	}
}

func TestDisposableTeachingRevocationDuringProof(t *testing.T) {
	f := newCapacityFixture(t)
	s := teachingStore(f.scheduleFixture)
	actor := eventSession(t, f.scheduleFixture, f.instructor)
	assignment := teachingBatchAssignment(t, f.scheduleFixture, f.instructor, nil)
	f.purchase(t, f.student)
	q := teaching.Query{Limit: 20}
	if _, err := s.BatchRoster(f.ctx, actor, f.batch, q); err != nil {
		t.Fatal(err)
	}
	f.evidence.verify = func() {
		f.evidence.mu.Lock()
		f.evidence.verify = nil
		f.evidence.mu.Unlock()
		course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
		if err != nil {
			t.Error(err)
			return
		}
		_, err = f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_revoke", CourseID: f.course, AssignmentID: assignment, ExpectedRevision: course.Revision, Reason: "Revoke during proof wait"})
		if err != nil {
			t.Error(err)
		}
	}
	if page, err := s.BatchRoster(f.ctx, actor, f.batch, q); err == nil || len(page.Items) != 0 {
		t.Fatal("revoked stale proof returned data", page, err)
	}
	if _, err := s.BatchRoster(f.ctx, actor, f.batch, q); !errors.Is(err, teaching.ErrNotFound) {
		t.Fatal("revoked final scope", err)
	}
}
