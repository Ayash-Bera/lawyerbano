package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/leads"
)

type publicCallbackFixture struct {
	calls int
	input leads.Input
	ip    string
	err   error
}

func (f *publicCallbackFixture) Create(_ context.Context, input leads.Input, ip string) (leads.Receipt, error) {
	f.calls++
	f.input, f.ip = input, ip
	return leads.Receipt{ID: "10000000-0000-4000-8000-000000000005", Status: "received"}, f.err
}

const callbackFixtureBody = `{"name":"Local Learner","phone":"9476261576","email":"learner@example.test","message":"Callback fixture message","course_slug":"law"}`

func callbackRequest(method, origin string) *http.Request {
	r := httptest.NewRequest(method, "/v1/callback-requests", strings.NewReader(callbackFixtureBody))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Forwarded-For", "198.51.100.99")
	r.Header.Set("X-Real-IP", "198.51.100.98")
	r.RemoteAddr = "192.0.2.24:1234"
	return r
}

func TestPublicCallbackAnonymousIntakeAndPrivacy(t *testing.T) {
	repo := &publicCallbackFixture{}
	var logs bytes.Buffer
	h := New(Options{Leads: repo, Origins: []string{"https://public.example.test"}, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, callbackRequest(http.MethodPost, "https://public.example.test"))
	if w.Code != http.StatusCreated || repo.calls != 1 || repo.ip != "192.0.2.24" || repo.input.Phone != "+919476261576" {
		t.Fatalf("intake status=%d calls=%d trusted origin=%v normalized=%v", w.Code, repo.calls, repo.ip == "192.0.2.24", repo.input.Phone == "+919476261576")
	}
	var response struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Data) != 2 || response.Data["id"] != "10000000-0000-4000-8000-000000000005" || response.Data["status"] != "received" {
		t.Fatal("expected only the intake receipt")
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("callback receipt must not be cached")
	}
	for _, private := range []string{repo.input.Name, "9476261576", repo.input.Email, repo.input.Message} {
		if strings.Contains(w.Body.String(), private) || strings.Contains(logs.String(), private) {
			t.Fatal("callback contact data disclosed in response or logs")
		}
	}
}

func TestPublicCallbackAccessAndRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, method, origin, remote string
		err                          error
		missing                      bool
		status, calls                int
	}{
		{"missing origin", http.MethodPost, "", "", nil, false, 403, 0},
		{"different origin", http.MethodPost, "https://other.example.test", "", nil, false, 403, 0},
		{"missing repository", http.MethodPost, "https://public.example.test", "", nil, true, 503, 0},
		{"untrusted remote", http.MethodPost, "https://public.example.test", "invalid", nil, false, 503, 0},
		{"unpublished course", http.MethodPost, "https://public.example.test", "", leads.ErrCourseUnavailable, false, 422, 1},
		{"rate limited", http.MethodPost, "https://public.example.test", "", leads.ErrRateLimited, false, 429, 1},
		{"storage unavailable", http.MethodPost, "https://public.example.test", "", errors.New("fixture private storage detail"), false, 503, 1},
		{"no public export", http.MethodGet, "https://public.example.test", "", nil, false, 405, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &publicCallbackFixture{err: tc.err}
			var logs bytes.Buffer
			o := Options{Origins: []string{"https://public.example.test"}, Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
			if !tc.missing {
				o.Leads = repo
			}
			r := callbackRequest(tc.method, tc.origin)
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			w := httptest.NewRecorder()
			New(o).ServeHTTP(w, r)
			if w.Code != tc.status || repo.calls != tc.calls {
				t.Fatalf("status=%d calls=%d", w.Code, repo.calls)
			}
			if tc.status == 429 && w.Header().Get("Retry-After") != "3600" {
				t.Fatal("existing callback rate limit changed")
			}
			if tc.err == leads.ErrCourseUnavailable && !strings.Contains(w.Body.String(), `"course_slug"`) {
				t.Fatal("missing course refusal field")
			}
			for _, private := range []string{"Local Learner", "9476261576", "learner@example.test", "Callback fixture message", "fixture private storage detail"} {
				if strings.Contains(w.Body.String(), private) || strings.Contains(logs.String(), private) {
					t.Fatal("private details disclosed on refusal")
				}
			}
		})
	}
}
