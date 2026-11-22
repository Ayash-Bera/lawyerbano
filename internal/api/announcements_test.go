package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type announcementHTTPRepo struct {
	announcements.Repository
	change announcements.Change
	calls  int
	scopes int
}

func (f *announcementHTTPRepo) Scopes(_ context.Context, _ identity.Session, kind string, q discussions.Query) (discussions.Page[announcements.ScopeChoice], error) {
	f.scopes++
	return discussions.Page[announcements.ScopeChoice]{Items: []announcements.ScopeChoice{{Scope: announcements.Scope{Kind: kind, ID: financeTestID}, Label: "Authorized audience"}}}, nil
}

func (f *announcementHTTPRepo) Change(_ context.Context, _ identity.Session, c announcements.Change) (announcements.Receipt, error) {
	f.change = c
	f.calls++
	return announcements.Receipt{ID: financeTestID, Revision: 1, Publication: &announcements.Publication{EventID: financeTestKey, Revision: 1, Category: c.Category, RecipientCount: 4, DeliveryStatus: "pending_delivery"}}, nil
}
func TestAnnouncementHTTPPublicationIntent(t *testing.T) {
	f := newFinanceHTTPFixture()
	repo := &announcementHTTPRepo{}
	r := chi.NewRouter()
	r.Use(requestID)
	MountAnnouncements(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &AnnouncementOptions{Repository: repo})
	for _, tc := range []struct {
		body string
		want int
	}{{`{"scope_kind":"batch","scope_id":"` + financeTestID + `","expected_revision":1,"category":"promotional"}`, 200}, {`{"scope_kind":"platform","scope_id":"` + financeTestID + `","expected_revision":1,"category":"operational"}`, 422}, {`{"scope_kind":"platform","scope_id":"","expected_revision":0,"category":"operational"}`, 422}, {`{"scope_kind":"platform","scope_id":"","expected_revision":1,"category":"operational","recipients":["someone"]}`, 422}, {`{"scope_kind":"platform","scope_id":"","expected_revision":1}`, 422}, {`{"scope_kind":"platform","scope_id":"","expected_revision":1,"category":"transactional"}`, 422}} {
		req := httptest.NewRequest("POST", "/v1/staff/announcements/"+financeTestID+"/publish", strings.NewReader(tc.body))
		req.Header.Set("Origin", financeTestOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", "csrf")
		req.Header.Set("Idempotency-Key", financeTestKey)
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatal(w.Code, w.Body.String())
		}
		if tc.want == 200 && !strings.Contains(w.Body.String(), `"delivery_status":"pending_delivery"`) {
			t.Fatal("outbox called delivery success", w.Body.String())
		}
	}
	if repo.calls != 1 || repo.change.ID != financeTestID || repo.change.Scope.ID != financeTestID || repo.change.Category != "promotional" {
		t.Fatal("publication binding", repo)
	}
}

func TestAnnouncementHTTPScopesMissingDependency(t *testing.T) {
	r := chi.NewRouter()
	MountAnnouncements(r, nil, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/staff/announcement-scopes?kind=batch", nil))
	if w.Code != 503 {
		t.Fatalf("missing chooser dependency status=%d", w.Code)
	}
}

func TestAnnouncementHTTPScopesBoundedQuery(t *testing.T) {
	f := newFinanceHTTPFixture()
	repo := &announcementHTTPRepo{}
	r := chi.NewRouter()
	MountAnnouncements(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts}, &AnnouncementOptions{Repository: repo})
	for _, tc := range []struct {
		query  string
		status int
	}{{"kind=batch&limit=1", 200}, {"kind=class", 422}, {"kind=batch&limit=101", 422}, {"kind=batch&kind=course", 422}, {"kind=batch&hidden=true", 422}, {"kind=batch&scope_id=" + financeTestID, 422}} {
		req := httptest.NewRequest("GET", "/v1/staff/announcement-scopes?"+tc.query, nil)
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatal(tc.query, w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("private chooser cache policy")
		}
	}
	if repo.scopes != 1 {
		t.Fatal("invalid query reached repository", repo.scopes)
	}
}
