package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
)

type scheduleFixture struct {
	liveTestFixture
	course, batch, host, instructor string
	start                           time.Time
}

func scheduleAccount(t *testing.T, f liveTestFixture, role string) string {
	t.Helper()
	id := uuid.NewString()
	subject := "local|" + id
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.accounts(id,provider_issuer,provider_subject,role,email,email_verified,name,phone) VALUES($1,$2,$3,$4,$5,true,'Local staff','+919876543210')", id, f.session.Key.Issuer, subject, role, id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.authorization_anchors(account_id) VALUES($1)", id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.identity_security(issuer,subject,exists_at_provider,checked_at) VALUES($1,$2,true,clock_timestamp())", f.session.Key.Issuer, subject); err != nil {
		t.Fatal(err)
	}
	return id
}
func newScheduleFixture(t *testing.T) scheduleFixture {
	t.Helper()
	f := newLiveTestFixture(t)
	out := scheduleFixture{liveTestFixture: f, start: scheduleNow(t, f).Truncate(time.Minute).Add(2 * time.Hour)}
	out.host, _ = scheduleReadyHost(t, f, f.session.Account.ID, "owner-main")
	out.instructor = scheduleAccount(t, f, "instructor")
	scheduleReadyHost(t, f, out.instructor, "instructor-main")
	c, err := f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "course_create", Reason: "Local scheduling fixture", Course: catalog.StaffCourse{Slug: "schedule-" + uuid.NewString(), Title: "Local course", Summary: "Local course summary", Description: "Local course description", ContentApprovalRef: "synthetic-approval"}})
	if err != nil {
		t.Fatal(err)
	}
	out.course = c.ResourceID
	course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, out.course, false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "batch_create", CourseID: out.course, ExpectedRevision: course.Revision, Reason: "Local batch fixture", Batch: catalog.StaffBatch{Title: "Local batch", StartsAt: out.start, SalesOpenAt: out.start.Add(-time.Hour), SalesCloseAt: out.start.Add(time.Hour), ScheduleDisclosure: "Synthetic timetable", ScheduleApprovalRef: "synthetic-approval"}})
	if err != nil {
		t.Fatal(err)
	}
	out.batch = b.ResourceID
	out.assign(t, out.instructor, out.start.Add(-time.Hour), out.start.Add(24*time.Hour))
	return out
}
func (f scheduleFixture) assign(t *testing.T, id string, start, end time.Time) {
	t.Helper()
	course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_create", CourseID: f.course, ExpectedRevision: course.Revision, Reason: "Local instructor assignment", Assignment: catalog.InstructorAssignment{AccountID: id, Scope: models.Scope{Kind: "course", ID: f.course}, StartsAt: start, ExpiresAt: &end}})
	if err != nil {
		t.Fatal(err)
	}
}
func (f scheduleFixture) change(start time.Time) scheduling.Change {
	return scheduling.Change{OperationID: uuid.NewString(), Kind: "create", BatchID: f.batch, Reason: "Local class reservation", Proposal: scheduling.Proposal{Title: "Local class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: f.host, InstructorID: f.instructor}}
}
func TestDisposableScheduleClassBoundaries(t *testing.T) {
	f := newScheduleFixture(t)
	first := f.change(f.start)
	op, err := f.store.ScheduleChange(f.ctx, f.session, first)
	if err != nil || op.Status != "confirmed" || op.ResourceID == nil || *op.ResourceID != first.OperationID {
		t.Fatalf("create: %+v %v", op, err)
	}
	c, err := f.store.StaffClass(f.ctx, f.session, first.OperationID)
	if err != nil || c.Revision != 1 || c.State != scheduling.Provisioning || c.BatchID != f.batch || c.CourseID != f.course || c.Blockers == nil || c.Capacity.EntitledStudents != nil {
		t.Fatalf("class projection: %+v %v", c, err)
	}
	if _, err = f.store.ScheduleChange(f.ctx, f.session, first); err != nil {
		t.Fatalf("same key replay: %v", err)
	}
	overlap := f.change(first.Proposal.EndsAt.Add(scheduling.PrepareWindow - time.Minute))
	if _, err = f.store.ScheduleChange(f.ctx, f.session, overlap); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("preparation overlap: %v", err)
	}
	adjacent := f.change(first.Proposal.EndsAt.Add(scheduling.PrepareWindow))
	if _, err = f.store.ScheduleChange(f.ctx, f.session, adjacent); err != nil {
		t.Fatalf("exact adjacency: %v", err)
	}
	page, err := f.store.StaffClasses(f.ctx, f.session, scheduling.ClassFilter{BatchID: f.batch, Limit: 100})
	if err != nil || page.Classes == nil || len(page.Classes) != 2 || page.NextCursor != nil {
		t.Fatalf("class page: %+v %v", page, err)
	}
	changed := first
	changed.Proposal.Title = "Changed payload"
	if _, err = f.store.ScheduleChange(f.ctx, f.session, changed); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("same key changed payload: %v", err)
	}
}

func TestDisposableScheduleClassForeignPointers(t *testing.T) {
	t.Run("release", func(t *testing.T) {
		f := newScheduleFixture(t)
		c := f.change(f.start)
		if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.pool.Exec(f.ctx, "UPDATE app.schedule_reservations SET released_by=$1 WHERE class_id=$1", c.OperationID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.ScheduleChange(f.ctx, f.session, f.change(f.start)); !errors.Is(err, live.ErrRecovery) {
			t.Fatalf("forged release bypassed calendar: %v", err)
		}
		if _, err := f.store.ChangeHost(f.ctx, f.session, uuid.NewString(), f.host, scheduling.HostChange{ExpectedRevision: 1, AccountID: f.session.Account.ID, ProviderUserID: "forged-free", Label: "Synthetic mapping", Enabled: true, Reason: "Check release evidence"}); !errors.Is(err, live.ErrRecovery) {
			t.Fatalf("forged release changed mapping: %v", err)
		}
	})
	t.Run("head", func(t *testing.T) {
		f := newScheduleFixture(t)
		a, b := f.change(f.start), f.change(f.start.Add(3*time.Hour))
		for _, c := range []scheduling.Change{a, b} {
			if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.store.pool.Exec(f.ctx, "UPDATE app.class_heads SET operation_id=$1 WHERE class_id=$2", a.OperationID, b.OperationID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.StaffClass(f.ctx, f.session, b.OperationID); !errors.Is(err, live.ErrRecovery) {
			t.Fatalf("foreign class head accepted: %v", err)
		}
		if _, err := f.store.LoadScheduleWork(f.ctx, b.OperationID); !errors.Is(err, live.ErrRecovery) {
			t.Fatalf("foreign work head accepted: %v", err)
		}
	})
}
func TestDisposableScheduleClassSharedPerson(t *testing.T) {
	f := newScheduleFixture(t)
	first := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, first); err != nil {
		t.Fatal(err)
	}
	otherOwner := scheduleAccount(t, f.liveTestFixture, "instructor")
	otherHost, _ := scheduleReadyHost(t, f.liveTestFixture, otherOwner, "owner-second")
	samePerson := f.change(f.start)
	samePerson.Proposal.HostAccountID = otherHost
	if _, err := f.store.ScheduleChange(f.ctx, f.session, samePerson); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("shared person on different host: %v", err)
	}
	otherInstructor := scheduleAccount(t, f.liveTestFixture, "instructor")
	scheduleReadyHost(t, f.liveTestFixture, otherInstructor, "instructor-second")
	f.assign(t, otherInstructor, f.start.Add(-time.Hour), f.start.Add(24*time.Hour))
	distinct := f.change(f.start)
	distinct.Proposal.HostAccountID = otherHost
	distinct.Proposal.InstructorID = otherInstructor
	if _, err := f.store.ScheduleChange(f.ctx, f.session, distinct); err != nil {
		t.Fatalf("independent simultaneous class: %v", err)
	}
	// The second instructor also owns a provider mapping; that role cannot hide a conflict.
	crossRole := f.change(f.start)
	crossRole.Proposal.HostAccountID = otherHost
	crossRole.Proposal.InstructorID = otherOwner
	f.assign(t, otherOwner, f.start.Add(-time.Hour), f.start.Add(24*time.Hour))
	if _, err := f.store.ScheduleChange(f.ctx, f.session, crossRole); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("cross-role overlap: %v", err)
	}
}
func TestDisposableScheduleClassConcurrentEmptyCalendar(t *testing.T) {
	f := newScheduleFixture(t)
	commands := []scheduling.Change{f.change(f.start), f.change(f.start)}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, command := range commands {
		wg.Add(1)
		go func(c scheduling.Change) {
			defer wg.Done()
			<-start
			_, err := f.store.ScheduleChange(f.ctx, f.session, c)
			results <- err
		}(command)
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		} else if !errors.Is(err, live.ErrConflict) && !errors.Is(err, live.ErrRecovery) {
			t.Fatalf("unexpected concurrent result: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("empty calendar winners: %d", wins)
	}
}
func TestDisposableScheduleClassAssignmentCoverage(t *testing.T) {
	f := newScheduleFixture(t)
	sub := scheduleAccount(t, f.liveTestFixture, "instructor")
	scheduleReadyHost(t, f.liveTestFixture, sub, "substitute-main")
	c := f.change(f.start)
	c.Proposal.SubstituteID = &sub
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err == nil {
		t.Fatal("unassigned substitute reserved")
	}
	f.assign(t, sub, f.start, c.Proposal.EndsAt)
	c.OperationID = uuid.NewString()
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err == nil {
		t.Fatal("substitute assignment omitted preparation window")
	}
	f.assign(t, sub, f.start.Add(-scheduling.PrepareWindow), c.Proposal.EndsAt)
	c.OperationID = uuid.NewString()
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatalf("exact assignment interval: %v", err)
	}
}

func TestDisposableScheduleClassPinsHostBinding(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	_, err := f.store.ChangeHost(f.ctx, f.session, uuid.NewString(), f.host, scheduling.HostChange{ExpectedRevision: 1, AccountID: f.session.Account.ID, ProviderUserID: "changed-owner", Label: "Changed mapping", Enabled: true, Reason: "Attempt occupied mapping change"})
	if !errors.Is(err, live.ErrConflict) {
		t.Fatalf("occupied owner mapping changed: %v", err)
	}
}
func TestScheduleClassValidationWithoutDatabase(t *testing.T) {
	s := &LiveStore{}
	if _, err := s.ScheduleChange(context.Background(), identity.Session{}, scheduling.Change{}); !errors.Is(err, live.ErrValidation) {
		t.Fatal(err)
	}
}

func TestDisposableScheduleClassAbortedReservation(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	f.journal.fail = "intent"
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	var visible int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.classes").Scan(&visible); err != nil || visible != 0 {
		t.Fatal(visible, err)
	}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, f.change(f.start)); !errors.Is(err, live.ErrRecovery) {
		t.Fatalf("unresolved predecessor: %v", err)
	}
	scheduleAbort(t, f, c.OperationID)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); !errors.Is(err, live.ErrConflict) {
		t.Fatalf("aborted request revived: %v", err)
	}
	next := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, next); err != nil {
		t.Fatalf("explicit successor: %v", err)
	}
	if _, err := f.store.LoadScheduleWork(f.ctx, next.OperationID); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.schedule_reservations WHERE request_id=$1 AND released_by IS NULL", c.OperationID).Scan(&held); err != nil || held != 0 {
		t.Fatal(held, err)
	}
}
