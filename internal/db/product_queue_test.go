package db_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachmentruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
)

type productObjects struct {
	attachments.ObjectStore
	content                  []byte
	plan                     attachments.FreezePlan
	frozen                   attachments.ObjectRef
	begins, completes, reads int
}

func (o *productObjects) Begin(context.Context, attachments.Upload) (string, error) {
	o.begins++
	return "original-product-multipart", nil
}
func (o *productObjects) Complete(_ context.Context, u attachments.Upload, parts []attachments.Part) (attachments.ObjectRef, error) {
	o.completes++
	if len(parts) != 1 || parts[0].ETag != "original-part" {
		return attachments.ObjectRef{}, attachments.ErrIntegrity
	}
	return attachments.ObjectRef{Key: "staging/" + u.ID, Version: "original-staging", ETag: "staging-etag", Bytes: int64(len(o.content))}, nil
}
func (o *productObjects) Create(_ context.Context, plan attachments.FreezePlan, body io.ReadSeeker) (attachments.ObjectRef, error) {
	raw, err := io.ReadAll(body)
	if err != nil || !bytes.Equal(raw, o.content) {
		return attachments.ObjectRef{}, attachments.ErrIntegrity
	}
	o.plan = plan
	o.frozen = attachments.ObjectRef{Key: plan.TargetKey, Version: "original-frozen", ETag: "frozen-etag", Bytes: int64(len(raw))}
	return o.frozen, nil
}
func (o *productObjects) Read(_ context.Context, ref attachments.ObjectRef) (io.ReadCloser, error) {
	if ref.Bytes != int64(len(o.content)) {
		return nil, attachments.ErrIntegrity
	}
	if ref.Version != "original-staging" && ref != o.frozen {
		return nil, attachments.ErrIntegrity
	}
	o.reads++
	return io.NopCloser(bytes.NewReader(o.content)), nil
}

type productObservedQueue struct {
	jobs.Queue
	cancel   context.CancelFunc
	archived []jobs.Message
	failure  error
}

func (q *productObservedQueue) Archive(ctx context.Context, msg jobs.Message) error {
	err := q.Queue.Archive(ctx, msg)
	if err != nil {
		q.failure = err
		q.cancel()
		return err
	}
	q.archived = append(q.archived, msg)
	if msg.Kind == "attachment_scan" {
		q.cancel()
	}
	return nil
}
func (q *productObservedQueue) Fail(ctx context.Context, msg jobs.Message, reason string, terminal bool) error {
	q.failure = errors.New("worker deferred " + msg.Kind + ": " + reason)
	defer q.cancel()
	return q.Queue.Fail(ctx, msg, reason, terminal)
}

func productAttachmentFixture(t *testing.T) (financeFixture, *db.CourseworkStore, *db.AttachmentStore, *attachments.Service, *productObjects, string) {
	return productAttachmentFixtureBudget(t, 20*time.Second)
}

func productAttachmentFixtureBudget(t *testing.T, budget time.Duration) (financeFixture, *db.CourseworkStore, *db.AttachmentStore, *attachments.Service, *productObjects, string) {
	t.Helper()
	f := exportFixture(t)
	if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_lawyerbano_jobs"); err != nil {
		t.Fatal(err)
	}
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	store := db.NewAttachmentStore(f.pool, course)
	material, err := course.CreateMaterial(f.ctx, f.session, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Shared queue material"})
	if err != nil {
		t.Fatal(err)
	}
	objects := &productObjects{content: []byte("The deed is recorded.\n")}
	dir := t.TempDir()
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	service, err := attachments.NewService(store, objects, &retryScanner{}, attachments.Options{TempDir: dir, UploadTTL: time.Hour, WorkTimeout: budget, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "desired", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}})
	if err != nil {
		t.Fatal(err)
	}
	return f, course, store, service, objects, material.MaterialID
}

func TestDisposableProductQueueAttachmentLifecycle(t *testing.T) {
	f, course, store, service, objects, material := productAttachmentFixture(t)
	upload, err := service.CreateUpload(f.ctx, f.session, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: int64(len(objects.content))})
	if err != nil {
		t.Fatal(err)
	}
	base := db.NewStore(f.pool, bytes.Repeat([]byte{8}, 32))
	released := db.NewProductQueue(db.NewMediaDiscoveryQueue(base, nil, false, false, false, false), course, true)
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	queue := &productObservedQueue{Queue: released, cancel: cancel}
	completion := uuid.NewString()
	handle := attachmentruntime.Route(service, nil)
	err = (jobs.Worker{Queue: queue, PollInterval: time.Millisecond, Handle: func(ctx context.Context, msg jobs.Message) error {
		if msg.ReadCount != 1 || msg.ID <= 0 {
			t.Fatal("delivery identity lost", msg)
		}
		if err := released.Archive(ctx, msg); !errors.Is(err, db.ErrStaleAttempt) {
			t.Fatal("premature attachment acknowledgement", err)
		}
		if err := handle(ctx, msg); err != nil {
			return err
		}
		if msg.OperationKey == upload.ID {
			if _, _, err := store.AuthorizePart(ctx, f.session, upload.ID, uuid.NewString(), attachments.PartInput{ExpectedRevision: 2, Number: 1}); err != nil {
				return err
			}
			_, err := service.CompleteUpload(ctx, f.session, upload.ID, completion, attachments.CompleteInput{ExpectedRevision: 2, Parts: []attachments.Part{{Number: 1, Bytes: int64(len(objects.content)), ETag: "original-part"}}})
			return err
		}
		return nil
	}}).Run(ctx)
	if !errors.Is(err, context.Canceled) || queue.failure != nil || len(queue.archived) != 3 {
		t.Fatal("shared worker did not complete lifecycle", err, queue.failure, queue.archived)
	}
	if queue.archived[0].OperationKey != upload.ID || queue.archived[1].OperationKey != completion || queue.archived[2].Kind != "attachment_scan" {
		t.Fatal("work association changed", queue.archived)
	}
	status, err := store.Upload(f.ctx, f.session, upload.ID)
	if err != nil || status.State != attachments.InspectionRequired || status.Receipt == nil || status.Receipt.ID != completion || status.Receipt.ReceivedAt.IsZero() || service.ReleaseReady() {
		t.Fatal("receipt or held inspection outcome", status, err)
	}
	if objects.begins != 1 || objects.completes != 1 || objects.reads != 3 {
		t.Fatal("unexpected local object effects", objects.begins, objects.completes, objects.reads)
	}
	var queued, archived, receipts int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs").Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.a_lawyerbano_jobs WHERE msg_id=ANY($1)", []int64{queue.archived[0].ID, queue.archived[1].ID, queue.archived[2].ID}).Scan(&archived); err != nil {
		t.Fatal(err)
	}
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.attachment_receipts WHERE upload_id=$1", upload.ID).Scan(&receipts); err != nil || queued != 0 || archived != 3 || receipts != 1 {
		t.Fatal("durable lifecycle accounting", queued, archived, receipts, err)
	}
}

func TestDisposableProductQueueAttachmentAvailability(t *testing.T) {
	f, course, _, service, objects, material := productAttachmentFixture(t)
	upload, err := service.CreateUpload(f.ctx, f.session, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: "notes.txt", Bytes: int64(len(objects.content))})
	if err != nil {
		t.Fatal(err)
	}
	base := db.NewStore(f.pool, bytes.Repeat([]byte{8}, 32))
	for _, q := range []jobs.Queue{base, db.NewLiveQueue(base, nil, false, false, false), db.NewMediaDiscoveryQueue(base, nil, false, false, false, false), db.NewProductQueue(db.NewLiveQueue(base, nil, false, false, false), course, false)} {
		if msg, err := q.Next(f.ctx); err != nil || msg != nil {
			t.Fatal("disabled reader spent attachment delivery", msg, err)
		}
	}
	var readCount int
	if err = f.owner.QueryRow(f.ctx, "SELECT q.read_ct FROM pgmq.q_lawyerbano_jobs q JOIN app.attachment_work w ON w.message_id=q.msg_id WHERE w.id=$1", upload.ID).Scan(&readCount); err != nil || readCount != 0 {
		t.Fatal("disabled poll spent delivery", readCount, err)
	}
	released := db.NewProductQueue(db.NewLiveQueue(base, nil, false, false, false), course, true)
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	if msg, err := released.Next(f.ctx); err != nil || msg != nil {
		t.Fatal("held reader spent delivery", msg, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	msg, err := released.Next(f.ctx)
	if err != nil || msg == nil || msg.OperationKey != upload.ID || msg.ReadCount != 1 {
		t.Fatal("provider-independent released reader", msg, err)
	}
	if err = released.Fail(f.ctx, *msg, "retry_exhausted", true); err != nil && !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal(err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", msg.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("terminal failure discarded unknown effect", count, err)
	}
}
