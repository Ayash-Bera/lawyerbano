package db_test

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func TestDisposableCourseworkAssignmentLifecycle(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	staff := f.actor(t, "super_admin")
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	repo, ok := any(store).(coursework.AssignmentRepository)
	if !ok {
		t.Fatal("assignment workflow unavailable")
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	input := coursework.AssignmentInput{Title: "Property exercise", Instructions: "Explain the rule.", OpensAt: now.Add(-time.Minute), DueAt: now.Add(time.Hour), MaximumMarks: "12.3456"}
	for _, actor := range []identity.Session{f.session, f.actor(t, "instructor"), f.actor(t, "admin")} {
		if _, err := repo.CreateAssignment(f.ctx, actor, f.request.BatchID, uuid.NewString(), input); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("ungranted assignment create", err)
		}
	}
	key := uuid.NewString()
	var wait sync.WaitGroup
	out := make(chan coursework.AssignmentOperation, 2)
	errs := make(chan error, 2)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			op, err := repo.CreateAssignment(f.ctx, staff, f.request.BatchID, key, input)
			out <- op
			errs <- err
		}()
	}
	wait.Wait()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	first, again := <-out, <-out
	if first != again || first.AssignmentID != key || first.Revision != 1 {
		t.Fatal("concurrent retry changed assignment", first, again)
	}
	input.Title = "Changed intent"
	if _, err := repo.CreateAssignment(f.ctx, staff, f.request.BatchID, key, input); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("reused key changed intent", err)
	}
	if _, err := repo.Assignment(f.ctx, f.session, key); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("learner read draft", err)
	}
	page, err := repo.Assignments(f.ctx, f.session, f.request.BatchID, "", 20)
	if err != nil || len(page.Assignments) != 0 {
		t.Fatal("draft listed for learner", page, err)
	}
	input.ExpectedRevision = 1
	edited, err := repo.EditAssignment(f.ctx, staff, key, uuid.NewString(), input)
	if err != nil || edited.Revision != 2 {
		t.Fatal("edit", edited, err)
	}
	if _, err := repo.PublishAssignment(f.ctx, staff, key, uuid.NewString(), 1); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("stale publish", err)
	}
	published, err := repo.PublishAssignment(f.ctx, staff, key, uuid.NewString(), 2)
	if err != nil || published.Revision != 3 {
		t.Fatal("publish", published, err)
	}
	assignment, err := repo.Assignment(f.ctx, f.session, key)
	if err != nil || assignment.MaximumMarks != "12.3456" || assignment.WindowState != "open" || !assignment.Published {
		t.Fatal("published exact learner view", assignment, err)
	}
	page, err = repo.Assignments(f.ctx, f.session, f.request.BatchID, "", 20)
	if err != nil || len(page.Assignments) != 1 || page.Assignments[0].ID != key {
		t.Fatal("learner list", page, err)
	}
	foreign := f.actor(t, "student")
	if _, err := repo.Assignment(f.ctx, foreign, key); err == nil {
		t.Fatal("foreign learner read assignment")
	}
	var original string
	if err := f.owner.QueryRow(f.ctx, "SELECT to_jsonb(r)::text FROM app.coursework_assignment_revisions r WHERE assignment_id=$1 AND revision=3", key).Scan(&original); err != nil {
		t.Fatal(err)
	}
	input.ExpectedRevision = 3
	input.MaximumMarks = "20"
	if _, err := repo.EditAssignment(f.ctx, staff, key, uuid.NewString(), input); err != nil {
		t.Fatal(err)
	}
	var retained string
	if err := f.owner.QueryRow(f.ctx, "SELECT to_jsonb(r)::text FROM app.coursework_assignment_revisions r WHERE assignment_id=$1 AND revision=3", key).Scan(&retained); err != nil || original != retained {
		t.Fatal("published revision overwritten", err)
	}
	material, err := store.CreateMaterial(f.ctx, staff, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Unrelated audit operation"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, "INSERT INTO app.coursework_assignment_reopens(operation_id,assignment_id,batch_id,previous_revision,revision,reason,created_by) VALUES($1,$2,$3,3,4,'Wrong operation',$4)", material.ID, key, f.request.BatchID, staff.Account.ID); err == nil {
		t.Fatal("reopen audit accepted material operation")
	}
	op, err := repo.AssignmentOperation(f.ctx, staff, published.ID)
	if err != nil || op != published {
		t.Fatal("original operation", op, err)
	}
	if _, err := repo.AssignmentOperation(f.ctx, foreign, published.ID); err == nil {
		t.Fatal("foreign operation read")
	}
	instructor := f.actor(t, "instructor")
	var course string
	var revision uint64
	if err := f.owner.QueryRow(f.ctx, "SELECT c.id,c.revision FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE b.id=$1", f.request.BatchID).Scan(&course, &revision); err != nil {
		t.Fatal(err)
	}
	grant := uuid.NewString()
	_, err = f.accounts.CatalogueChange(f.ctx, staff, catalog.Change{OperationID: grant, Kind: "assignment_create", CourseID: course, ExpectedRevision: revision, Reason: "Assigned exercise fixture", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "batch", ID: f.request.BatchID}, StartsAt: now.Add(-time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	input.ExpectedRevision = 0
	assigned, err := repo.CreateAssignment(f.ctx, instructor, f.request.BatchID, uuid.NewString(), input)
	if err != nil {
		t.Fatal("assigned instructor denied", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET revoked_at=clock_timestamp() WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateAssignment(f.ctx, instructor, f.request.BatchID, assigned.ID, input); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("revoked assignment replay", err)
	}
}

func TestDisposableCourseworkAssignmentReopen(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	staff := f.actor(t, "super_admin")
	repo, ok := any(db.NewCourseworkStore(f.pool, f.accounts, f.store)).(coursework.AssignmentRepository)
	if !ok {
		t.Fatal("assignment workflow unavailable")
	}
	var now time.Time
	if err := f.owner.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	input := coursework.AssignmentInput{Title: "Timed exercise", Instructions: "Answer all questions.", OpensAt: now.Add(-time.Minute), DueAt: now.Add(1500 * time.Millisecond), MaximumMarks: "10"}
	created, err := repo.CreateAssignment(f.ctx, staff, f.request.BatchID, uuid.NewString(), input)
	if err != nil {
		t.Fatal(err)
	}
	published, err := repo.PublishAssignment(f.ctx, staff, created.AssignmentID, uuid.NewString(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if !time.Now().Before(input.DueAt) {
		t.Fatal("fixture expired before published boundary")
	}
	input.ExpectedRevision = published.Revision
	draft, err := repo.EditAssignment(f.ctx, staff, created.AssignmentID, uuid.NewString(), input)
	if err != nil {
		t.Fatal("draft before closure", err)
	}
	time.Sleep(time.Until(input.DueAt) + 10*time.Millisecond)
	view, err := repo.Assignment(f.ctx, staff, created.AssignmentID)
	if err != nil || view.WindowState != "draft" {
		t.Fatal("draft view", view, err)
	}
	body, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var visible struct {
		ReopenRequired bool `json:"reopen_required"`
	}
	if err := json.Unmarshal(body, &visible); err != nil || !visible.ReopenRequired {
		t.Fatal("closed published window hidden by current draft", string(body), err)
	}
	input.ExpectedRevision = draft.Revision
	input.DueAt = time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	if _, err := repo.EditAssignment(f.ctx, staff, created.AssignmentID, uuid.NewString(), input); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("edit bypassed audited reopen", err)
	}
	reopen := coursework.ReopenInput{ExpectedRevision: draft.Revision, OpensAt: now, DueAt: input.DueAt, Reason: "Replacement window approved"}
	admin := f.actor(t, "admin")
	if _, err := repo.ReopenAssignment(f.ctx, admin, created.AssignmentID, uuid.NewString(), reopen); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("admin reopened", err)
	}
	key := uuid.NewString()
	opened, err := repo.ReopenAssignment(f.ctx, staff, created.AssignmentID, key, reopen)
	if err != nil || opened.Revision != 4 {
		t.Fatal("reopen", opened, err)
	}
	again, err := repo.ReopenAssignment(f.ctx, staff, created.AssignmentID, key, reopen)
	if err != nil || again != opened {
		t.Fatal("reopen retry", again, err)
	}
	view, err = repo.Assignment(f.ctx, f.session, created.AssignmentID)
	if err != nil || view.WindowState != "open" || view.MaximumMarks != "10.0000" {
		t.Fatal("reopened view", view, err)
	}
	var reason string
	if err := f.pool.QueryRow(f.ctx, "SELECT reason FROM app.coursework_assignment_reopens WHERE operation_id=$1", key).Scan(&reason); err != nil || reason != reopen.Reason {
		t.Fatal("missing reopen audit", reason, err)
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE app.coursework_assignment_reopens SET reason='changed' WHERE operation_id=$1", key); err == nil {
		t.Fatal("audit changed")
	}
}
