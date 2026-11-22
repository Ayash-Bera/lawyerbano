package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableCourseworkAssignmentWaitBoundaries(t *testing.T) {
	for _, kind := range []string{"read", "edit", "publish", "publish_due"} {
		t.Run(kind, func(t *testing.T) {
			f := newFinanceFixture(t)
			f.captured(t)
			staff := f.actor(t, "super_admin")
			store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
			var now time.Time
			if err := f.owner.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
				t.Fatal(err)
			}
			input := coursework.AssignmentInput{Title: "Wait boundary", Instructions: "Explain.", OpensAt: now.Add(-time.Minute), DueAt: now.Add(time.Hour), MaximumMarks: "10"}
			if kind == "publish_due" {
				input.DueAt = now.Add(1500 * time.Millisecond)
			}
			created, err := store.CreateAssignment(f.ctx, staff, f.request.BatchID, uuid.NewString(), input)
			if err != nil {
				t.Fatal(err)
			}
			actor := staff
			if kind == "read" {
				created, err = store.PublishAssignment(f.ctx, staff, created.AssignmentID, uuid.NewString(), 1)
				if err != nil {
					t.Fatal(err)
				}
				actor = f.session
			}
			var before, after string
			if err := f.owner.QueryRow(f.ctx, "SELECT to_jsonb(a)::text FROM app.coursework_assignments a WHERE id=$1", created.AssignmentID).Scan(&before); err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.Connect(f.ctx, f.owner.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			lock, err := conn.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(context.Background())
			if _, err := lock.Exec(f.ctx, "SELECT id FROM app.coursework_assignments WHERE id=$1 FOR UPDATE", created.AssignmentID); err != nil {
				t.Fatal(err)
			}
			expires := input.DueAt
			if kind != "publish_due" {
				if err := f.owner.QueryRow(f.ctx, "UPDATE app.identity_sessions SET idle_expires_at=clock_timestamp()+interval '1 second' WHERE id=$1 RETURNING idle_expires_at", actor.ID).Scan(&expires); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var err error
				switch kind {
				case "read":
					_, err = store.Assignment(ctx, actor, created.AssignmentID)
				case "edit":
					input.ExpectedRevision = created.Revision
					_, err = store.EditAssignment(ctx, actor, created.AssignmentID, uuid.NewString(), input)
				default:
					_, err = store.PublishAssignment(ctx, actor, created.AssignmentID, uuid.NewString(), created.Revision)
				}
				done <- err
			}()
			blocked := false
			for until := time.Now().Add(700 * time.Millisecond); time.Now().Before(until); {
				select {
				case err := <-done:
					t.Fatal("operation returned before target wait", err)
				default:
				}
				if err := lock.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !blocked || !time.Now().Before(expires) {
				t.Fatal("assignment wait not reached before expiry")
			}
			time.Sleep(time.Until(expires) + 10*time.Millisecond)
			if err := lock.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			want := identity.ErrSessionStale
			if kind == "publish_due" {
				want = coursework.ErrConflict
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatal("expired assignment boundary accepted", err)
				}
			case <-ctx.Done():
				t.Fatal("assignment wait exceeded original bound", ctx.Err())
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT to_jsonb(a)::text FROM app.coursework_assignments a WHERE id=$1", created.AssignmentID).Scan(&after); err != nil || before != after {
				t.Fatal("refused operation changed head", err)
			}
			var count uint64
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.coursework_assignment_revisions WHERE assignment_id=$1", created.AssignmentID).Scan(&count); err != nil || count != created.Revision {
				t.Fatal("refused operation left revision", count, err)
			}
		})
	}
}
