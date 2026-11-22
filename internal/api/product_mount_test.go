package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
)

func TestProductMountsWithoutDependencies(t *testing.T) {
	h := New(Options{})
	for _, path := range []string{"/v1/discussion-batches", "/v1/announcements", "/v1/staff/announcements", "/v1/staff/announcement-scopes?kind=batch", "/v1/coursework/batches", "/v1/materials/00000000-0000-4000-8000-000000000001", "/v1/assignments/00000000-0000-4000-8000-000000000001", "/v1/uploads/00000000-0000-4000-8000-000000000001", "/v1/notifications", "/v1/notifications/preferences"} {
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
	for _, key := range []string{"discussions", "announcements", "coursework", "assignments", "attachments", "notifications"} {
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
