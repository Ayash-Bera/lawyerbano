package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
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
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

type submissionReaderFixture struct {
	f                        financeFixture
	course                   *db.CourseworkStore
	store                    *db.AttachmentStore
	staff                    identity.Session
	submission               coursework.SubmissionOperation
	receipt, materialReceipt string
	materialRevision         uint64
}

func newSubmissionReaderFixture(t *testing.T) submissionReaderFixture {
	t.Helper()
	f, store, material, materialRevision := newDownloadFixture(t)
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	staff := f.actor(t, "super_admin")
	now := time.Now().UTC().Truncate(time.Microsecond)
	a, err := course.CreateAssignment(f.ctx, staff, f.request.BatchID, uuid.NewString(), coursework.AssignmentInput{Title: "Submission download", Instructions: "Explain the exception.", OpensAt: now.Add(-time.Minute), DueAt: now.Add(time.Hour), MaximumMarks: "10"})
	if err != nil {
		t.Fatal(err)
	}
	a, err = course.PublishAssignment(f.ctx, staff, a.AssignmentID, uuid.NewString(), 1)
	if err != nil {
		t.Fatal(err)
	}
	u, r, scan := uuid.NewString(), uuid.NewString(), uuid.NewString()
	digest := sha256.Sum256([]byte("abc"))
	if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,assignment_id,assignment_revision,purpose,filename,expected_bytes,expires_at) VALUES($1,$2,$3,$4,$5,$6,'submission','answer.txt',3,clock_timestamp()+interval '1 hour')`, u, f.session.Account.ID, f.session.ID, f.request.BatchID, a.AssignmentID, a.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,assignment_id,assignment_revision,purpose,object_key,object_etag,sha256,byte_length) VALUES($1,$2,$3,$4,$5,$6,'submission',$7,'frozen',$8,3)`, r, u, f.session.Account.ID, f.request.BatchID, a.AssignmentID, a.Revision, "frozen/"+u+"/"+scan, digest[:]); err != nil {
		t.Fatal(err)
	}
	submission, err := course.CommitSubmission(f.ctx, f.session, a.AssignmentID, uuid.NewString(), coursework.SubmissionInput{AssignmentRevision: a.Revision, Receipts: []string{r}})
	if err != nil {
		t.Fatal("actual manifest commit", err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_scan','scan',1,20000)`, scan, u); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_scan_attempts(id,work_id,upload_id,lease_generation,receipt_id,sha256,byte_length,state,evidence,released_at) VALUES($1,$1,$2,1,$3,$4,3,'released','{"fixture":"submission_reader_only"}',clock_timestamp()+interval '1 millisecond')`, scan, u, r, digest[:]); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_scan_heads(receipt_id,scan_id,state) VALUES($1,$2,'released')`, r, scan); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `UPDATE app.attachment_uploads SET state='released',revision=revision+1 WHERE id=$1`, u); err != nil {
		t.Fatal(err)
	}
	return submissionReaderFixture{f, course, store, staff, submission, r, material, materialRevision}
}

func TestDisposableSubmissionReaderGrantLifecycle(t *testing.T) {
	g := newSubmissionReaderFixture(t)
	f := g.f
	uploadKey := uuid.NewString()
	input := attachments.UploadInput{ExpectedRevision: g.submission.AssignmentRevision, Filename: "next.txt", Bytes: 3}
	limits := attachments.UploadLimits{TTL: time.Minute, WorkTimeout: 10 * time.Second, AccountBytes: 1 << 30, BatchBytes: 1 << 30}
	upload, err := g.store.CreateSubmissionUpload(f.ctx, f.session, g.submission.AssignmentID, uploadKey, input, limits)
	if err != nil || upload.Binding.AssignmentRevision != g.submission.AssignmentRevision || upload.Binding.Purpose != attachments.Submission {
		t.Fatal("original upload producer", upload, err)
	}
	again, err := g.store.CreateSubmissionUpload(f.ctx, f.session, g.submission.AssignmentID, uploadKey, input, limits)
	if err != nil || again.Binding != upload.Binding || again.ID != upload.ID {
		t.Fatal("upload replay changed original binding", err)
	}
	operation := uuid.NewString()
	hash := sha256.Sum256([]byte(operation))
	grant, err := g.store.IssueSubmissionDownload(f.ctx, f.session, g.submission.SubmissionID, g.receipt, operation, 1, hash, time.Minute)
	if err != nil || grant.State != "issued" {
		t.Fatal("current issue", grant, err)
	}
	if _, err = g.store.IssueDownload(f.ctx, f.session, g.materialReceipt, operation, g.materialRevision, hash, time.Minute); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("material/submission operation collision", err)
	}
	prior, err := g.store.SubmissionDownloadOperation(f.ctx, f.session, g.submission.SubmissionID, operation)
	if err != nil || prior != grant {
		t.Fatal("original recovery", prior, err)
	}
	source, err := g.store.RedeemDownload(f.ctx, hash)
	if err != nil || source.Receipt.Binding.AssignmentRevision != g.submission.AssignmentRevision || source.AuthorityUntil.IsZero() {
		t.Fatal("current redemption", err)
	}
	if err = g.store.RevalidateDownload(f.ctx, source); err != nil {
		t.Fatal("current revalidation", err)
	}
	if _, err = g.store.RedeemDownload(f.ctx, hash); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatal("reused consumed grant", err)
	}
	prior, err = g.store.SubmissionDownloadOperation(f.ctx, f.session, g.submission.SubmissionID, operation)
	if err != nil || prior.State != "consumed" {
		t.Fatal("consumed recovery", err)
	}
	if _, err = g.store.IssueSubmissionDownload(f.ctx, f.session, g.submission.SubmissionID, g.receipt, operation, 1, hash, time.Minute); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("recovery minted replacement", err)
	}
	for _, change := range []func(*attachments.DownloadSource){func(s *attachments.DownloadSource) { s.Receipt.Binding.AssignmentRevision++ }, func(s *attachments.DownloadSource) {
		s.Redemption.ConsumedAt = s.Redemption.ConsumedAt.Add(time.Microsecond)
	}, func(s *attachments.DownloadSource) { s.Receipt.Object.ETag = "other" }} {
		changed := source
		change(&changed)
		if err = g.store.RevalidateDownload(f.ctx, changed); err == nil {
			t.Fatal("changed original redemption accepted")
		}
	}
	shortID := uuid.NewString()
	shortHash := sha256.Sum256([]byte(shortID))
	short, err := g.store.IssueSubmissionDownload(f.ctx, f.session, g.submission.SubmissionID, g.receipt, shortID, 1, shortHash, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(max(0, time.Until(short.ExpiresAt)) + time.Millisecond)
	if _, err = g.store.RedeemDownload(f.ctx, shortHash); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatal("expired grant redeemed", err)
	}
	prior, err = g.store.SubmissionDownloadOperation(f.ctx, f.session, g.submission.SubmissionID, shortID)
	if err != nil || prior.State != "expired" {
		t.Fatal("expired original outcome lost", err)
	}
	materialHash := sha256.Sum256([]byte(uuid.NewString()))
	if _, err = g.store.IssueDownload(f.ctx, f.session, g.materialReceipt, uuid.NewString(), g.materialRevision, materialHash, time.Minute); err != nil {
		t.Fatal("material issue changed", err)
	}
	if _, err = g.store.RedeemDownload(f.ctx, materialHash); err != nil {
		t.Fatal("material dispatch changed", err)
	}
}

func TestDisposableSubmissionReaderScopeWaitAndRestoration(t *testing.T) {
	g := newSubmissionReaderFixture(t)
	f := g.f
	instructor := f.actor(t, "instructor")
	scope := func(end *time.Time) {
		t.Helper()
		var course string
		var revision uint64
		if err := f.owner.QueryRow(f.ctx, `SELECT c.id,c.revision FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE b.id=$1`, f.request.BatchID).Scan(&course, &revision); err != nil {
			t.Fatal(err)
		}
		_, err := f.accounts.CatalogueChange(f.ctx, g.staff, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_create", CourseID: course, ExpectedRevision: revision, Reason: "Submission reader scope fixture", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "batch", ID: f.request.BatchID}, StartsAt: time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond), ExpiresAt: end}})
		if err != nil {
			t.Fatal(err)
		}
	}
	end := time.Now().Add(2 * time.Second).UTC().Truncate(time.Microsecond)
	scope(&end)
	issue := func() (string, [32]byte) {
		t.Helper()
		id := uuid.NewString()
		hash := sha256.Sum256([]byte(id))
		if _, err := g.store.IssueSubmissionDownload(f.ctx, instructor, g.submission.SubmissionID, g.receipt, id, 1, hash, time.Minute); err != nil {
			t.Fatal("current instructor issue", err)
		}
		return id, hash
	}
	_, control := issue()
	original, err := g.store.RedeemDownload(f.ctx, control)
	if err != nil {
		t.Fatal("current instructor redemption", err)
	}
	_, blocked := issue()
	lock, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if _, err = lock.Exec(f.ctx, `SELECT token_hash FROM app.attachment_download_grants WHERE token_hash=$1 FOR UPDATE`, blocked[:]); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := g.store.RedeemDownload(ctx, blocked); done <- err }()
	reached := false
	for time.Now().Before(end) {
		if err = lock.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&reached); err != nil {
			t.Fatal(err)
		}
		if reached {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !reached || !time.Now().Before(end) {
		t.Fatal("grant wait not reached under current scope")
	}
	t.Log("reached grant lock while instructor scope current")
	select {
	case err = <-done:
		if err == nil || time.Now().Before(end) {
			t.Fatal("scope wait did not expire at original bound", err)
		}
	case <-ctx.Done():
		t.Fatal("scope wait exceeded bound")
	}
	if err = lock.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	var consumed *time.Time
	if err = f.owner.QueryRow(f.ctx, `SELECT consumed_at FROM app.attachment_download_grants WHERE token_hash=$1`, blocked[:]).Scan(&consumed); err != nil || consumed != nil {
		t.Fatal("expired wait consumed credential", err)
	}
	if err = g.store.RevalidateDownload(f.ctx, original); err == nil {
		t.Fatal("expired original revalidated")
	}
	scope(nil)
	_, fresh := issue()
	if _, err = g.store.RedeemDownload(f.ctx, fresh); err != nil {
		t.Fatal("new instructor assignment did not restore current control", err)
	}
	if err = g.store.RevalidateDownload(f.ctx, original); err == nil {
		t.Fatal("new scope revived original transfer")
	}
	t.Log("new assignment restored current control; original transfer remains expired")
}

func (g submissionReaderFixture) instructorScope(t *testing.T, actor identity.Session, end *time.Time) string {
	t.Helper()
	var course string
	var revision uint64
	if err := g.f.owner.QueryRow(g.f.ctx, `SELECT c.id,c.revision FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE b.id=$1`, g.f.request.BatchID).Scan(&course, &revision); err != nil {
		t.Fatal(err)
	}
	out, err := g.f.accounts.CatalogueChange(g.f.ctx, g.staff, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_create", CourseID: course, ExpectedRevision: revision, Reason: "Submission transfer scope fixture", Assignment: catalog.InstructorAssignment{AccountID: actor.Account.ID, Scope: models.Scope{Kind: "batch", ID: g.f.request.BatchID}, StartsAt: time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond), ExpiresAt: end}})
	if err != nil {
		t.Fatal(err)
	}
	if err = g.f.accounts.CheckHistory(g.f.ctx); err != nil {
		t.Fatal("assignment receipt not confirmed", err)
	}
	return out.ResourceID
}

type submissionReaderWaitObjects struct{ downloadWaitObjects }

func (o *submissionReaderWaitObjects) Read(ctx context.Context, _ attachments.ObjectRef) (io.ReadCloser, error) {
	b := &downloadWaitBody{ctx: ctx, reader: strings.NewReader("abc"), closed: make(chan struct{}), objects: &o.downloadWaitObjects}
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

type submissionReaderWaitRepository struct {
	*db.AttachmentStore
	mu     sync.Mutex
	checks []error
	source attachments.DownloadSource
}

func (r *submissionReaderWaitRepository) RedeemDownload(ctx context.Context, hash [32]byte) (attachments.DownloadSource, error) {
	source, err := r.AttachmentStore.RedeemDownload(ctx, hash)
	r.mu.Lock()
	r.source = source
	r.mu.Unlock()
	return source, err
}

func (r *submissionReaderWaitRepository) RevalidateDownload(ctx context.Context, source attachments.DownloadSource) error {
	err := r.AttachmentStore.RevalidateDownload(ctx, source)
	r.mu.Lock()
	r.checks = append(r.checks, err)
	r.mu.Unlock()
	return err
}

type submissionReaderWaitResponse struct {
	*downloadWaitResponse
	status    atomic.Int32
	fileBytes atomic.Int64
}

func (w *submissionReaderWaitResponse) WriteHeader(status int) {
	w.status.Store(int32(status))
	w.downloadWaitResponse.WriteHeader(status)
}

func (w *submissionReaderWaitResponse) Write(p []byte) (int, error) {
	if w.status.Load() == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.downloadWaitResponse.Write(p)
	if status := w.status.Load(); status == http.StatusOK || status == http.StatusPartialContent {
		w.fileBytes.Add(int64(n))
	}
	return n, err
}

func TestDisposableSubmissionReaderInstructorStorageWait(t *testing.T) {
	for _, stage := range []string{"object", "prefix"} {
		for _, change := range []string{"current", "revoked", "expired"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				g := newSubmissionReaderFixture(t)
				f := g.f
				actor := f.actor(t, "instructor")
				var expires time.Time
				if err := f.owner.QueryRow(f.ctx, `SELECT clock_timestamp()`).Scan(&expires); err != nil {
					t.Fatal(err)
				}
				lifetime := time.Hour
				if change == "expired" {
					lifetime = 2 * time.Second
				}
				expires = expires.Add(lifetime)
				scopeID := g.instructorScope(t, actor, &expires)
				view, err := g.course.Submission(f.ctx, actor, g.submission.SubmissionID)
				if err != nil || view.Status != "ready" || len(view.Files) != 1 || view.Files[0].ReceiptID != g.receipt {
					t.Fatal("current instructor manifest prerequisite", err)
				}
				objects := &submissionReaderWaitObjects{downloadWaitObjects{stage: stage, entered: make(chan string, 1), resume: make(chan struct{})}}
				var once sync.Once
				resume := func() { once.Do(func() { close(objects.resume) }) }
				defer resume()
				dir := t.TempDir()
				if err = os.Chmod(dir, 0700); err != nil {
					t.Fatal(err)
				}
				repository := &submissionReaderWaitRepository{AttachmentStore: g.store}
				service, err := attachments.NewService(repository, objects, downloadWaitScanner{}, attachments.Options{
					TempDir: dir, FilesOrigin: "https://files.example.test", GrantKey: bytes.Repeat([]byte{23}, 32), GrantTTL: time.Minute, TransferTimeout: 4 * time.Second,
					UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30,
					ScanPolicy: attachments.ScanPolicy{ConfigVersion: "submission-reader-wait-fixture", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: time.Hour, Formats: []string{"text/plain"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				operation := uuid.NewString()
				grant, err := service.IssueSubmissionDownload(f.ctx, actor, view.ID, g.receipt, operation, view.Revision)
				if err != nil {
					t.Fatal("current instructor issue prerequisite", err)
				}
				token := strings.TrimPrefix(grant.URL, "https://files.example.test/v1/downloads/")
				hash := sha256.Sum256([]byte(token))
				handler := (&api.AttachmentOptions{Enabled: true, Service: service}).FilesHandler()
				ctx, cancel := context.WithTimeout(f.ctx, 6*time.Second)
				defer cancel()
				request := httptest.NewRequest(http.MethodGet, grant.URL, nil).WithContext(ctx)
				if stage == "prefix" {
					request.Header.Set("Range", "bytes=1-2")
				}
				response := &submissionReaderWaitResponse{downloadWaitResponse: &downloadWaitResponse{ResponseRecorder: httptest.NewRecorder()}}
				done := make(chan any, 1)
				go func() { defer func() { done <- recover() }(); handler.ServeHTTP(response, request) }()
				settled := false
				defer func() {
					resume()
					cancel()
					if !settled {
						select {
						case <-done:
						case <-time.After(time.Second):
							t.Error("owned transfer did not settle")
						}
					}
				}()
				select {
				case reached := <-objects.entered:
					if reached != stage {
						t.Fatal("wrong storage boundary", reached)
					}
				case result := <-done:
					settled = true
					t.Fatal("transfer returned before intended wait", result)
				case <-time.After(time.Second):
					t.Fatal("storage boundary not reached")
				}
				if response.status.Load() != 0 || response.fileBytes.Load() != 0 {
					t.Fatal("response started before storage boundary")
				}
				objects.mu.Lock()
				body := objects.bodies[0]
				objects.mu.Unlock()
				deadline, ok := body.ctx.Deadline()
				if !ok || !deadline.After(time.Now()) || deadline.After(expires) {
					t.Fatal("original transfer deadline not bounded by current scope")
				}
				current, err := f.accounts.SessionByToken(ctx, actor.AccessHash)
				if err != nil || current.ID != actor.ID || current.Generation != actor.Generation {
					t.Fatal("session not current at reached wait", err)
				}
				original, err := service.SubmissionDownloadOperation(ctx, actor, view.ID, operation)
				if err != nil || original.State != "consumed" || original.SubmissionRevision != view.Revision || original.ReceiptID != g.receipt {
					t.Fatal("consumed grant not current at reached wait", err)
				}
				snapshot := func(query string, args ...any) string {
					t.Helper()
					var out string
					if err := f.owner.QueryRow(f.ctx, query, args...).Scan(&out); err != nil {
						t.Fatal(err)
					}
					return out
				}
				grantQuery := `SELECT to_jsonb(g)::text FROM app.attachment_download_grants g WHERE token_hash=$1 AND consumed_at IS NOT NULL`
				sessionQuery := `SELECT to_jsonb(s)::text FROM app.identity_sessions s WHERE id=$1`
				inventoryQuery := `SELECT coalesce(jsonb_agg(to_jsonb(g) ORDER BY token_hash),'[]'::jsonb)::text FROM app.attachment_download_grants g WHERE submission_id=$1`
				scopeQuery := `SELECT to_jsonb(i)::text FROM app.instructor_assignments i WHERE id=$1`
				grantBefore := snapshot(grantQuery, hash[:])
				sessionBefore := snapshot(sessionQuery, actor.ID)
				inventoryBefore := snapshot(inventoryQuery, view.ID)
				scopeBefore := snapshot(scopeQuery, scopeID)
				var scopeCurrent bool
				if err = f.owner.QueryRow(ctx, `SELECT starts_at<=clock_timestamp() AND clock_timestamp()<expires_at AND revoked_at IS NULL FROM app.instructor_assignments WHERE id=$1`, scopeID).Scan(&scopeCurrent); err != nil || !scopeCurrent {
					t.Fatal("original scope not current at reached wait", err)
				}
				t.Log("reached", stage, "with current instructor, original grant and scope")
				if change == "revoked" {
					var course string
					var revision uint64
					if err = f.owner.QueryRow(ctx, `SELECT c.id,c.revision FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE b.id=$1`, view.BatchID).Scan(&course, &revision); err != nil {
						t.Fatal(err)
					}
					revoke := uuid.NewString()
					if _, err = f.accounts.CatalogueChange(ctx, g.staff, catalog.Change{OperationID: revoke, Kind: "assignment_revoke", CourseID: course, AssignmentID: scopeID, ExpectedRevision: revision, Reason: "Reached submission transfer scope ended"}); err != nil {
						t.Fatal("coherent scope revocation", err)
					}
					if err = f.accounts.CheckHistory(ctx); err != nil {
						t.Fatal("revocation evidence not confirmed", err)
					}
					scopeBefore = snapshot(`SELECT to_jsonb(i)::text FROM app.instructor_assignments i WHERE id=$1 AND operation_id=$2 AND revoked_at IS NOT NULL`, scopeID, revoke)
				}
				if ctx.Err() != nil || !time.Now().Before(deadline) {
					t.Fatal("setup consumed original transfer lifetime", ctx.Err())
				}
				if change != "expired" {
					resume()
				}
				select {
				case result := <-done:
					settled = true
					if result != nil {
						t.Fatal("handler panic", result)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("held transfer exceeded original authority bound")
				}
				if change == "expired" {
					if !errors.Is(body.ctx.Err(), context.DeadlineExceeded) || ctx.Err() != nil {
						t.Fatal("wrong cancellation cause", body.ctx.Err(), ctx.Err())
					}
					var expired bool
					if err = f.owner.QueryRow(ctx, `SELECT clock_timestamp()>=expires_at AND revoked_at IS NULL FROM app.instructor_assignments WHERE id=$1`, scopeID).Scan(&expired); err != nil || !expired {
						t.Fatal("natural scope expiry not observed", err)
					}
				}
				resume()
				if current, err = f.accounts.SessionByToken(ctx, actor.AccessHash); err != nil || current.ID != actor.ID || current.Generation != actor.Generation {
					t.Fatal("scope change affected session prerequisite", err)
				}
				repository.mu.Lock()
				checks := append([]error(nil), repository.checks...)
				source := repository.source
				repository.mu.Unlock()
				if change == "current" {
					if len(checks) != 2 || checks[0] != nil || checks[1] != nil {
						t.Fatal("current DB revalidation control refused", checks)
					}
					want, status := "abc", http.StatusOK
					if stage == "prefix" {
						want, status = "bc", http.StatusPartialContent
					}
					if response.Code != status || response.Body.String() != want || response.fileBytes.Load() != int64(len(want)) {
						t.Fatal("current reached-wait transfer refused", response.Code)
					}
				} else {
					wantChecks, wantStatus := 1, http.StatusNotFound
					if stage == "prefix" {
						wantChecks = 2
					}
					if change == "expired" {
						wantChecks--
						if stage == "prefix" {
							wantStatus = http.StatusServiceUnavailable
						}
					}
					if len(checks) != wantChecks || change == "revoked" && !errors.Is(checks[len(checks)-1], identity.ErrForbidden) || change == "expired" && len(checks) == 1 && checks[0] != nil {
						t.Fatal("expected post-wait DB or deadline refusal not reached", checks)
					}
					if response.Code != wantStatus || response.Header().Get("Content-Disposition") != "" || response.fileBytes.Load() != 0 || response.Body.String() != "File unavailable.\n" {
						t.Fatal("stale attachment response escaped", response.Code)
					}
					denied, err := service.SubmissionDownloadOperation(f.ctx, actor, view.ID, operation)
					if !errors.Is(err, identity.ErrForbidden) || denied != (attachments.SubmissionGrantOutcome{}) {
						t.Fatal("ended scope recovered metadata", err)
					}
					issued, err := service.IssueSubmissionDownload(f.ctx, actor, view.ID, g.receipt, uuid.NewString(), view.Revision)
					if !errors.Is(err, identity.ErrForbidden) || issued != (attachments.SubmissionDownloadGrant{}) {
						t.Fatal("ended scope minted grant", err)
					}
				}
				if body.closes.Load() != 1 {
					t.Fatal("stream not closed exactly once", body.closes.Load())
				}
				if after, _ := body.ctx.Deadline(); after != deadline {
					t.Fatal("original transfer deadline changed")
				}
				if snapshot(grantQuery, hash[:]) != grantBefore || snapshot(inventoryQuery, view.ID) != inventoryBefore || snapshot(sessionQuery, actor.ID) != sessionBefore || snapshot(scopeQuery, scopeID) != scopeBefore {
					t.Fatal("delivery or recovery changed original grant, session or scope")
				}
				if change != "current" {
					if restored := g.instructorScope(t, actor, nil); restored == scopeID || snapshot(scopeQuery, scopeID) != scopeBefore {
						t.Fatal("restoration rewrote original scope")
					}
				}
				if change == "expired" && g.store.RevalidateDownload(f.ctx, source) == nil {
					t.Fatal("new scope extended original transfer")
				}
				if recovered, err := service.SubmissionDownloadOperation(f.ctx, actor, view.ID, operation); err != nil || recovered != original {
					t.Fatal("restored original consumed metadata changed", err)
				}
				spent, err := service.RedeemDownload(f.ctx, token)
				if !errors.Is(err, attachments.ErrNotFound) || spent.Body != nil || spent.Filename != "" || spent.Size != 0 || !spent.Deadline.IsZero() {
					t.Fatal("spent token returned reusable transfer", err)
				}
				if snapshot(grantQuery, hash[:]) != grantBefore || snapshot(inventoryQuery, view.ID) != inventoryBefore || snapshot(sessionQuery, actor.ID) != sessionBefore {
					t.Fatal("restored recovery changed original grant or session")
				}
				for _, rangeValue := range []string{"", "bytes=1-2"} {
					fresh, err := service.IssueSubmissionDownload(f.ctx, actor, view.ID, g.receipt, uuid.NewString(), view.Revision)
					if err != nil {
						t.Fatal("restored current issue", err)
					}
					req := httptest.NewRequest(http.MethodGet, fresh.URL, nil).WithContext(f.ctx)
					req.Header.Set("Range", rangeValue)
					out := &downloadWaitResponse{ResponseRecorder: httptest.NewRecorder()}
					handler.ServeHTTP(out, req)
					want, status := "abc", http.StatusOK
					if rangeValue != "" {
						want, status = "bc", http.StatusPartialContent
					}
					if out.Code != status || out.Body.String() != want || out.Header().Get("Content-Type") != "application/octet-stream" || out.Header().Get("Cache-Control") != "private, no-store" {
						t.Fatal("restored transfer or slot reuse refused", out.Code)
					}
				}
				t.Log("settled", stage, change, "and verified fresh full and range transfers")
			})
		}
	}
}
