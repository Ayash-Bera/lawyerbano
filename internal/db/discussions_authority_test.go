package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func discussionAssign(t *testing.T, f financeFixture, super, instructor identity.Session, kind string) string {
	t.Helper()
	var course string
	var revision uint64
	if err := f.pool.QueryRow(f.ctx, "SELECT b.course_id,c.revision FROM app.batches b JOIN app.courses c ON c.id=b.course_id WHERE b.id=$1", f.request.BatchID).Scan(&course, &revision); err != nil {
		t.Fatal(err)
	}
	scope := models.Scope{Kind: kind, ID: f.request.BatchID}
	if kind == "course" {
		scope.ID = course
	}
	id := uuid.NewString()
	_, err := f.accounts.CatalogueChange(f.ctx, super, catalog.Change{OperationID: id, Kind: "assignment_create", CourseID: course, ExpectedRevision: revision, Reason: "Local discussion assignment", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: scope, StartsAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)}})
	if err != nil {
		t.Fatal("assignment fixture", err)
	}
	return id
}

func TestDisposableDiscussionsAssignmentReceiptAndRemoval(t *testing.T) {
	for _, tamper := range []string{"id", "account", "batch", "start", "removed", "course-only"} {
		t.Run(tamper, func(t *testing.T) {
			f := newFinanceFixture(t)
			f.captured(t)
			super := f.actor(t, "super_admin")
			instructor := f.actor(t, "instructor")
			s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
			q, err := s.Change(f.ctx, f.session, discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Question", Body: "Private question"})
			if err != nil {
				t.Fatal(err)
			}
			kind := "batch"
			if tamper == "course-only" {
				kind = "course"
			}
			assignment := discussionAssign(t, f, super, instructor, kind)
			c := discussions.Change{Kind: "reply", Key: uuid.NewString(), BatchID: f.request.BatchID, QuestionID: q.QuestionID, Body: "Instructor reply", ExpectedRevision: 1}
			if tamper != "course-only" {
				if _, err = s.Change(f.ctx, instructor, c); err != nil {
					t.Fatal("assigned positive", err)
				}
				c.Key = uuid.NewString()
				c.ExpectedRevision = 2
			}
			switch tamper {
			case "id":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET id=$2 WHERE id=$1", assignment, uuid.NewString())
			case "account":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET grantor_id=$2 WHERE id=$1", assignment, instructor.Account.ID)
			case "batch":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET batch_id=NULL WHERE id=$1", assignment)
			case "start":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET starts_at=starts_at-interval '1 second' WHERE id=$1", assignment)
			case "removed":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET revoked_at=clock_timestamp() WHERE id=$1", assignment)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Change(f.ctx, instructor, c); err == nil {
				t.Fatal("tampered or absent assignment admitted")
			}
			var count int
			if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.discussion_replies WHERE question_id=$1", q.QuestionID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			want := 1
			if tamper == "course-only" {
				want = 0
			}
			if count != want {
				t.Fatal("denied reply persisted", count)
			}
		})
	}
}

func TestDisposableDiscussionsSuspendedPurchaseAndWrongBatch(t *testing.T) {
	f, _, _ := learningDisputedOrder(t, false)
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	c := discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Question", Body: "Body"}
	if _, err := s.Change(f.ctx, f.session, c); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("suspended purchase admitted", err)
	}
	c.BatchID = uuid.NewString()
	if _, err := s.Change(f.ctx, f.session, c); err == nil {
		t.Fatal("wrong batch admitted")
	}
}

func TestDisposableDiscussionsAdminCannotReadPrivateBatch(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	admin := f.actor(t, "admin")
	q, err := s.Change(f.ctx, f.session, discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Private", Body: "Learner content"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Question(f.ctx, admin, f.request.BatchID, q.QuestionID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("unassigned admin read", err)
	}
}
