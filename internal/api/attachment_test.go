package api

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
	"net/http"
	"os"
	"testing"
	"time"
)

type attachmentHTTPRepository struct {
	attachments.Repository
	calls         int
	session       identity.Session
	resource, key string
}

func (r *attachmentHTTPRepository) CreateUpload(_ context.Context, s identity.Session, id, key string, _ attachments.UploadInput, _ attachments.UploadLimits) (attachments.Upload, error) {
	r.calls++
	r.session = s
	r.resource = id
	r.key = key
	return attachments.Upload{ID: key, State: "initiated", Revision: 1}, nil
}
func (r *attachmentHTTPRepository) CompleteUpload(_ context.Context, s identity.Session, id, key string, _ attachments.CompleteInput, _ time.Duration) (attachments.Upload, error) {
	r.calls++
	r.session = s
	r.resource = id
	r.key = key
	return attachments.Upload{ID: id, State: attachments.Finalizing, Revision: 3}, nil
}

func (r *attachmentHTTPRepository) Uploads(_ context.Context, s identity.Session, id, _ string, _ int) (attachments.UploadPage, error) {
	r.calls++
	r.session = s
	r.resource = id
	r.key = scheduleKey
	return attachments.UploadPage{Uploads: []attachments.Upload{{ID: scheduleKey, State: "initiated", Revision: 1}}}, nil
}

type attachmentHTTPObjects struct{ attachments.ObjectStore }
type attachmentHTTPScanner struct{ attachments.Scanner }

func TestAttachmentMountedUploadBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, body, path, role, method string
		enabled                        bool
		change                         func(*http.Request)
		status, calls                  int
	}{
		{name: "own upload list", method: "GET", path: "/v1/materials/" + scheduleID + "/uploads", role: "instructor", enabled: true, status: 200, calls: 1},
		{name: "learner cannot list private uploads", method: "GET", path: "/v1/materials/" + scheduleID + "/uploads", role: "student", enabled: true, status: 403},
		{name: "create pending", path: "/v1/materials/" + scheduleID + "/uploads", body: `{"expected_revision":1,"filename":"notes.txt","bytes":3}`, role: "instructor", enabled: true, status: 202, calls: 1},
		{name: "learner cannot upload", path: "/v1/materials/" + scheduleID + "/uploads", body: `{"expected_revision":1,"filename":"notes.txt","bytes":3}`, role: "student", enabled: true, status: 403},
		{name: "disabled", path: "/v1/materials/" + scheduleID + "/uploads", body: `{"expected_revision":1,"filename":"notes.txt","bytes":3}`, role: "instructor", status: 503},
		{name: "csrf", path: "/v1/materials/" + scheduleID + "/uploads", body: `{"expected_revision":1,"filename":"notes.txt","bytes":3}`, role: "instructor", enabled: true, change: func(r *http.Request) { r.Header.Del("X-CSRF-Token") }, status: 403},
		{name: "complete pending", path: "/v1/uploads/" + scheduleID + "/complete", body: `{"expected_revision":2,"parts":[{"number":1,"bytes":3,"etag":"original"}]}`, role: "instructor", enabled: true, status: 202, calls: 1},
		{name: "duplicate nested etag", path: "/v1/uploads/" + scheduleID + "/complete", body: `{"expected_revision":2,"parts":[{"number":1,"bytes":3,"etag":"first","etag":"second"}]}`, role: "instructor", enabled: true, status: 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &attachmentHTTPRepository{}
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			service, err := attachments.NewService(repo, attachmentHTTPObjects{}, attachmentHTTPScanner{}, attachments.Options{TempDir: dir, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "desired", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: time.Hour, Formats: []string{"text/plain"}}})
			if err != nil {
				t.Fatal(err)
			}
			auth := &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}
			accounts := &accountsFixture{account: models.Account{ID: scheduleOther, Role: tc.role, ProfileComplete: true, EmailVerified: true}}
			router := chi.NewRouter()
			router.Use(requestID)
			(&AttachmentOptions{Enabled: tc.enabled, Service: service}).Mount(router, &IdentityOptions{Service: auth, Accounts: accounts, FrontendOrigin: scheduleOrigin})
			changes := []func(*http.Request){}
			if tc.change != nil {
				changes = append(changes, tc.change)
			}
			method := tc.method
			if method == "" {
				method = "POST"
			}
			response := liveHTTPRequest(router, method, tc.path, tc.body, changes...)
			liveHTTPResponse(t, response, tc.status)
			if repo.calls != tc.calls {
				t.Fatal("unexpected repository call", repo.calls)
			}
			if tc.calls > 0 && (repo.session.ID != scheduleFourth || repo.resource != scheduleID || repo.key != scheduleKey) {
				t.Fatal("identity/resource binding lost")
			}
		})
	}
}
