package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
)

func TestProductMountsWithoutDependencies(t *testing.T) {
	h := New(Options{})
	for _, path := range []string{"/v1/discussion-batches", "/v1/announcements", "/v1/staff/announcements", "/v1/staff/announcement-scopes?kind=batch", "/v1/coursework/batches", "/v1/materials/00000000-0000-4000-8000-000000000001", "/v1/assignments/00000000-0000-4000-8000-000000000001", "/v1/uploads/00000000-0000-4000-8000-000000000001", "/v1/notifications", "/v1/notifications/preferences", "/v1/teaching/batches", "/v1/teaching/classes", "/v1/teaching/batches/" + financeTestID + "/roster", "/v1/teaching/batches/" + financeTestID + "/classes/" + financeTestKey + "/roster"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("unconfigured mounted workflow: %s status %d", path, w.Code)
			}
		})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/capabilities", nil))
	var response struct {
		Data map[string]bool `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"discussions", "announcements", "coursework", "assignments", "attachments", "notifications", "instructor_roster"} {
		value, present := response.Data[key]
		if !present || value {
			t.Fatal("missing dependency advertised workflow", key, value, present)
		}
	}
}

func TestProductAssignmentCapability(t *testing.T) {
	f := newFinanceHTTPFixture()
	account := &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}
	account.SetReady(true)
	payment := &PaymentOptions{Repository: &paymentRepoFixture{}}
	payment.SetReady(true)
	for _, tc := range []struct {
		name       string
		repository coursework.Repository
		want       bool
	}{
		{"materials_only", &courseworkHTTPRepository{}, false},
		{"assignments", &assignmentHTTPRepository{}, true},
		{"typed_nil", (*assignmentHTTPRepository)(nil), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := &CourseworkOptions{Enabled: true, Repository: tc.repository}
			h := New(Options{Identity: account, Payments: payment, Coursework: options})
			flags := liveCapabilities(t, h)
			value, present := flags["assignments"]
			if !present || value != tc.want || flags["attachments"] || flags["live_classes"] || flags["checkout"] {
				t.Fatal("assignment availability does not match its mounted repository", flags)
			}
			options.Enabled = false
			if liveCapabilities(t, h)["assignments"] {
				t.Fatal("disabled coursework advertised assignments")
			}
			options.Enabled = true
			payment.SetReady(false)
			if liveCapabilities(t, h)["assignments"] {
				t.Fatal("unverified finance advertised assignments")
			}
			payment.SetReady(true)
		})
	}
}

func TestProductTeachingMount(t *testing.T) {
	f := newFinanceHTTPFixture()
	account := &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}
	account.SetReady(true)
	payment := &PaymentOptions{Repository: &paymentRepoFixture{}}
	payment.SetReady(true)
	repo := &teachingHTTPRepo{}
	options := Options{Identity: account, Payments: payment, Teaching: &TeachingOptions{Repository: repo}}
	h := New(options)
	if flags := liveCapabilities(t, h); !flags["instructor_roster"] || flags["live_classes"] || flags["checkout"] {
		t.Fatal("teaching availability coupled to provider effects", flags)
	}
	for _, path := range []string{"/v1/teaching/batches", "/v1/teaching/classes", "/v1/teaching/batches/" + financeTestID + "/roster", "/v1/teaching/batches/" + financeTestID + "/classes/" + financeTestKey + "/roster"} {
		for _, signedIn := range []bool{false, true} {
			req := httptest.NewRequest("GET", path, nil)
			want := 401
			before := repo.calls
			if signedIn {
				req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
				want = 200
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("central teaching route", path, w.Code, w.Body.String())
			}
			if signedIn && (repo.calls != before+1 || repo.session.ID != "current-session") || !signedIn && repo.calls != before {
				t.Fatal("teaching read lost current authentication", repo)
			}
		}
	}
	payment.SetReady(false)
	if liveCapabilities(t, h)["instructor_roster"] {
		t.Fatal("unverified finance advertised teaching")
	}
	payment.SetReady(true)
	account.SetReady(false)
	if liveCapabilities(t, h)["instructor_roster"] {
		t.Fatal("unverified identity advertised teaching")
	}
	account.SetReady(true)
	options.Teaching.Repository = (*teachingHTTPRepo)(nil)
	h = New(options)
	if liveCapabilities(t, h)["instructor_roster"] {
		t.Fatal("typed nil advertised teaching")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/teaching/batches", nil))
	if w.Code != 503 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("typed nil teaching dependency", w.Code)
	}
}

func TestProductFollowupMount(t *testing.T) {
	h := New(Options{})
	flags := liveCapabilities(t, h)
	if value, present := flags["followup"]; !present || value {
		t.Fatal("missing dependency must report followup unavailable", flags)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/staff/followup/scopes", nil))
	if w.Code != 503 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("missing followup dependency", w.Code, w.Header())
	}
	f := newFinanceHTTPFixture()
	account := &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}
	account.SetReady(true)
	payment := &PaymentOptions{Repository: &paymentRepoFixture{}}
	payment.SetReady(true)
	repo := &followupHTTPRepo{}
	options := Options{Identity: account, Payments: payment, Origins: []string{financeTestOrigin}, Followup: &FollowupOptions{Repository: repo}}
	h = New(options)
	flags = liveCapabilities(t, h)
	if !flags["followup"] || flags["live_classes"] || flags["checkout"] {
		t.Fatal("followup availability coupled to provider effects", flags)
	}
	req := httptest.NewRequest("POST", "/v1/staff/followup/contact-exports", strings.NewReader(`{"query":{"scope":{"kind":"platform"},"limit":25},"expected_revision":0}`))
	req.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
	req.Header.Set("Origin", financeTestOrigin)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", "csrf")
	req.Header.Set("Idempotency-Key", financeTestKey)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 201 || repo.calls != 1 || repo.session.ID != "current-session" || repo.key != financeTestKey || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("central followup route lost original authority", w.Code, repo, w.Header())
	}
	payment.SetReady(false)
	if liveCapabilities(t, h)["followup"] {
		t.Fatal("unverified finance advertised followup")
	}
	payment.SetReady(true)
	account.SetReady(false)
	if liveCapabilities(t, h)["followup"] {
		t.Fatal("unverified identity advertised followup")
	}
	account.SetReady(true)
	options.Followup.Repository = (*followupHTTPRepo)(nil)
	h = New(options)
	if liveCapabilities(t, h)["followup"] {
		t.Fatal("typed nil repository advertised followup")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/staff/followup/scopes", nil))
	if w.Code != 503 {
		t.Fatal("typed nil followup dependency", w.Code)
	}
}

func TestProductNotificationMount(t *testing.T) {
	f := newFinanceHTTPFixture()
	account := &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}
	account.SetReady(true)
	payment := &PaymentOptions{Repository: &paymentRepoFixture{}}
	payment.SetReady(true)
	h := New(Options{Identity: account, Payments: payment, Notifications: &NotificationOptions{Repository: &notificationHTTPRepo{}}})
	if flags := liveCapabilities(t, h); !flags["notifications"] || flags["checkout"] || flags["live_classes"] {
		t.Fatal("notification availability coupled to provider effects", flags)
	}
	for _, path := range []string{"/v1/notifications", "/v1/notifications/preferences"} {
		for _, signedIn := range []bool{true, false} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			want := http.StatusUnauthorized
			if signedIn {
				r.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
				want = http.StatusOK
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("shared private mount", path, w.Code, w.Body.String())
			}
		}
	}
	payment.SetReady(false)
	if liveCapabilities(t, h)["notifications"] {
		t.Fatal("unverified finance advertised inbox")
	}
}
