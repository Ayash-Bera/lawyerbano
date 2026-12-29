package db_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/google/uuid"
)

func TestAssessmentRecoveryPreviewRoutes(t *testing.T) {
	f := newAssessmentFixture(t)
	const origin = "http://127.0.0.1:3002"
	const address = "127.0.0.1:19193"
	handler := assessmentPaidPreview(t, f, origin, address, make(chan struct{}))
	var cookie *http.Cookie
	var csrf string
	request := func(method, path, body, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+address+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", key)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	login := func(path string) {
		t.Helper()
		w := request("GET", path, "", "")
		if w.Code != 303 || len(w.Result().Cookies()) != 1 {
			t.Fatal("fixture session", w.Code)
		}
		cookie = w.Result().Cookies()[0]
		w = request("GET", "/v1/me", "", "")
		var me struct {
			Data struct {
				Session struct {
					CSRF string `json:"csrf_token"`
				} `json:"session"`
			} `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &me) != nil || me.Data.Session.CSRF == "" {
			t.Fatal("current fixture identity", w.Code)
		}
		csrf = me.Data.Session.CSRF
	}
	fixture := func(method, scenario string) assessmentRecoveryPreview {
		t.Helper()
		w := request(method, "/__test/recovery/"+scenario, "", "")
		var got assessmentRecoveryPreview
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Nonproduction || got.Order.ID == "" || strings.Contains(w.Body.String(), "correct_option_id") {
			t.Fatal("marked recovery fixture", scenario, w.Code, w.Body.String())
		}
		return got
	}
	if w := request("GET", "/__test/recovery/submit", "", ""); w.Code != 404 {
		t.Fatal("read created recovery state", w.Code)
	}
	bad := httptest.NewRequest("POST", "http://"+address+"/__test/recovery/submit", nil)
	bad.Header.Set("Origin", "http://external.test")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, bad)
	if w.Code != 403 {
		t.Fatal("foreign recovery control", w.Code)
	}
	if w = request("POST", "/__test/recovery/unknown", "", ""); w.Code != 404 {
		t.Fatal("unknown recovery control", w.Code)
	}
	legacy := fixture("POST", "legacy-checkout")
	if legacy.IdempotencyKey != legacy.Order.ID || legacy.Request.AttemptID == "" || legacy.Counters.OrderRows != 1 || legacy.Counters.ProviderCreateCalls != 1 || legacy.Counters.ProviderOrderRows != 0 || legacy.Counters.DispatchState != "prepared" {
		t.Fatal("legacy original unsent fixture", legacy.Counters)
	}
	login(legacy.SessionPath)
	body, _ := json.Marshal(legacy.Request)
	for n := 0; n < 2; n++ {
		w = request("POST", "/v1/assessment-orders", string(body), legacy.IdempotencyKey)
		var result struct {
			Data struct {
				Order assessments.Order `json:"order"`
			} `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Data.Order.ID != legacy.Order.ID || result.Data.Order.Checkout == nil {
			t.Fatal("legacy actual route recovery", w.Code, w.Body.String())
		}
	}
	legacy = fixture("POST", "legacy-checkout")
	if legacy.Counters.ProviderCreateCalls != 2 || legacy.Counters.ProviderOrderRows != 1 || legacy.Counters.OrderRows != 1 || legacy.Counters.AttemptRows != 1 {
		t.Fatal("legacy control or replay duplicated state", legacy.Counters)
	}
	for _, scenario := range []string{"submit", "expiry"} {
		p := fixture("POST", scenario)
		if p.Attempt == nil || p.AbortedOperationID == "" || p.Counters.CompletionAborts != 1 || p.Counters.CompletionResults != 0 || p.Counters.CompletedAttemptRows != 0 || p.Counters.AttemptStatus != "in_progress" {
			t.Fatal("completion was not actually aborted", scenario, p.Counters)
		}
		login("/__test/session/outsider")
		if w = request("GET", "/v1/assessment-attempts/"+p.Attempt.ID, "", ""); w.Code != 404 {
			t.Fatal("foreign recovery read", w.Code)
		}
		login(p.SessionPath)
		method, path, body, want := "POST", "/v1/assessment-attempts/"+p.Attempt.ID+"/submit", fmt.Sprintf(`{"revision":%d}`, p.Attempt.Revision), "submitted"
		if scenario == "expiry" {
			if p.Offer.DurationSeconds != 30 {
				t.Fatal("expiry fixture changed deadline policy")
			}
			time.Sleep(time.Until(p.Attempt.DeadlineAt.Add(25 * time.Millisecond)))
			method, path, body, want = "GET", "/v1/assessment-attempts/"+p.Attempt.ID, "", "timed_out"
		}
		for n := 0; n < 2; n++ {
			w = request(method, path, body, "")
			var result struct {
				Data struct {
					Attempt assessments.Attempt `json:"attempt"`
				} `json:"data"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil {
				t.Fatal("actual completion recovery", scenario, w.Code, w.Body.String())
			}
			assertRecoveredAssessment(t, *p.Attempt, result.Data.Attempt, want, nil)
		}
		got := fixture("GET", scenario)
		if got.Attempt.ID != p.Attempt.ID || got.Counters.CompletionAborts != 1 || got.Counters.CompletionResults != 1 || got.Counters.CompletedAttemptRows != 1 || got.Counters.AttemptRows != 1 || got.Counters.OrderRows != 1 || got.Counters.ProviderCreateCalls != 1 {
			t.Fatal("completion duplicated rows, score or payment", got.Counters)
		}
		if w = request("POST", "/v1/assessment-offers/"+p.Offer.ID+"/certificate", `{}`, uuid.NewString()); w.Code != 200 {
			t.Fatal("recovered pass cannot issue", scenario, w.Code, w.Body.String())
		}
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}
