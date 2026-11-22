package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
)

// This readiness fixture isolates transfer authority, not scanner release proof.
type downloadWaitScanner struct{ attachments.Scanner }

func (downloadWaitScanner) ReleaseReady() bool { return true }

type downloadWaitObjects struct {
	attachments.ObjectStore
	stage   string
	entered chan string
	resume  chan struct{}
	mu      sync.Mutex
	bodies  []*downloadWaitBody
}

func (o *downloadWaitObjects) Read(ctx context.Context, _ attachments.ObjectRef) (io.ReadCloser, error) {
	b := &downloadWaitBody{ctx: ctx, reader: strings.NewReader("The deed is recorded.\n"), closed: make(chan struct{}), objects: o}
	o.mu.Lock()
	b.first = len(o.bodies) == 0
	o.bodies = append(o.bodies, b)
	o.mu.Unlock()
	if b.first && o.stage == "object" {
		o.entered <- "object"
		select {
		case <-o.resume:
		case <-ctx.Done():
			_ = b.Close()
			return nil, ctx.Err()
		}
	}
	return b, nil
}

type downloadWaitBody struct {
	ctx     context.Context
	reader  *strings.Reader
	objects *downloadWaitObjects
	first   bool
	reads   int
	closes  atomic.Int32
	closed  chan struct{}
}

func (b *downloadWaitBody) Read(p []byte) (int, error) {
	b.reads++
	stage := b.objects.stage
	if b.first && ((stage == "first" || stage == "prefix") && b.reads == 1 || stage == "after-prefix" && b.reads == 2) {
		b.objects.entered <- stage
		select {
		case <-b.objects.resume:
		case <-b.closed:
			return 0, io.ErrClosedPipe
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		}
	}
	return b.reader.Read(p)
}

func (b *downloadWaitBody) Close() error {
	if b.closes.Add(1) == 1 {
		close(b.closed)
	}
	return nil
}

type downloadWaitResponse struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *downloadWaitResponse) SetWriteDeadline(at time.Time) error { w.deadline = at; return nil }

func TestDisposableAttachmentDownloadAfterStorageWait(t *testing.T) {
	for _, tc := range []struct{ name, stage, change string }{
		{"session expiry during acquisition", "object", "expiry"},
		{"revocation during acquisition", "object", "revocation"},
		{"revocation during first body", "first", "revocation"},
		{"revocation during range prefix", "prefix", "revocation"},
		{"revocation during range body", "after-prefix", "revocation"},
		{"scan held during acquisition", "object", "scan"},
		{"recovery held during first body", "first", "recovery"},
		{"entitlement expired during acquisition", "object", "entitlement"},
		{"material replaced during first body", "first", "material"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, repository, receipt, revision := newDownloadFixture(t)
			objects := &downloadWaitObjects{stage: tc.stage, entered: make(chan string, 1), resume: make(chan struct{})}
			var release sync.Once
			unblock := func() { release.Do(func() { close(objects.resume) }) }
			defer unblock()
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			service, err := attachments.NewService(repository, objects, downloadWaitScanner{}, attachments.Options{
				TempDir: dir, FilesOrigin: "https://files.example.test", GrantKey: bytes.Repeat([]byte{17}, 32), GrantTTL: time.Minute,
				TransferTimeout: 4 * time.Second, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1,
				MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30,
				ScanPolicy: attachments.ScanPolicy{ConfigVersion: "transfer-authority-fixture", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: time.Hour, Formats: []string{"text/plain"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			grant, err := service.IssueDownload(f.ctx, f.session, receipt, uuid.NewString(), revision)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256([]byte(strings.TrimPrefix(grant.URL, "https://files.example.test/v1/downloads/")))
			handler := (&api.AttachmentOptions{Enabled: true, Service: service}).FilesHandler()
			ctx, cancel := context.WithTimeout(f.ctx, 6*time.Second)
			defer cancel()
			request := httptest.NewRequest(http.MethodGet, grant.URL, nil).WithContext(ctx)
			if tc.stage == "prefix" || tc.stage == "after-prefix" {
				request.Header.Set("Range", "bytes=4-8")
			}
			response := &downloadWaitResponse{ResponseRecorder: httptest.NewRecorder()}
			done := make(chan struct{})
			var aborted any
			go func() {
				defer close(done)
				defer func() { aborted = recover() }()
				handler.ServeHTTP(response, request)
			}()
			defer func() {
				unblock()
				cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("handler did not stop")
				}
			}()
			select {
			case stage := <-objects.entered:
				if stage != tc.stage {
					t.Fatal("wrong storage boundary", stage)
				}
			case <-done:
				t.Fatal("handler returned before intended storage wait")
			case <-time.After(time.Second):
				t.Fatal("handler did not reach intended storage wait")
			}
			objects.mu.Lock()
			body := objects.bodies[0]
			objects.mu.Unlock()
			deadline, ok := body.ctx.Deadline()
			if !ok || !deadline.After(time.Now()) {
				t.Fatal("original transfer deadline missing")
			}
			var before, after string
			if err := f.owner.QueryRow(ctx, "SELECT to_jsonb(g)::text FROM app.attachment_download_grants g WHERE token_hash=$1 AND consumed_at IS NOT NULL", hash[:]).Scan(&before); err != nil {
				t.Fatal("grant not consumed before wait", err)
			}
			var restore func()
			switch tc.change {
			case "expiry":
				var original, expires time.Time
				if err := f.owner.QueryRow(ctx, "SELECT idle_expires_at FROM app.identity_sessions WHERE id=$1", f.session.ID).Scan(&original); err != nil {
					t.Fatal(err)
				}
				if err := f.owner.QueryRow(ctx, "UPDATE app.identity_sessions SET idle_expires_at=clock_timestamp()+interval '50 milliseconds' WHERE id=$1 RETURNING idle_expires_at", f.session.ID).Scan(&expires); err != nil {
					t.Fatal(err)
				}
				time.Sleep(max(0, time.Until(expires)) + 10*time.Millisecond)
				var expired bool
				if err := f.owner.QueryRow(ctx, "SELECT clock_timestamp()>=idle_expires_at FROM app.identity_sessions WHERE id=$1", f.session.ID).Scan(&expired); err != nil || !expired {
					t.Fatal("session did not expire at reached wait", err)
				}
				restore = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET idle_expires_at=$2 WHERE id=$1", f.session.ID, original); err != nil {
						t.Fatal(err)
					}
				}
			case "revocation":
				if _, err := f.owner.Exec(ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
					t.Fatal(err)
				}
				restore = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=false WHERE id=$1", f.session.Account.ID); err != nil {
						t.Fatal(err)
					}
				}
			case "scan":
				var original string
				if err := f.owner.QueryRow(ctx, "SELECT scan_id FROM app.attachment_scan_heads WHERE receipt_id=$1", receipt).Scan(&original); err != nil {
					t.Fatal(err)
				}
				held := uuid.NewString()
				if _, err := f.owner.Exec(ctx, `INSERT INTO app.attachment_scan_attempts(id,work_id,upload_id,lease_generation,receipt_id,sha256,byte_length,state,evidence) SELECT $1,work_id,upload_id,2,receipt_id,sha256,byte_length,'inspection_required','{"fixture":"grant_authorization_only"}' FROM app.attachment_scan_attempts WHERE id=$2`, held, original); err != nil {
					t.Fatal(err)
				}
				if _, err := f.owner.Exec(ctx, "UPDATE app.attachment_scan_heads SET scan_id=$2,state='inspection_required' WHERE receipt_id=$1", receipt, held); err != nil {
					t.Fatal(err)
				}
				restore = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.attachment_scan_heads SET scan_id=$2,state='released' WHERE receipt_id=$1", receipt, original); err != nil {
						t.Fatal(err)
					}
				}
			case "recovery":
				if _, err := f.owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
					t.Fatal(err)
				}
				restore = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
						t.Fatal(err)
					}
				}
			case "entitlement":
				var purchased, expires time.Time
				if err := f.owner.QueryRow(ctx, "SELECT purchase_confirmed_at,access_expires_at FROM app.purchase_enrollments WHERE student_id=$1 AND batch_id=$2", f.session.Account.ID, f.request.BatchID).Scan(&purchased, &expires); err != nil {
					t.Fatal(err)
				}
				if _, err := f.owner.Exec(ctx, "UPDATE app.purchase_enrollments SET purchase_confirmed_at=clock_timestamp()-interval '6 years',access_expires_at=clock_timestamp()-interval '1 minute' WHERE student_id=$1 AND batch_id=$2", f.session.Account.ID, f.request.BatchID); err != nil {
					t.Fatal(err)
				}
				restore = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET purchase_confirmed_at=$3,access_expires_at=$4 WHERE student_id=$1 AND batch_id=$2", f.session.Account.ID, f.request.BatchID, purchased, expires); err != nil {
						t.Fatal(err)
					}
				}
			case "material":
				var material string
				if err := f.owner.QueryRow(ctx, "SELECT material_id FROM app.attachment_receipts WHERE id=$1", receipt).Scan(&material); err != nil {
					t.Fatal(err)
				}
				course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
				staff := f.actor(t, "super_admin")
				edited, err := course.EditMaterial(ctx, staff, material, uuid.NewString(), coursework.MaterialInput{ExpectedRevision: revision, Title: "Revised reading"})
				if err != nil {
					t.Fatal(err)
				}
				restore = func() {
					published, err := course.PublishMaterial(f.ctx, staff, material, uuid.NewString(), coursework.PublishInput{ExpectedRevision: edited.Revision, ReceiptIDs: []string{receipt}})
					if err != nil {
						t.Fatal(err)
					}
					revision = published.Revision
				}
			}
			unblock()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("download exceeded original bound", ctx.Err())
			}
			if aborted != nil {
				t.Fatal("handler aborted at target", aborted)
			}
			if response.Code != 404 || response.Header().Get("Content-Disposition") != "" || response.Body.String() != "File unavailable.\n" {
				t.Errorf("changed authority exposed file after %s wait: status=%d body=%q", tc.stage, response.Code, response.Body.String())
			}
			if body.closes.Load() != 1 || body.ctx.Err() == nil {
				t.Error("owned source not closed and canceled exactly once", body.closes.Load(), body.ctx.Err())
			}
			if current, _ := body.ctx.Deadline(); !current.Equal(deadline) || !response.deadline.IsZero() && !response.deadline.Equal(deadline) {
				t.Error("transfer deadline changed")
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT to_jsonb(g)::text FROM app.attachment_download_grants g WHERE token_hash=$1", hash[:]).Scan(&after); err != nil || after != before {
				t.Fatal("consumed grant changed after refusal", err)
			}
			restore()
			replay := &downloadWaitResponse{ResponseRecorder: httptest.NewRecorder()}
			handler.ServeHTTP(replay, request)
			if replay.Code != 404 {
				t.Fatal("spent grant revived", replay.Code)
			}
			fresh, err := service.IssueDownload(f.ctx, f.session, receipt, uuid.NewString(), revision)
			if err != nil {
				t.Fatal(err)
			}
			positive := &downloadWaitResponse{ResponseRecorder: httptest.NewRecorder()}
			next := httptest.NewRequest(http.MethodGet, fresh.URL, nil)
			want, status := "The deed is recorded.\n", 200
			if request.Header.Get("Range") != "" {
				next.Header.Set("Range", "bytes=4-8")
				want, status = "deed ", 206
			}
			handler.ServeHTTP(positive, next)
			if positive.Code != status || positive.Body.String() != want {
				t.Fatal("slot not reusable for fresh authorized transfer", positive.Code, positive.Body.String())
			}
			objects.mu.Lock()
			defer objects.mu.Unlock()
			if len(objects.bodies) != 2 || objects.bodies[1].closes.Load() != 1 {
				t.Fatal("unexpected object reads or close count", len(objects.bodies))
			}
		})
	}
}
