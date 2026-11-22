package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachmentruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func TestDisposableProductQueueFinalFences(t *testing.T) {
	for _, boundary := range []string{"processing", "session", "assignment", "security", "current"} {
		for _, action := range []string{"archive", "failure"} {
			t.Run(boundary+"/"+action, func(t *testing.T) {
				budget := 20 * time.Second
				if boundary == "processing" {
					budget = time.Second
				}
				f, course, _, service, objects, material := productAttachmentFixtureBudget(t, budget)
				assignment := ""
				if boundary == "assignment" {
					actor := f.actor(t, "instructor")
					var courseID string
					var revision uint64
					if err := f.owner.QueryRow(f.ctx, "SELECT b.course_id,c.revision FROM app.batches b JOIN app.courses c ON c.id=b.course_id WHERE b.id=$1", f.request.BatchID).Scan(&courseID, &revision); err != nil {
						t.Fatal(err)
					}
					assignment = uuid.NewString()
					end := time.Now().UTC().Add(3 * time.Second).Truncate(time.Microsecond)
					_, err := f.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: assignment, Kind: "assignment_create", CourseID: courseID, ExpectedRevision: revision, Reason: "Local final queue fence", Assignment: catalog.InstructorAssignment{AccountID: actor.Account.ID, Scope: models.Scope{Kind: "batch", ID: f.request.BatchID}, StartsAt: end.Add(-time.Hour), ExpiresAt: &end}})
					if err != nil {
						t.Fatal("confirmed expiring assignment", err)
					}
					f.session = actor
				}
				upload, err := service.CreateUpload(f.ctx, f.session, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: int64(len(objects.content))})
				if err != nil {
					t.Fatal(err)
				}
				q := db.NewProductQueue(db.NewLiveQueue(db.NewStore(f.pool, bytes.Repeat([]byte{8}, 32)), nil, false, false, false), course, true)
				msg, err := q.Next(f.ctx)
				if err != nil || msg == nil || msg.OperationKey != upload.ID {
					t.Fatal("original delivery", msg, err)
				}
				if err = service.HandleWork(f.ctx, *msg); err != nil {
					t.Fatal("original completed effect", err)
				}
				if action == "failure" {
					if err = q.Fail(f.ctx, *msg, "handler_failed", false); err != nil {
						t.Fatal(err)
					}
				}
				switch boundary {
				case "session":
					_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()+interval '1 second' WHERE id=$1", f.session.ID)
				case "security":
					_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '5 minutes'+interval '1 second' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject)
				}
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
				defer cancel()
				guard, err := f.owner.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer guard.Rollback(context.Background())
				var originalFailure []byte
				if action == "archive" {
					_, err = guard.Exec(ctx, "LOCK TABLE pgmq.a_lawyerbano_jobs IN ACCESS EXCLUSIVE MODE")
				} else {
					err = guard.QueryRow(ctx, "SELECT to_jsonb(f) FROM app.job_failures f WHERE msg_id=$1 FOR UPDATE", msg.ID).Scan(&originalFailure)
				}
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					if action == "archive" {
						done <- q.Archive(ctx, *msg)
					} else {
						done <- q.Fail(ctx, *msg, "retry_exhausted", true)
					}
				}()
				waiting := false
				for until := time.Now().Add(750 * time.Millisecond); time.Now().Before(until); {
					select {
					case err := <-done:
						t.Fatal("returned before final write wait", err)
					default:
					}
					if err = guard.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					if waiting {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				if !waiting {
					t.Fatal("final write wait not reached")
				}
				predicate := "SELECT lease_until>clock_timestamp() AND deadline_at>clock_timestamp() FROM app.attachment_work WHERE id=$1"
				args := []any{msg.OperationKey}
				switch boundary {
				case "session":
					predicate, args = "SELECT access_expires_at>clock_timestamp() FROM app.identity_sessions WHERE id=$1", []any{f.session.ID}
				case "assignment":
					predicate, args = "SELECT expires_at>clock_timestamp() FROM app.instructor_assignments WHERE id=$1", []any{assignment}
				case "security":
					predicate, args = "SELECT checked_at>clock_timestamp()-interval '5 minutes' FROM app.identity_security WHERE issuer=$1 AND subject=$2", []any{f.session.Key.Issuer, f.session.Key.Subject}
				}
				var current bool
				if err = guard.QueryRow(ctx, predicate, args...).Scan(&current); err != nil || !current {
					t.Fatal("original predicate expired before reached wait", current, err)
				}
				for current && boundary != "current" {
					if err = guard.QueryRow(ctx, predicate, args...).Scan(&current); err != nil {
						t.Fatal(err)
					}
					if current {
						time.Sleep(5 * time.Millisecond)
					}
				}
				var queueCurrent, processingCurrent bool
				if err = guard.QueryRow(ctx, "SELECT q.vt>clock_timestamp(),w.lease_until>clock_timestamp() AND w.deadline_at>clock_timestamp() FROM pgmq.q_lawyerbano_jobs q JOIN app.attachment_work w ON w.message_id=q.msg_id WHERE q.msg_id=$1", msg.ID).Scan(&queueCurrent, &processingCurrent); err != nil || !queueCurrent || processingCurrent != (boundary != "processing") {
					t.Fatal("wrong predicate expired", queueCurrent, processingCurrent, err)
				}
				t.Log("reached final write wait with queue visibility current:", boundary, action)
				if err = guard.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				select {
				case err = <-done:
					if (err == nil) != (boundary == "current") {
						t.Errorf("final original predicate fence: %s, error=%v", boundary, err)
					}
				case <-ctx.Done():
					t.Fatal("final guard did not return", ctx.Err())
				}
				var queued, archived int
				if err = f.owner.QueryRow(ctx, "SELECT (SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1),(SELECT count(*) FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1)", msg.ID).Scan(&queued, &archived); err != nil {
					t.Fatal(err)
				}
				wantArchived := 0
				if boundary == "current" {
					wantArchived = 1
				}
				if queued != 1-wantArchived || archived != wantArchived {
					t.Error("incorrect final queue disposition", queued, archived)
				}
				if action == "failure" && boundary != "current" {
					var after []byte
					if err = f.owner.QueryRow(ctx, "SELECT to_jsonb(f) FROM app.job_failures f WHERE msg_id=$1", msg.ID).Scan(&after); err != nil || !bytes.Equal(originalFailure, after) {
						t.Error("failure receipt changed after predicate expiry", err)
					}
				}
			})
		}
	}
}

func TestDisposableProductQueueOriginalEnvelope(t *testing.T) {
	for _, boundary := range []string{"kind", "work", "intact"} {
		t.Run(boundary, func(t *testing.T) {
			f, course, _, service, objects, material := productAttachmentFixture(t)
			first, err := service.CreateUpload(f.ctx, f.session, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "first.txt", Bytes: int64(len(objects.content))})
			if err != nil {
				t.Fatal(err)
			}
			second, err := service.CreateUpload(f.ctx, f.session, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "second.txt", Bytes: int64(len(objects.content))})
			if err != nil {
				t.Fatal(err)
			}
			var messageID int64
			var before []byte
			if err = f.owner.QueryRow(f.ctx, "SELECT message_id,to_jsonb(w) FROM app.attachment_work w WHERE id=$1", first.ID).Scan(&messageID, &before); err != nil {
				t.Fatal(err)
			}
			kind, key := "attachment_finalize", first.ID
			if boundary == "kind" {
				kind = "prune_rate_windows"
			} else if boundary == "work" {
				key = second.ID
			}
			if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET message=jsonb_build_object('kind',$2::text,'operation_key',$3::text) WHERE msg_id=$1", messageID, kind, key); err != nil {
				t.Fatal(err)
			}
			rateKey := sha256.Sum256([]byte(uuid.NewString()))
			if _, err = f.owner.Exec(f.ctx, "INSERT INTO app.rate_windows(key_hash,window_start,hits) VALUES($1,clock_timestamp()-interval '3 days',1)", rateKey[:]); err != nil {
				t.Fatal(err)
			}
			base := db.NewStore(f.pool, bytes.Repeat([]byte{8}, 32))
			queue := db.NewProductQueue(db.NewLiveQueue(base, nil, false, false, false), course, true)
			ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
			defer cancel()
			observed := &productSingleQueue{Queue: queue, cancel: cancel}
			err = (jobs.Worker{Queue: observed, Handle: attachmentruntime.Route(service, base.HandleJob), PollInterval: time.Millisecond}).Run(ctx)
			if !errors.Is(err, context.Canceled) || observed.message.ID != messageID {
				t.Fatal("actual worker original delivery", observed.message, err)
			}
			if boundary == "intact" {
				if observed.result != nil || observed.failure != "" || objects.begins != 1 {
					t.Fatal("intact original work refused", observed.result, observed.failure, objects.begins)
				}
				return
			}
			var retained, windows, attempts int
			if err = f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1),(SELECT count(*) FROM app.rate_windows WHERE key_hash=$2),(SELECT count(*) FROM app.job_attempts WHERE operation_key=$3)", messageID, rateKey[:], first.ID).Scan(&retained, &windows, &attempts); err != nil {
				t.Fatal(err)
			}
			if observed.failure != "invalid_contract" || !observed.terminal || observed.result != nil || retained != 1 || windows != 1 || attempts != 0 || objects.begins != 0 || objects.completes != 0 || objects.reads != 0 {
				t.Error("original envelope dispatched effects or escaped invalid retention", observed.failure, observed.result, retained, windows, attempts, objects.begins, objects.completes, objects.reads)
			}
			var after []byte
			if err = f.owner.QueryRow(f.ctx, "SELECT to_jsonb(w) FROM app.attachment_work w WHERE id=$1", first.ID).Scan(&after); err != nil || !bytes.Equal(before, after) {
				t.Error("original work changed", err)
			}
		})
	}
}
