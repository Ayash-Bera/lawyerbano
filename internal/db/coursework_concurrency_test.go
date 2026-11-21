package db_test

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
	"sync"
	"testing"
	"time"
)

func TestDisposableCourseworkConcurrentReplayAndRevocation(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "admin")
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	var revision uint64
	if err := f.owner.QueryRow(f.ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1", actor.Account.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	grant := uuid.NewString()
	if _, err := f.accounts.Change(f.ctx, f.session, models.SecurityChange{OperationID: grant, TargetID: actor.Account.ID, Kind: "grant", ExpectedRevision: revision, Reason: "Local material permission", Action: "material.upload", Scope: models.Scope{Kind: "batch", ID: f.request.BatchID}}); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	input := coursework.MaterialInput{Title: "Concurrent draft"}
	var wait sync.WaitGroup
	results := make(chan coursework.Operation, 2)
	failures := make(chan error, 2)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			op, err := store.CreateMaterial(f.ctx, actor, f.request.BatchID, key, input)
			results <- op
			failures <- err
		}()
	}
	wait.Wait()
	for range 2 {
		if err := <-failures; err != nil {
			t.Fatal(err)
		}
	}
	if first, second := <-results, <-results; first != second {
		t.Fatal("retry created different operations", first, second)
	}
	guard, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Rollback(context.Background())
	if _, err = guard.Exec(f.ctx, "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	key = uuid.NewString()
	done := make(chan error, 1)
	go func() { _, err := store.CreateMaterial(f.ctx, actor, f.request.BatchID, key, input); done <- err }()
	locked := false
	until := time.Now().Add(time.Second)
	for time.Now().Before(until) {
		var count int
		if err = guard.QueryRow(f.ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid))`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			locked = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !locked {
		t.Fatal("mutation did not reach authorization guard")
	}
	if _, err = guard.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	if err = guard.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("revoked grant crossed transaction wait", err)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.coursework_materials WHERE id=$1", key).Scan(&count); err != nil || count != 0 {
		t.Fatal("denied mutation left draft", count, err)
	}
}

func TestDisposableCourseworkAssignmentReceiptScope(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "instructor")
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	var course string
	var revision uint64
	if err := f.pool.QueryRow(f.ctx, "SELECT c.id,c.revision FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE b.id=$1", f.request.BatchID).Scan(&course, &revision); err != nil {
		t.Fatal(err)
	}
	assignment := uuid.NewString()
	_, err := f.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: assignment, Kind: "assignment_create", CourseID: course, ExpectedRevision: revision, Reason: "Local teaching assignment", Assignment: catalog.InstructorAssignment{AccountID: actor.Account.ID, Scope: models.Scope{Kind: "batch", ID: f.request.BatchID}, StartsAt: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateMaterial(f.ctx, actor, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Assigned reading"}); err != nil {
		t.Fatal("assigned instructor refused", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET id=$2 WHERE id=$1", assignment, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err = store.CreateMaterial(f.ctx, actor, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Copied assignment"}); err == nil {
		t.Fatal("assignment row detached from recorded operation accepted")
	}
}
