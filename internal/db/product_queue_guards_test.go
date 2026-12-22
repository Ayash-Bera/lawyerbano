package db_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
)

func TestDisposableProductQueueAttachmentGuards(t *testing.T) {
	for _, boundary := range []string{"identity", "archive_work_wait", "failure_work_wait", "archive_storage_wait", "failure_receipt_wait", "malformed"} {
		t.Run(boundary, func(t *testing.T) {
			f, course, store, service, objects, material := productAttachmentFixture(t)
			upload, err := service.CreateUpload(f.ctx, f.session, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: int64(len(objects.content))})
			if err != nil {
				t.Fatal(err)
			}
			q := db.NewProductQueue(db.NewLiveQueue(db.NewStore(f.pool, bytes.Repeat([]byte{8}, 32)), nil, false, false, false), course, true)
			msg, err := q.Next(f.ctx)
			if err != nil || msg == nil || msg.OperationKey != upload.ID {
				t.Fatal("original delivery", msg, err)
			}
			if boundary == "malformed" {
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET message=jsonb_build_object('kind','prune_rate_windows','operation_key','bad','extra',true),vt=clock_timestamp() WHERE msg_id=$1", msg.ID); err != nil {
					t.Fatal(err)
				}
				invalid, err := q.Next(f.ctx)
				if !errors.Is(err, jobs.ErrInvalidContract) || invalid == nil || invalid.ID != msg.ID {
					t.Fatal("malformed closed envelope", invalid, err)
				}
				if err = q.Fail(f.ctx, *invalid, "invalid_contract", true); err != nil {
					t.Fatal(err)
				}
				var retained int
				if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", msg.ID).Scan(&retained); err != nil || retained != 1 {
					t.Fatal("malformed alias discarded original work", retained, err)
				}
				return
			}
			if err = service.HandleWork(f.ctx, *msg); err != nil {
				t.Fatal(err)
			}
			if boundary == "identity" {
				for _, bad := range []jobs.Message{{ID: msg.ID, ReadCount: msg.ReadCount + 1, Kind: msg.Kind, OperationKey: msg.OperationKey}, {ID: msg.ID, ReadCount: msg.ReadCount, Kind: "attachment_scan", OperationKey: msg.OperationKey}, {ID: msg.ID, ReadCount: msg.ReadCount, Kind: msg.Kind, OperationKey: uuid.NewString()}} {
					if err = q.Archive(f.ctx, bad); err == nil {
						t.Fatal("foreign delivery acknowledged", bad)
					}
				}
				ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
				defer cancel()
				work, err := store.ClaimWork(ctx, *msg)
				if err != nil {
					t.Fatal(err)
				}
				work.LeaseGeneration++
				if err = store.FinishWork(ctx, work); !errors.Is(err, attachments.ErrLeaseLost) {
					t.Fatal("wrong generation completed", err)
				}
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton"); err != nil {
					t.Fatal(err)
				}
				if err = q.Archive(f.ctx, *msg); err == nil {
					t.Fatal("held recovery acknowledged")
				}
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
					t.Fatal(err)
				}
				if err = q.Archive(f.ctx, *msg); err != nil {
					t.Fatal("intact completed delivery refused", err)
				}
				return
			}
			assertProductQueueWait(t, f, q, *msg, boundary)
		})
	}
}

func assertProductQueueWait(t *testing.T, f financeFixture, q *db.LiveQueue, msg jobs.Message, boundary string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
	defer cancel()
	terminal := strings.HasPrefix(boundary, "failure_")
	if boundary == "failure_receipt_wait" {
		if err := q.Fail(ctx, msg, "handler_failed", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.owner.Exec(ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()+interval '1 second' WHERE msg_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	guard, err := f.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Rollback(context.Background())
	switch boundary {
	case "archive_storage_wait":
		_, err = guard.Exec(ctx, "LOCK TABLE pgmq.a_lawyerbano_jobs IN ACCESS EXCLUSIVE MODE")
	case "failure_receipt_wait":
		_, err = guard.Exec(ctx, "SELECT 1 FROM app.job_failures WHERE msg_id=$1 FOR UPDATE", msg.ID)
	default:
		_, err = guard.Exec(ctx, "SELECT 1 FROM app.attachment_work WHERE id=$1 FOR UPDATE", msg.OperationKey)
	}
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		if terminal {
			done <- q.Fail(ctx, msg, "retry_exhausted", true)
		} else {
			done <- q.Archive(ctx, msg)
		}
	}()
	waiting := false
	for until := time.Now().Add(750 * time.Millisecond); time.Now().Before(until); {
		select {
		case err := <-done:
			t.Fatal("guard returned before target wait", err)
		default:
		}
		var count int
		if err = guard.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid))").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			waiting = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("guard did not reach target lock")
	}
	var current bool
	if err = guard.QueryRow(ctx, "SELECT vt>clock_timestamp() FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", msg.ID).Scan(&current); err != nil || !current {
		t.Fatal("lease expired before target wait", current, err)
	}
	for current {
		if err = guard.QueryRow(ctx, "SELECT vt>clock_timestamp() FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", msg.ID).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if current {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if err = guard.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if !errors.Is(err, db.ErrStaleAttempt) {
			t.Fatal("expired delivery acknowledged after target wait", err)
		}
	case <-ctx.Done():
		t.Fatal("guard did not finish", ctx.Err())
	}
	var queued, archived int
	if err = f.owner.QueryRow(ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", msg.ID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if err = f.owner.QueryRow(ctx, "SELECT count(*) FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1", msg.ID).Scan(&archived); err != nil || queued != 1 || archived != 0 {
		t.Fatal("expired acknowledgement persisted", queued, archived, err)
	}
	var failures int
	if err = f.owner.QueryRow(ctx, "SELECT count(*) FROM app.job_failures WHERE msg_id=$1 AND terminal", msg.ID).Scan(&failures); err != nil || failures != 0 {
		t.Fatal("expired failure receipt persisted", failures, err)
	}
}

func TestDisposableProductQueueMigration(t *testing.T) {
	f := newFinanceFixture(t)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	signatures := []string{"app.read_job()", "app.read_live_job(boolean,boolean,boolean)", "app.read_live_job(boolean,boolean,boolean,boolean)", "app.read_product_job(boolean,boolean,boolean,boolean,boolean)", "app.archive_job(bigint,integer)", "app.fail_job(bigint,integer,text,boolean)", "app.attachment_message_current(bigint,integer,text,text)", "app.attachment_delivery_retained(bigint,integer,text,text)"}
	original := make(map[string]string)
	for _, signature := range signatures {
		var body string
		if err = tx.QueryRow(f.ctx, "SELECT pg_get_functiondef($1::regprocedure)", signature).Scan(&body); err != nil {
			t.Fatal(err)
		}
		original[signature] = body
	}
	for _, migration := range []string{
		"000047_certificate_queue_exclusion.down",
		"000032_product_queue.down",
		"000032_product_queue.up",
		"000047_certificate_queue_exclusion.up",
	} {
		body, err := os.ReadFile("migrations/" + migration + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatal(migration, err)
		}
	}
	for _, signature := range signatures {
		var body string
		var runtime, public bool
		if err = tx.QueryRow(f.ctx, "SELECT pg_get_functiondef($1::regprocedure),has_function_privilege('lawyerbano_runtime',$1,'EXECUTE'),has_function_privilege('public',$1,'EXECUTE')", signature).Scan(&body, &runtime, &public); err != nil || body != original[signature] || !runtime || public {
			t.Fatal("roundtrip function or privileges", signature, runtime, public, err)
		}
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, "SELECT * FROM pgmq.q_lawyerbano_jobs"); err == nil {
		t.Fatal("runtime gained direct queue access")
	}
}
