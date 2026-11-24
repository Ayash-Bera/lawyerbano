package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func TestIsolatedFilesCompositionKeepsRequestsOutsideApplication(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		status       int
		app          bool
	}{
		{"held attachment", "https://files.example.test/v1/downloads/private-token", 503, false},
		{"held certificate same host", "https://files.example.test/v1/certificate-files/private-token", 503, false},
		{"unknown file path", "https://files.example.test/health/live", 404, false},
		{"wrong port", "https://files.example.test:8443/v1/downloads/private-token", 404, false},
		{"trailing host dot", "https://files.example.test./v1/downloads/private-token", 404, false},
		{"wrong host", "https://app.example.test/v1/downloads/private-token", 404, false},
		{"financial application download", "https://app.example.test/v1/downloads/00000000-0000-4000-8000-000000000001", 503, true},
		{"encoded path", "https://files.example.test/v1/downloads/%70rivate-token", 404, false},
		{"application route", "https://app.example.test/health/live", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			app := New(Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
			repo := &downloadHTTPRepository{}
			service := newDownloadHTTPService(t, repo)
			handler, err := IsolatedFilesHost(app, IsolatedFilesOptions{Attachments: &AttachmentOptions{Service: service}, CertificateOrigin: "https://files.example.test", AppOrigins: []string{"https://app.example.test"}})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", tc.target, nil))
			if w.Code != tc.status || repo.calls != 0 || (logs.Len() > 0) != tc.app {
				t.Fatalf("routing status=%d repository=%d app log=%t", w.Code, repo.calls, logs.Len() > 0)
			}
			if bytes.Contains(logs.Bytes(), []byte("private-token")) {
				t.Fatal("file credential reached application logging")
			}
		})
	}
}

func TestIsolatedFilesCompositionDeliversThroughOriginalGrantChecks(t *testing.T) {
	repo := &downloadHTTPRepository{}
	digest := sha256.Sum256([]byte("<html>file</html>"))
	repo.source = attachments.DownloadSource{Filename: "page.html", Receipt: attachments.Receipt{ID: scheduleID, UploadID: scheduleKey, Binding: attachments.Binding{Purpose: attachments.Material, OwnerID: scheduleOther, BatchID: scheduleFourth, MaterialID: scheduleID}, ReceivedAt: time.Now().Add(-time.Minute), Object: attachments.FrozenObject{Key: "frozen/" + scheduleKey + "/" + scheduleID, ETag: "original", SHA256: hex.EncodeToString(digest[:]), Bytes: 17}}}
	service := newDownloadHTTPService(t, repo)
	grant, err := service.IssueDownload(context.Background(), identity.Session{ID: scheduleFourth}, scheduleID, scheduleKey, 1)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	handler, err := IsolatedFilesHost(New(Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))}), IsolatedFilesOptions{Attachments: &AttachmentOptions{Enabled: true, Service: service}, CertificateOrigin: "https://files.example.test", AppOrigins: []string{"https://app.example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	for attempt, status := range []int{http.StatusOK, http.StatusNotFound} {
		w := deadlineRecorder{httptest.NewRecorder()}
		handler.ServeHTTP(w, httptest.NewRequest("GET", grant.URL, nil))
		if w.Code != status || repo.calls != 1 || logs.Len() != 0 {
			t.Fatalf("grant attempt %d status=%d calls=%d app logs=%d", attempt, w.Code, repo.calls, logs.Len())
		}
		if attempt == 0 && w.Body.String() != "<html>file</html>" {
			t.Fatal("file host lost the original bytes")
		}
	}
}

func TestIsolatedFilesCompositionRejectsUnsafeOrigins(t *testing.T) {
	for _, origin := range []string{"http://files.example.test", "https://files.example.test/path", "https://files.example.test?token=value", "https://user@files.example.test", "https://FILES.example.test", "https://files.example.test.", "https://*.example.test", "https://app.example.test:8443"} {
		t.Run(origin, func(t *testing.T) {
			_, err := IsolatedFilesHost(http.NotFoundHandler(), IsolatedFilesOptions{CertificateOrigin: origin, AppOrigins: []string{"https://app.example.test"}})
			if err == nil {
				t.Fatal("unsafe file origin accepted")
			}
		})
	}
}
