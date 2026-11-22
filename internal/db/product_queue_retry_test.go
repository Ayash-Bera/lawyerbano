package db_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachmentruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
)

type productSingleQueue struct {
	jobs.Queue
	cancel   context.CancelFunc
	message  jobs.Message
	failure  string
	terminal bool
	result   error
}

func (q *productSingleQueue) Archive(ctx context.Context, msg jobs.Message) error {
	q.message, q.result = msg, q.Queue.Archive(ctx, msg)
	q.cancel()
	return q.result
}
func (q *productSingleQueue) Fail(ctx context.Context, msg jobs.Message, reason string, terminal bool) error {
	q.message, q.failure, q.terminal = msg, reason, terminal
	q.result = q.Queue.Fail(ctx, msg, reason, terminal)
	q.cancel()
	return q.result
}
func runProductAttachment(t *testing.T, ctx context.Context, queue jobs.Queue, service *attachments.Service) *productSingleQueue {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	observed := &productSingleQueue{Queue: queue, cancel: cancel}
	err := (jobs.Worker{Queue: observed, Handle: attachmentruntime.Route(service, nil), PollInterval: time.Millisecond}).Run(ctx)
	if !errors.Is(err, context.Canceled) || observed.result != nil || observed.message.ID <= 0 {
		t.Fatal("actual shared worker delivery", err, observed.result, observed.message)
	}
	return observed
}

func TestDisposableProductQueueScanRecovery(t *testing.T) {
	for _, boundary := range []string{"retry_crash", "read_limit", "unclaimed_limit", "malformed"} {
		t.Run(boundary, func(t *testing.T) {
			f, course, store, service, objects, material := productAttachmentFixture(t)
			queue := db.NewProductQueue(db.NewLiveQueue(db.NewStore(f.pool, bytes.Repeat([]byte{8}, 32)), nil, false, false, false), course, true)
			upload, err := service.CreateUpload(f.ctx, f.session, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: int64(len(objects.content))})
			if err != nil {
				t.Fatal(err)
			}
			if first := runProductAttachment(t, f.ctx, queue, service); first.failure != "" || first.message.OperationKey != upload.ID {
				t.Fatal("initiation", first)
			}
			if _, _, err = store.AuthorizePart(f.ctx, f.session, upload.ID, uuid.NewString(), attachments.PartInput{ExpectedRevision: 2, Number: 1}); err != nil {
				t.Fatal(err)
			}
			receipt := uuid.NewString()
			if _, err = service.CompleteUpload(f.ctx, f.session, upload.ID, receipt, attachments.CompleteInput{ExpectedRevision: 2, Parts: []attachments.Part{{Number: 1, Bytes: int64(len(objects.content)), ETag: "original-part"}}}); err != nil {
				t.Fatal(err)
			}
			if frozen := runProductAttachment(t, f.ctx, queue, service); frozen.failure != "" || frozen.message.OperationKey != receipt {
				t.Fatal("freeze", frozen)
			}
			var messageID int64
			var workID string
			if err = f.owner.QueryRow(f.ctx, "SELECT id,message_id FROM app.attachment_work WHERE upload_id=$1 AND kind='attachment_scan'", upload.ID).Scan(&workID, &messageID); err != nil {
				t.Fatal(err)
			}
			if boundary == "malformed" {
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET message=message || '{\"extra\":true}'::jsonb WHERE msg_id=$1", messageID); err != nil {
					t.Fatal(err)
				}
				invalid := runProductAttachment(t, f.ctx, queue, service)
				if invalid.failure != "invalid_contract" || !invalid.terminal {
					t.Fatal("malformed scan accepted", invalid)
				}
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp() WHERE msg_id=$1", messageID); err != nil {
					t.Fatal(err)
				}
				if msg, err := queue.Next(f.ctx); msg != nil || err != nil {
					t.Fatal("invalid terminal scan polled again", msg, err)
				}
				var retained bool
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1)", messageID).Scan(&retained); err != nil || !retained {
					t.Fatal("invalid scan lost original association", retained, err)
				}
				return
			}
			var original []byte
			readOriginal := func() []byte {
				t.Helper()
				var raw []byte
				if err := f.owner.QueryRow(f.ctx, "SELECT jsonb_build_array(first_started_at,deadline_at,lease_until,lease_generation,read_count) FROM app.attachment_work WHERE id=$1", workID).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				return raw
			}
			read := 0
			if boundary != "unclaimed_limit" {
				dir := t.TempDir()
				if err = os.Chmod(dir, 0700); err != nil {
					t.Fatal(err)
				}
				failing, err := attachments.NewService(store, objects, &retryScanner{fail: true}, attachments.Options{TempDir: dir, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "desired", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}})
				if err != nil {
					t.Fatal(err)
				}
				failed := runProductAttachment(t, f.ctx, queue, failing)
				if failed.failure != "handler_failed" || failed.terminal || failed.message.ID != messageID {
					t.Fatal("durable retry failure path", failed)
				}
				var retryAt, visibleAt time.Time
				if err = f.owner.QueryRow(f.ctx, "SELECT a.retry_at,q.vt FROM app.attachment_scan_attempts a JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=$2 WHERE a.work_id=$1", workID, messageID).Scan(&retryAt, &visibleAt); err != nil || !retryAt.Equal(visibleAt) {
					t.Fatal("shared failure overwrote backoff", retryAt, visibleAt, err)
				}
				if err = queue.Archive(f.ctx, failed.message); !errors.Is(err, db.ErrStaleAttempt) {
					t.Fatal("pending retry acknowledged", err)
				}
				if boundary == "retry_crash" {
					if wait := time.Until(retryAt); wait > 0 && wait < 2*time.Second {
						time.Sleep(wait + time.Millisecond)
					} else if wait >= 2*time.Second {
						t.Fatal("unexpected first retry delay", wait)
					}
				}
				original, read = readOriginal(), 1
			} else {
				original = readOriginal()
			}
			var originalWindow []byte
			if err = f.owner.QueryRow(f.ctx, "SELECT jsonb_build_array(first_started_at,deadline_at) FROM app.attachment_work WHERE id=$1", workID).Scan(&originalWindow); err != nil {
				t.Fatal(err)
			}
			lastCrash := jobs.Message{}
			target := 5
			if boundary == "retry_crash" {
				target = 2
			}
			for read < target {
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp() WHERE msg_id=$1", messageID); err != nil {
					t.Fatal(err)
				}
				msg, err := queue.Next(f.ctx)
				read++
				if err != nil || msg == nil || msg.ID != messageID || msg.ReadCount != read {
					t.Fatal("read without claim", read, msg, err)
				}
				lastCrash = *msg
			}
			if !bytes.Equal(original, readOriginal()) {
				t.Fatal("queue reads changed processing lease")
			}
			if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp() WHERE msg_id=$1", messageID); err != nil {
				t.Fatal(err)
			}
			readsBefore := objects.reads
			completed := runProductAttachment(t, f.ctx, queue, service)
			if completed.failure != "" || completed.message.ID != messageID || completed.message.ReadCount != target+1 {
				t.Fatal("original delivery resolution", completed)
			}
			var currentWindow []byte
			if err = f.owner.QueryRow(f.ctx, "SELECT jsonb_build_array(first_started_at,deadline_at) FROM app.attachment_work WHERE id=$1", workID).Scan(&currentWindow); err != nil || !bytes.Equal(originalWindow, currentWindow) {
				t.Fatal("redelivery reset original work window", err)
			}
			if boundary == "retry_crash" {
				var generation int64
				if err = f.owner.QueryRow(f.ctx, "SELECT lease_generation FROM app.attachment_work WHERE id=$1", workID).Scan(&generation); err != nil || generation != 2 || objects.reads != readsBefore+1 {
					t.Fatal("independent lease generation recovery", generation, objects.reads, err)
				}
			} else if !bytes.Equal(original, readOriginal()) || objects.reads != readsBefore {
				t.Fatal("terminal delivery renewed processing or read object")
			}
			status, err := store.Upload(f.ctx, f.session, upload.ID)
			if err != nil || status.Receipt == nil || status.Receipt.ID != receipt || (boundary == "retry_crash" && status.State != attachments.InspectionRequired) || (boundary != "retry_crash" && (status.State != attachments.ScanError || status.Reason != "scan_retry_exhausted")) {
				t.Fatal("durable held original receipt", status, err)
			}
			if err = queue.Archive(f.ctx, lastCrash); !errors.Is(err, db.ErrStaleAttempt) {
				t.Fatal("stale delivery acknowledged", err)
			}
			var queued, archived int
			if err = f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1),(SELECT count(*) FROM pgmq.a_lawyerbano_jobs WHERE msg_id=$1)", messageID).Scan(&queued, &archived); err != nil || queued != 0 || archived != 1 {
				t.Fatal("actual terminal archive", queued, archived, err)
			}
		})
	}
}
