package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type discussionHTTPRepo struct {
	discussions.Repository
	change  discussions.Change
	session identity.Session
	calls   int
}

func (f *discussionHTTPRepo) Change(_ context.Context, s identity.Session, c discussions.Change) (discussions.Receipt, error) {
	f.calls++
	f.change = c
	f.session = s
	return discussions.Receipt{QuestionID: financeTestID, Revision: 1}, nil
}
func TestDiscussionHTTPBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		csrf       bool
		want       int
	}{{"valid", `{"title":"Question","body":"Body"}`, true, 201}, {"role injection", `{"title":"Question","body":"Body","role":"super_admin"}`, true, 422}, {"empty", `{"title":"Question","body":""}`, true, 422}, {"duplicate", `{"title":"Question","body":"one","body":"two"}`, true, 422}, {"csrf", `{"title":"Question","body":"Body"}`, false, 403}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			repo := &discussionHTTPRepo{}
			r := chi.NewRouter()
			r.Use(requestID)
			MountDiscussions(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &DiscussionOptions{Repository: repo})
			request := httptest.NewRequest("POST", "/v1/batches/"+financeTestID+"/questions", strings.NewReader(tc.body))
			request.Header.Set("Origin", financeTestOrigin)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", financeTestKey)
			if tc.csrf {
				request.Header.Set("X-CSRF-Token", "csrf")
			}
			request.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, request)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if tc.want == 201 {
				if repo.calls != 1 || repo.change.BatchID != financeTestID || repo.change.Key != financeTestKey || repo.session.ID != "current-session" {
					t.Fatal("server binding lost", repo)
				}
			} else if repo.calls != 0 {
				t.Fatal("invalid input reached repository")
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("private response cacheable")
			}
		})
	}
}
func TestDiscussionsUnavailableWithoutDependencies(t *testing.T) {
	r := chi.NewRouter()
	MountDiscussions(r, nil, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/discussion-batches", nil))
	if w.Code != 503 {
		t.Fatal(w.Code, w.Body.String())
	}
}
