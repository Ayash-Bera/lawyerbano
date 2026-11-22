package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

type downloadHTTPRepository struct {
	attachments.Repository
	hash    [32]byte
	source  attachments.DownloadSource
	calls   int
	session identity.Session
}

func (r *downloadHTTPRepository) IssueDownload(_ context.Context, s identity.Session, receipt, operation string, revision uint64, hash [32]byte, ttl time.Duration) (attachments.DownloadGrant, error) {
	r.hash = hash
	r.session = s
	return attachments.DownloadGrant{ReceiptID: receipt, ExpiresAt: time.Now().Add(ttl)}, nil
}
func (r *downloadHTTPRepository) RedeemDownload(_ context.Context, hash [32]byte) (attachments.DownloadSource, error) {
	if r.calls > 0 || hash != r.hash {
		return attachments.DownloadSource{}, attachments.ErrNotFound
	}
	r.calls++
	return r.source, nil
}
func (r *downloadHTTPRepository) RevalidateDownload(context.Context, attachments.DownloadSource) error {
	return nil
}

type downloadHTTPObjects struct{ attachments.ObjectStore }

func (downloadHTTPObjects) Read(context.Context, attachments.ObjectRef) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("<html>file</html>")), nil
}

type downloadHTTPScanner struct{ attachments.Scanner }

func (downloadHTTPScanner) ReleaseReady() bool { return true }

type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

func TestFilesHandlerOneUseRangeAndHeaders(t *testing.T) {
	for _, tc := range []struct {
		name, host, cookie, authorization, rangeValue, method string
		status                                                int
		body                                                  string
		calls                                                 int
	}{
		{name: "attachment", host: "files.example.test", status: 200, body: "<html>file</html>", calls: 1},
		{name: "range", host: "files.example.test", rangeValue: "bytes=6-9", status: 206, body: "file", calls: 1},
		{name: "suffix", host: "files.example.test", rangeValue: "bytes=-7", status: 206, body: "</html>", calls: 1},
		{name: "multi range", host: "files.example.test", rangeValue: "bytes=0-1,3-4", status: 416, calls: 1},
		{name: "cookie refused", host: "files.example.test", cookie: "session=unexpected", status: 400},
		{name: "authorization refused", host: "files.example.test", authorization: "Bearer unexpected", status: 400},
		{name: "foreign host", host: "app.example.test", status: 404},
		{name: "head cannot consume", host: "files.example.test", method: "HEAD", status: 405},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &downloadHTTPRepository{}
			digest := sha256.Sum256([]byte("<html>file</html>"))
			repo.source = attachments.DownloadSource{Filename: "page.html", Receipt: attachments.Receipt{ID: scheduleID, UploadID: scheduleKey, Binding: attachments.Binding{Purpose: attachments.Material, OwnerID: scheduleOther, BatchID: scheduleFourth, MaterialID: scheduleID}, ReceivedAt: time.Now().Add(-time.Minute), Object: attachments.FrozenObject{Key: "frozen/" + scheduleKey + "/" + scheduleID, ETag: "original", SHA256: hex.EncodeToString(digest[:]), Bytes: 17}}}
			service := newDownloadHTTPService(t, repo)
			grant, err := service.IssueDownload(context.Background(), identity.Session{ID: scheduleFourth}, scheduleID, scheduleKey, 1)
			if err != nil {
				t.Fatal(err)
			}
			handler := (&AttachmentOptions{Enabled: true, Service: service}).FilesHandler()
			method := tc.method
			if method == "" {
				method = "GET"
			}
			request := httptest.NewRequest(method, grant.URL, nil)
			request.Host = tc.host
			request.Header.Set("Cookie", tc.cookie)
			request.Header.Set("Authorization", tc.authorization)
			request.Header.Set("Range", tc.rangeValue)
			response := deadlineRecorder{httptest.NewRecorder()}
			handler.ServeHTTP(response, request)
			if response.Code != tc.status || repo.calls != tc.calls {
				t.Fatal("status or consumption", response.Code, repo.calls, response.Body.String())
			}
			for key, want := range map[string]string{"Cache-Control": "private, no-store", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"} {
				if response.Header().Get(key) != want {
					t.Fatal("missing protection", key, response.Header())
				}
			}
			if tc.body != "" {
				if response.Body.String() != tc.body || response.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(response.Header().Get("Content-Disposition"), "attachment;") {
					t.Fatal("unsafe file response", response.Header(), response.Body.String())
				}
				replay := deadlineRecorder{httptest.NewRecorder()}
				handler.ServeHTTP(replay, request)
				if replay.Code != 404 {
					t.Fatal("one-use grant replay", replay.Code)
				}
			}
		})
	}
}
func newDownloadHTTPService(t *testing.T, repo *downloadHTTPRepository) *attachments.Service {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	service, err := attachments.NewService(repo, downloadHTTPObjects{}, downloadHTTPScanner{}, attachments.Options{TempDir: dir, FilesOrigin: "https://files.example.test", GrantKey: bytes.Repeat([]byte{17}, 32), GrantTTL: time.Minute, TransferTimeout: time.Second, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "transport-fixture", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: time.Hour, Formats: []string{"text/plain"}}})
	if err != nil {
		t.Fatal(err)
	}
	return service
}
func TestDownloadGrantMountedAuthenticatedMutation(t *testing.T) {
	for _, csrf := range []bool{false, true} {
		repo := &downloadHTTPRepository{}
		service := newDownloadHTTPService(t, repo)
		router := chi.NewRouter()
		router.Use(requestID)
		auth := &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}
		account := &accountsFixture{account: models.Account{ID: scheduleOther, Role: "student", ProfileComplete: true, EmailVerified: true}}
		(&AttachmentOptions{Enabled: true, Service: service}).Mount(router, &IdentityOptions{Service: auth, Accounts: account, FrontendOrigin: scheduleOrigin})
		response := liveHTTPRequest(router, "POST", "/v1/files/"+scheduleID+"/download-grants", `{"expected_revision":1}`, func(r *http.Request) {
			if !csrf {
				r.Header.Del("X-CSRF-Token")
			}
		})
		expected := 403
		if csrf {
			expected = 201
		}
		liveHTTPResponse(t, response, expected)
		if csrf && repo.session.ID != scheduleFourth {
			t.Fatal("stored session binding missing")
		}
	}
}

func TestFilesHandlerRealServerSetsTransferDeadline(t *testing.T) {
	repo := &downloadHTTPRepository{}
	digest := sha256.Sum256([]byte("<html>file</html>"))
	repo.source = attachments.DownloadSource{Filename: "page.html", Receipt: attachments.Receipt{ID: scheduleID, UploadID: scheduleKey, Binding: attachments.Binding{Purpose: attachments.Material, OwnerID: scheduleOther, BatchID: scheduleFourth, MaterialID: scheduleID}, ReceivedAt: time.Now().Add(-time.Minute), Object: attachments.FrozenObject{Key: "frozen/" + scheduleKey + "/" + scheduleID, ETag: "original", SHA256: hex.EncodeToString(digest[:]), Bytes: 17}}}
	service := newDownloadHTTPService(t, repo)
	grant, err := service.IssueDownload(context.Background(), identity.Session{ID: scheduleFourth}, scheduleID, scheduleKey, 1)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer((&AttachmentOptions{Enabled: true, Service: service}).FilesHandler())
	defer server.Close()
	target := server.URL + strings.TrimPrefix(grant.URL, "https://files.example.test")
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "files.example.test"
	client := server.Client()
	client.Timeout = 2 * time.Second
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 || string(body) != "<html>file</html>" {
		t.Fatal("real bounded handler response", response.StatusCode, string(body), err)
	}
}
