package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
)

type liveGateReader struct {
	io.Reader
	withdraw func()
}

func TestLiveRouterCredentialReleaseAfterFinancialWait(t *testing.T) {
	for _, state := range []string{"current", "expired", "authority", "association", "ready lost after reload"} {
		t.Run(state, func(t *testing.T) {
			o, _, l, _ := liveRouterFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			afterRedeem := false
			l.redeemer.onCall = func() { afterRedeem = true }
			o.Payments.Repository = livePaymentHistoryFixture{o.Payments.Repository.(*paymentRepoFixture), func() {
				if afterRedeem {
					afterRedeem = false
					close(entered)
					<-release
				}
			}}
			if state == "expired" {
				l.repo.permit.ExpiresAt = time.Now().Add(100 * time.Millisecond)
			}
			prior := l.repo.loadConsumed
			l.repo.loadConsumed = func(ctx context.Context, session identity.Session, id string) (live.CredentialWork, error) {
				if state == "authority" {
					return live.CredentialWork{}, identity.ErrForbidden
				}
				work, err := prior(ctx, session, id)
				if state == "association" {
					work.ClassRevision++
				}
				if state == "ready lost after reload" {
					o.Payments.SetReady(false)
				}
				return work, err
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- liveHTTPRequest(New(o), "POST", "/v1/live/permits/"+scheduleKey+"/redeem", `{}`) }()
			select {
			case <-entered:
			case <-time.After(time.Second):
				close(release)
				<-done
				t.Fatal("post-service proof not reached")
			}
			if state == "expired" {
				time.Sleep(time.Until(l.repo.permit.ExpiresAt) + 10*time.Millisecond)
			}
			close(release)
			w := <-done
			status := map[string]int{"current": 200, "expired": 410, "authority": 403, "association": 503, "ready lost after reload": 503}[state]
			liveHTTPResponse(t, w, status)
			if l.redeemer.calls != 1 {
				t.Fatal("redemption repeated", l.redeemer.calls)
			}
			if state != "current" && strings.Contains(w.Body.String(), "private-") {
				t.Fatal("credentials escaped final fence")
			}
		})
	}
}

func (r liveGateReader) Read(b []byte) (int, error) { r.withdraw(); return r.Reader.Read(b) }

func TestLiveRouterPaymentGateAfterWaits(t *testing.T) {
	t.Run("body read", func(t *testing.T) {
		o, _, l, _ := liveRouterFixture(t)
		h := New(o)
		w := liveHTTPRequest(h, "POST", "/v1/classes/"+scheduleID+"/permits", "", func(r *http.Request) {
			r.Body = io.NopCloser(liveGateReader{strings.NewReader(`{"expected_revision":2,"purpose":"start"}`), func() { o.Payments.SetReady(false) }})
		})
		liveHTTPResponse(t, w, 503)
		for _, call := range l.repo.calls {
			if call == "issue" {
				t.Fatal("lost gate during body read")
			}
		}
	})
	t.Run("credential return", func(t *testing.T) {
		o, _, l, _ := liveRouterFixture(t)
		h := New(o)
		l.redeemer.onCall = func() { o.Payments.SetReady(false) }
		liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/live/permits/"+scheduleKey+"/redeem", `{}`), 503)
		if l.redeemer.calls != 1 {
			t.Fatal("credential positive was not reached")
		}
	})
}

type livePaymentHistoryFixture struct {
	*paymentRepoFixture
	after func()
}

func (f livePaymentHistoryFixture) CheckHistory(ctx context.Context) error {
	err := f.paymentRepoFixture.CheckHistory(ctx)
	if f.after != nil {
		f.after()
	}
	return err
}

func TestLiveRouterCurrentPaymentGate(t *testing.T) {
	for _, phase := range []string{"initial", "lost", "history", "history wait", "live wait"} {
		t.Run(phase, func(t *testing.T) {
			o, s, l, inbox := liveRouterFixture(t)
			p := o.Payments.Repository.(*paymentRepoFixture)
			withdraw := true
			if phase == "initial" {
				o.Payments.SetReady(false)
			}
			if phase == "history wait" {
				o.Payments.Repository = livePaymentHistoryFixture{p, func() {
					if withdraw {
						o.Payments.SetReady(false)
					}
				}}
			}
			h := New(o)
			s.repo.op = testLiveOperation("schedule_change", "class", scheduleKey)
			if phase == "lost" {
				o.Payments.SetReady(false)
			}
			if phase == "history" {
				p.err = errors.New("private financial failure")
			}
			if phase == "live wait" {
				s.repo.onHistory = func() { o.Payments.SetReady(false) }
				l.repo.onHistory = s.repo.onHistory
			}
			for _, path := range []string{"/v1/classes/" + scheduleID, "/v1/staff/classes/" + scheduleID} {
				out := liveHTTPResponse(t, liveHTTPRequest(h, "GET", path, ""), 200)
				var c scheduling.Class
				if json.Unmarshal(out["data"], &c) != nil || c.AllowedActions != (scheduling.Actions{}) {
					t.Error("held actions", c.AllowedActions)
				}
			}
			for _, request := range []struct{ path, body string }{
				{"/v1/staff/batches/" + scheduleOther + "/classes", `{"reason":"Local schedule",` + scheduleProposal + `}`},
				{"/v1/classes/" + scheduleID + "/permits", `{"expected_revision":2,"purpose":"start"}`},
				{"/v1/live/permits/" + scheduleKey + "/redeem", `{}`},
			} {
				liveHTTPResponse(t, liveHTTPRequest(h, "POST", request.path, request.body), 503)
			}
			for _, call := range append(s.repo.calls, l.repo.calls...) {
				if call == "schedule_change" || call == "issue" {
					t.Fatal("held mutation", call)
				}
			}
			if l.redeemer.calls != 0 {
				t.Fatal("held credential redemption")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, zoomWebhookRequest(t, zoomWebhookBody("meeting.started", `{"account_id":"local-account","object":{}}`)))
			if w.Code != 204 || inbox.calls != 1 {
				t.Fatal("held intake", w.Code)
			}
			s.repo.onHistory, l.repo.onHistory = nil, nil
			p.err = nil
			withdraw = false
			o.Payments.SetReady(true)
			liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/staff/batches/"+scheduleOther+"/classes", `{"reason":"Local schedule",`+scheduleProposal+`}`), 201)
			liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/classes/"+scheduleID+"/permits", `{"expected_revision":2,"purpose":"start"}`), 201)
			liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/live/permits/"+scheduleKey+"/redeem", `{}`), 200)
			if l.redeemer.calls != 1 {
				t.Fatal("restored credential path")
			}
		})
	}
}

func liveRouterFixture(t *testing.T) (Options, *scheduleHTTPFixture, *liveHTTPFixture, *liveInboxFixture) {
	t.Helper()
	s, l, inbox := newScheduleHTTPFixture(true, true), newLiveHTTPFixture(true), &liveInboxFixture{}
	identity := &IdentityOptions{Service: s.auth, Accounts: s.accounts, FrontendOrigin: scheduleOrigin}
	identity.SetReady(true)
	payment := &PaymentOptions{Enabled: true, Service: &paymentServiceFixture{}, Repository: &paymentRepoFixture{}}
	payment.SetReady(true)
	webhooks, _ := zoomWebhookHandler(t, inbox)
	return Options{Origins: []string{scheduleOrigin}, Identity: identity, Payments: payment, Scheduling: s.options, Live: l.options, LiveWebhooks: webhooks}, s, l, inbox
}

func liveCapabilities(t *testing.T, h http.Handler) map[string]bool {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/capabilities", nil))
	var body struct{ Data map[string]bool }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, name := range []string{"scheduling", "schedule_changes", "live_classes"} {
		if _, ok := body.Data[name]; !ok {
			t.Fatal("missing capability", name)
		}
	}
	return body.Data
}

func TestLiveRouterMountsMetadataAndEffects(t *testing.T) {
	o, s, _, _ := liveRouterFixture(t)
	h := New(o)
	for _, path := range []string{"/v1/classes", "/v1/classes/" + scheduleID, "/v1/staff/classes", "/v1/staff/live-hosts", "/v1/live/operations/" + scheduleKey, "/v1/live/permits/" + scheduleKey, "/v1/classes/" + scheduleID + "/activity"} {
		liveHTTPResponse(t, liveHTTPRequest(h, "GET", path, ""), 200)
	}
	s.repo.op = testLiveOperation("schedule_change", "class", scheduleKey)
	liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/staff/batches/"+scheduleOther+"/classes", `{"reason":"Local schedule",`+scheduleProposal+`}`), 201)
	liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/classes/"+scheduleID+"/permits", `{"expected_revision":2,"purpose":"start"}`), 201)
	for _, name := range []string{"scheduling", "schedule_changes", "live_classes"} {
		if !liveCapabilities(t, h)[name] {
			t.Fatal("configured capability missing", name)
		}
	}
	o.Payments.SetReady(false)
	caps := liveCapabilities(t, h)
	if !caps["scheduling"] || caps["schedule_changes"] || caps["live_classes"] {
		t.Fatal("financial readiness", caps)
	}
	o.Identity.SetReady(false)
	if liveCapabilities(t, h)["scheduling"] {
		t.Fatal("identity readiness")
	}
}

func TestLiveRouterDependenciesClampEffects(t *testing.T) {
	for _, name := range []string{"schedule release", "join release", "payment release", "payment missing", "intake missing", "intake release", "verifier", "intake repository", "credentials"} {
		t.Run(name, func(t *testing.T) {
			o, _, l, _ := liveRouterFixture(t)
			scheduleEnabled := false
			switch name {
			case "schedule release":
				o.Scheduling.Enabled = false
			case "join release":
				o.Live.Enabled = false
				scheduleEnabled = true
			case "payment release":
				o.Payments.Enabled = false
			case "payment missing":
				o.Payments = nil
			case "intake missing":
				o.LiveWebhooks = nil
			case "intake release":
				o.LiveWebhooks.Enabled = false
			case "verifier":
				o.LiveWebhooks.Verifier = nil
			case "intake repository":
				o.LiveWebhooks.Repository = (*liveInboxFixture)(nil)
			case "credentials":
				o.Live.Credentials = nil
				scheduleEnabled = true
			}
			priorSchedule, priorLive := o.Scheduling.Enabled, o.Live.Enabled
			h := New(o)
			caps := liveCapabilities(t, h)
			if !caps["scheduling"] || caps["schedule_changes"] != scheduleEnabled || caps["live_classes"] {
				t.Fatal(caps)
			}
			if o.Scheduling.Enabled != priorSchedule || o.Live.Enabled != priorLive {
				t.Fatal("router mutated caller configuration")
			}
			liveHTTPResponse(t, liveHTTPRequest(h, "GET", "/v1/classes/"+scheduleID, ""), 200)
			if !scheduleEnabled {
				liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/staff/batches/"+scheduleOther+"/classes", `{}`), 503)
			}
			l.repo.calls = nil
			liveHTTPResponse(t, liveHTTPRequest(h, "POST", "/v1/classes/"+scheduleID+"/permits", `{}`), 503)
			if len(l.repo.calls) != 0 || l.redeemer.calls != 0 {
				t.Fatal("disabled effect reached repository")
			}
		})
	}
}

func TestLiveRouterIntakeIndependentOfEffectRelease(t *testing.T) {
	o, _, _, inbox := liveRouterFixture(t)
	o.Payments.Enabled, o.Scheduling.Enabled, o.Live.Enabled = false, false, false
	h := New(o)
	for _, tc := range []struct {
		event, payload string
		status         int
	}{
		{"meeting.started", `{"account_id":"local-account","object":{}}`, 204},
		{"endpoint.url_validation", `{"plainToken":"local-challenge"}`, 200},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, zoomWebhookRequest(t, zoomWebhookBody(tc.event, tc.payload)))
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if inbox.calls != 2 {
		t.Fatal(inbox.calls)
	}
}

func TestLiveRouterUnconfiguredRemainsClosed(t *testing.T) {
	h := New(Options{Origins: []string{scheduleOrigin}})
	for _, name := range []string{"scheduling", "schedule_changes", "live_classes"} {
		if liveCapabilities(t, h)[name] {
			t.Fatal(name)
		}
	}
	for _, path := range []string{"/v1/classes", "/v1/classes/" + scheduleID + "/activity", "/v1/live/operations/" + scheduleKey, "/v1/staff/live-hosts"} {
		w := liveHTTPRequest(h, "GET", path, "")
		if w.Code != 503 || !strings.Contains(w.Body.String(), "authentication_unavailable") {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	w := liveHTTPRequest(h, "POST", "/webhooks/zoom", `{}`)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "live_unavailable") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = liveHTTPRequest(h, "POST", "/v1/staff/batches/"+scheduleID+"/classes", `{}`)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "authentication_unavailable") {
		t.Fatal(w.Code, w.Body.String())
	}
}
