package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/go-chi/chi/v5"
)

type teachingHTTPRepo struct {
	calls        int
	session      identity.Session
	batch, class string
	query        teaching.Query
	err          error
}

func (s *teachingHTTPRepo) note(ctx context.Context, session identity.Session, q teaching.Query) {
	s.calls++
	s.session = session
	s.query = q
	if _, ok := ctx.Deadline(); !ok {
		panic("missing request budget")
	}
}
func (s *teachingHTTPRepo) Batches(ctx context.Context, session identity.Session, q teaching.Query) (teaching.Page[teaching.Batch], error) {
	s.note(ctx, session, q)
	return teaching.Page[teaching.Batch]{Items: []teaching.Batch{}}, s.err
}
func (s *teachingHTTPRepo) Classes(ctx context.Context, session identity.Session, q teaching.Query) (teaching.Page[teaching.Class], error) {
	s.note(ctx, session, q)
	return teaching.Page[teaching.Class]{Items: []teaching.Class{}}, s.err
}
func (s *teachingHTTPRepo) BatchRoster(ctx context.Context, session identity.Session, batch string, q teaching.Query) (teaching.RosterPage, error) {
	s.note(ctx, session, q)
	s.batch = batch
	return teaching.RosterPage{BatchID: batch}, s.err
}
func (s *teachingHTTPRepo) ClassRoster(ctx context.Context, session identity.Session, batch, class string, q teaching.Query) (teaching.RosterPage, error) {
	s.note(ctx, session, q)
	s.batch, s.class = batch, class
	return teaching.RosterPage{BatchID: batch, ClassID: &class}, s.err
}

func TestTeachingHTTPBoundary(t *testing.T) {
	base := "/v1/teaching"
	for _, tc := range []struct {
		path string
		want int
	}{
		{base + "/batches", 200}, {base + "/classes?limit=50&cursor=" + financeTestKey, 200},
		{base + "/batches/" + financeTestID + "/roster", 200},
		{base + "/batches/" + financeTestID + "/classes/" + financeTestKey + "/roster", 200},
		{base + "/batches/bad/roster", 422}, {base + "/batches?limit=0", 422}, {base + "/batches?limit=51", 422},
		{base + "/batches?limit=20&limit=1", 422}, {base + "/batches?limit=", 422}, {base + "/batches?cursor=", 422},
		{base + "/batches?role=super_admin", 422}, {base + "/batches?export=true", 422},
		{base + "/batches?limit=20;role=admin", 422}, {base + "/batches?cursor=%zz", 422},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			repo := &teachingHTTPRepo{}
			r := chi.NewRouter()
			r.Use(requestID)
			MountTeaching(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts}, &TeachingOptions{Repository: repo})
			req := httptest.NewRequest("GET", tc.path, nil)
			req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("cacheable roster")
			}
			if tc.want == 200 {
				if repo.calls != 1 || repo.session.ID != "current-session" {
					t.Fatal("missing authenticated session", repo)
				}
				if strings.Contains(tc.path, "/roster") && repo.batch != financeTestID {
					t.Fatal("batch binding", repo)
				}
				if strings.Contains(tc.path, "/classes/") && repo.class != financeTestKey {
					t.Fatal("class binding", repo)
				}
			} else if repo.calls != 0 {
				t.Fatal("invalid request reached store")
			}
		})
	}
}

func TestTeachingHTTPErrorsAndNoWrites(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{teaching.ErrNotFound, 404}, {identity.ErrForbidden, 403}, {identity.ErrSessionStale, 401}, {teaching.ErrUnavailable, 503},
	} {
		f := newFinanceHTTPFixture()
		repo := &teachingHTTPRepo{err: tc.err}
		r := chi.NewRouter()
		r.Use(requestID)
		MountTeaching(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts}, &TeachingOptions{Repository: repo})
		req := httptest.NewRequest("GET", "/v1/teaching/batches", nil)
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatal(tc.err, w.Code, w.Body.String())
		}
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/v1/teaching/batches", nil))
		if w.Code != 405 {
			t.Fatal("write route", w.Code)
		}
	}
	for _, repo := range []teaching.Repository{nil, (*teachingHTTPRepo)(nil)} {
		r := chi.NewRouter()
		MountTeaching(r, nil, &TeachingOptions{Repository: repo})
		for _, path := range []string{"/v1/teaching/batches", "/v1/teaching/classes", "/v1/teaching/batches/" + financeTestID + "/roster", "/v1/teaching/batches/" + financeTestID + "/classes/" + financeTestKey + "/roster"} {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != 503 {
				t.Fatal("missing dependency", w.Code)
			}
		}
	}
}
