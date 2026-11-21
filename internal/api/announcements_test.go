package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type announcementHTTPRepo struct {
	announcements.Repository
	change announcements.Change
	calls  int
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
