package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type certificateHTTPRepo struct {
	certificates.Repository
	calls  int
	change certificates.Change
	err    error
	batch  string
	family string
}

func TestCertificateExhaustedRemainsUnsettled(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/batches/"+financeTestID+"/certificates/finalizations", nil)
	certificateError(w, r, certificates.ErrExhausted)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "reconciliation_required") || strings.Contains(w.Body.String(), "operation_id") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func (f *certificateHTTPRepo) Progress(_ context.Context, _ identity.Session, batch string, _ certificates.Query) (certificates.ProgressPage, error) {
	f.calls++
	f.batch = batch
	return certificates.ProgressPage{Items: []certificates.Progress{}}, f.err
}
func (f *certificateHTTPRepo) History(_ context.Context, _ identity.Session, batch, family string, _ certificates.Query) (certificates.HistoryPage, error) {
	f.calls++
	f.batch = batch
	f.family = family
	return certificates.HistoryPage{Items: []certificates.HistoryEntry{}}, f.err
}

func (f *certificateHTTPRepo) Change(_ context.Context, _ identity.Session, c certificates.Change) (certificates.Receipt, error) {
	f.calls++
	f.change = c
	return certificates.Receipt{OperationID: c.Key, ResourceID: c.Key, Revision: 1, State: "confirmed"}, f.err
}
func (f *certificateHTTPRepo) Verify(_ context.Context, _ string) (certificates.PublicVerification, error) {
	f.calls++
	return certificates.PublicVerification{Name: "TEST ONLY Learner", Course: "TEST ONLY Course", Batch: "TEST ONLY Batch", IssuedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Status: "revoked"}, f.err
}

type certificateRateFixture struct {
	err   error
	calls int
}

func (f *certificateRateFixture) AllowCertificateRequest(context.Context, string, string) error {
	f.calls++
	return f.err
}

type certificateDownloadFixture struct {
	calls    int
	err      error
	filename string
}

func (f *certificateDownloadFixture) Redeem(context.Context, string) (certificates.Download, error) {
	f.calls++
	name := f.filename
	if name == "" {
		name = "certificate-LB-C-" + strings.Repeat("A", 32) + ".pdf"
	}
	return certificates.Download{PDF: []byte("%PDF-1.7\nTEST ONLY"), Filename: name}, f.err
}
func TestCertificateHTTPAuthorityAndClosedBody(t *testing.T) {
	body := `{"expected_revision":0,"curriculum_sha256":"` + strings.Repeat("a", 64) + `","completion_date":"2026-01-01"}`
	for _, tc := range []struct {
		name, role, body string
		csrf             bool
		want             int
	}{{"super admin", "super_admin", body, true, 200}, {"admin", "admin", body, true, 403}, {"instructor", "instructor", body, true, 403}, {"student", "student", body, true, 403}, {"csrf", "super_admin", body, false, 403}, {"counts injected", "super_admin", strings.TrimSuffix(body, "}") + `,"present":10}`, true, 422}, {"duplicate revision", "super_admin", strings.TrimSuffix(body, "}") + `,"expected_revision":1}`, true, 422}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			f.accounts.account.Role = tc.role
			repo := &certificateHTTPRepo{}
			r := chi.NewRouter()
			r.Use(requestID)
			MountCertificates(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &CertificateOptions{Repository: repo})
			req := httptest.NewRequest("POST", "/v1/batches/"+financeTestID+"/certificates/finalizations", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", financeTestOrigin)
			req.Header.Set("Idempotency-Key", financeTestKey)
			if tc.csrf {
				req.Header.Set("X-CSRF-Token", "csrf")
			}
			req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if (repo.calls == 1) != (tc.want == 200) {
				t.Fatal("incorrect repository call", repo.calls)
			}
			if tc.want == 200 && (repo.change.Key != financeTestKey || repo.change.BatchID != financeTestID || repo.change.Kind != "finalize") {
				t.Fatal(repo.change)
			}
		})
	}
}
func TestCertificatePublicMinimalAndBounded(t *testing.T) {
	for _, tc := range []struct {
		name             string
		repoErr, rateErr error
		want             int
	}{{"revoked status", nil, nil, 200}, {"unknown", certificates.ErrNotFound, nil, 404}, {"held", certificates.ErrRecovery, nil, 503}, {"rate", nil, certificates.ErrRateLimited, 429}} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &certificateHTTPRepo{err: tc.repoErr}
			rate := &certificateRateFixture{err: tc.rateErr}
			r := chi.NewRouter()
			r.Use(requestID)
			MountCertificates(r, nil, &CertificateOptions{Repository: repo, RateLimiter: rate})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/public/certificates/"+strings.Repeat("A", 43), nil))
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("X-Robots-Tag") == "" {
				t.Fatal("public cache/privacy headers")
			}
			if tc.want == 200 {
				var body struct {
					Data map[string]any `json:"data"`
				}
				if json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Data) != 5 {
					t.Fatal(w.Body.String())
				}
				for _, key := range []string{"name", "course", "batch", "issued_at", "status"} {
					if _, ok := body.Data[key]; !ok {
						t.Fatal(key)
					}
				}
			}
			if tc.rateErr != nil && repo.calls != 0 {
				t.Fatal("rate denial reached repository")
			}
		})
	}
}
func TestCertificateFilesBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, host, header, value string
		want                      int
	}{{"attachment", "files.test", "", "", 200}, {"wrong host", "app.test", "", "", 503}, {"cookie", "files.test", "Cookie", "lb_session=TEST", 404}, {"bearer", "files.test", "Authorization", "Bearer TEST", 404}, {"range", "files.test", "Range", "bytes=0-5", 404}} {
		t.Run(tc.name, func(t *testing.T) {
			download := &certificateDownloadFixture{}
			h := CertificateFilesHandler(&CertificateOptions{Downloader: download, RateLimiter: &certificateRateFixture{}, FilesOrigin: "https://files.test"})
			req := httptest.NewRequest("GET", "https://"+tc.host+"/v1/certificate-files/"+strings.Repeat("A", 43), nil)
			if tc.header != "" {
				req.Header.Set(tc.header, tc.value)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if (download.calls == 1) != (tc.want == 200) {
				t.Fatal("invalid grant reached downloader")
			}
			if tc.want == 200 && (w.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;") || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Set-Cookie") != "") {
				t.Fatal(w.Header())
			}
		})
	}
}
func TestCertificateMissingDependenciesRefuse(t *testing.T) {
	r := chi.NewRouter()
	MountCertificates(r, nil, nil)
	for _, path := range []string{"/v1/certificates", "/v1/public/certificates/" + strings.Repeat("A", 43)} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 503 {
			t.Fatal(path, w.Code)
		}
	}
}
func TestCertificatePrivateProgressHistoryRoutes(t *testing.T) {
	for _, path := range []string{"/v1/certificate-progress", "/v1/batches/" + financeTestID + "/certificate-progress", "/v1/batches/" + financeTestID + "/certificate-families/" + financeTestKey + "/history"} {
		f := newFinanceHTTPFixture()
		repo := &certificateHTTPRepo{}
		r := chi.NewRouter()
		r.Use(requestID)
		MountCertificates(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &CertificateOptions{Repository: repo})
		request := httptest.NewRequest("GET", path+"?limit=20", nil)
		request.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, request)
		if w.Code != 200 || repo.calls != 1 {
			t.Fatal(path, w.Code, w.Body.String())
		}
		if strings.Contains(path, "/batches/") && repo.batch != financeTestID {
			t.Fatal("batch binding", repo.batch)
		}
		if strings.HasSuffix(path, "/history") && repo.family != financeTestKey {
			t.Fatal("family binding", repo.family)
		}
		bad := httptest.NewRequest("GET", path+"?limit=20&limit=30", nil)
		bad.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
		w = httptest.NewRecorder()
		r.ServeHTTP(w, bad)
		if w.Code != 422 || repo.calls != 1 {
			t.Fatal("unbounded query", w.Code)
		}
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code == 200 || repo.calls != 1 {
			t.Fatal("anonymous private progress", w.Code)
		}
	}
}
