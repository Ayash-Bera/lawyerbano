package api

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type followupHTTPRepo struct {
	followup.Repository
	calls   int
	session identity.Session
	key     string
}

func (f *followupHTTPRepo) CreateExport(_ context.Context, s identity.Session, key string, in followup.ExportRequest) (followup.Export, error) {
	f.calls++
	f.session = s
	f.key = key
	return followup.Export{ID: key, Query: in.Query, Revision: 1}, nil
}
func TestFollowupHTTPBoundary(t *testing.T) {
	valid := `{"query":{"scope":{"kind":"platform"},"limit":25},"expected_revision":0}`
	for _, tc := range []struct {
		name, body string
		csrf       bool
		want       int
	}{{"valid", valid, true, 201}, {"role injection", strings.TrimSuffix(valid, "}") + `,"role":"super_admin"}`, true, 422}, {"duplicate", strings.TrimSuffix(valid, "}") + `,"expected_revision":0}`, true, 422}, {"nested duplicate", `{"query":{"scope":{"kind":"batch","kind":"platform"},"limit":25},"expected_revision":0}`, true, 422}, {"nested unknown", `{"query":{"scope":{"kind":"platform","role":"admin"},"limit":25},"expected_revision":0}`, true, 422}, {"missing csrf", valid, false, 403}, {"oversize", strings.Repeat("x", 40000), true, 413}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			repo := &followupHTTPRepo{}
			r := chi.NewRouter()
			MountFollowup(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &FollowupOptions{Repository: repo})
			req := httptest.NewRequest("POST", "/v1/staff/followup/contact-exports", strings.NewReader(tc.body))
			req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
			req.Header.Set("Origin", financeTestOrigin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", financeTestKey)
			if tc.csrf {
				req.Header.Set("X-CSRF-Token", "csrf")
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if tc.want == 201 {
				if repo.calls != 1 || repo.session.ID != "current-session" || repo.key != financeTestKey {
					t.Fatal("server authority/key lost")
				}
			} else if repo.calls != 0 {
				t.Fatal("invalid input reached repository")
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("private cache policy")
			}
		})
	}
}
func TestFollowupMissingConfiguration(t *testing.T) {
	r := chi.NewRouter()
	MountFollowup(r, nil, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/staff/followup/scopes", nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestFollowupRequiredCommandFields(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"contact-exports", `{"query":{"scope":{"kind":"platform"},"limit":25}}`},
		{"events/read", `{"query":{"scope":{"kind":"platform"},"limit":25},"event_id":"outbox:` + financeTestID + `","version":"` + strings.Repeat("a", 64) + `","expected_revision":0}`},
	} {
		f := newFinanceHTTPFixture()
		repo := &followupHTTPRepo{}
		r := chi.NewRouter()
		MountFollowup(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &FollowupOptions{Repository: repo})
		req := httptest.NewRequest("POST", "/v1/staff/followup/"+tc.path, strings.NewReader(tc.body))
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
		req.Header.Set("Origin", financeTestOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", "csrf")
		req.Header.Set("Idempotency-Key", financeTestKey)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 422 || repo.calls != 0 {
			t.Fatal("missing command field accepted", tc.path, w.Code)
		}
	}
}
