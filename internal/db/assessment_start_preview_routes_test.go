package db_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/google/uuid"
)

func TestAssessmentStartPreviewRoutes(t *testing.T) {
	f := newAssessmentFixture(t)
	const origin = "http://127.0.0.1:3002"
	const address = "127.0.0.1:19193"
	handler := assessmentPaidPreview(t, f, origin, address, make(chan struct{}))
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, body any, key string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "http://"+address+path, strings.NewReader(string(raw)))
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
		w := request("GET", path, nil, "")
		if w.Code != 303 || len(w.Result().Cookies()) != 1 {
			t.Fatal("session setup", w.Code)
		}
		cookie = w.Result().Cookies()[0]
		w = request("GET", "/v1/me", nil, "")
		var me struct {
			Data struct {
				Session struct {
					CSRF string `json:"csrf_token"`
				} `json:"session"`
			} `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &me) != nil || me.Data.Session.CSRF == "" {
			t.Fatal("fixture identity", w.Code)
		}
		csrf = me.Data.Session.CSRF
	}
	fixture := func(method, scenario string) assessmentStartPreview {
		t.Helper()
		w := request(method, "/__test/recovery/"+scenario, nil, "")
		var p assessmentStartPreview
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || !p.Nonproduction || p.IdempotencyKey == "" || strings.Contains(w.Body.String(), "correct_option_id") {
			t.Fatal("start fixture", w.Code, w.Body.String())
		}
		return p
	}
	if w := request("GET", "/__test/recovery/start-abort", nil, ""); w.Code != 404 {
		t.Fatal("read seeded fixture", w.Code)
	}
	bad := httptest.NewRequest("POST", "http://"+address+"/__test/recovery/start-abort", nil)
	bad.Header.Set("Origin", "http://external.test")
	denied := httptest.NewRecorder()
	handler.ServeHTTP(denied, bad)
	if denied.Code != 403 {
		t.Fatal("foreign control", denied.Code)
	}
	for _, scenario := range []string{"start-abort", "start-pending", "start-lost-response"} {
		p := fixture("POST", scenario)
		if p.Counters.StartOperations != 1 || p.Counters.OrderRows != 1 || p.Counters.ProviderCreateCalls != 1 {
			t.Fatal("setup counts", p.Counters)
		}
		login(p.SessionPath)
		key := p.IdempotencyKey
		w := request("POST", "/v1/assessment-attempts", p.Request, key)
		if scenario == "start-abort" {
			if w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"assessment_start_aborted"`) || p.Counters.AttemptRows != 0 || p.Counters.StartAborts != 1 {
				t.Fatal("safe abort contract", w.Code, w.Body.String(), p.Counters)
			}
			key = uuid.NewString()
			w = request("POST", "/v1/assessment-attempts", p.Request, key)
		} else if scenario == "start-pending" {
			if w.Code == 200 || strings.Contains(w.Body.String(), "assessment_start_aborted") || p.Counters.AttemptRows != 1 || p.Counters.StartResults != 0 || p.Counters.StartState != "applied" {
				t.Fatal("pending incorrectly reset", w.Code, w.Body.String(), p.Counters)
			}
			if restored := request("POST", "/__test/recovery/start-pending/restore", nil, ""); restored.Code != 204 {
				t.Fatal("restore", restored.Code)
			}
			w = request("POST", "/v1/assessment-attempts", p.Request, key)
		}
		var response struct {
			Data struct {
				Attempt assessments.Attempt `json:"attempt"`
			} `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Data.Attempt.ID != key {
			t.Fatal("start recovery", scenario, w.Code, w.Body.String())
		}
		a := response.Data.Attempt
		if p.Attempt != nil && !p.Attempt.DeadlineAt.Equal(a.DeadlineAt) {
			t.Fatal("committed clock changed")
		}
		got := fixture("GET", scenario)
		if got.Counters.AttemptRows != 1 || got.Counters.StartResults != 1 || got.Counters.ProviderCreateCalls != 1 {
			t.Fatal("recovery duplicated attempt or payment", got.Counters)
		}
	}
}
