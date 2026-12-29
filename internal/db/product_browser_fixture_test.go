package db_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/google/uuid"
)

type productBrowserFixture struct {
	financeFixture
	sessions       map[string]identity.Session
	tokens         map[string]string
	account        *api.IdentityOptions
	handler        http.Handler
	assignment     string
	noticeIDs      map[string]string
	controlMu      sync.Mutex
	preferenceLoss atomic.Bool
	preferenceLost atomic.Int32
}

func newProductBrowserFixture(t *testing.T) *productBrowserFixture {
	t.Helper()
	f := newNotificationFixture(t)
	f.captured(t)
	sessions := map[string]identity.Session{
		"learner": f.session, "second": f.actor(t, "student"), "instructor": f.actor(t, "instructor"),
		"super": f.actor(t, "super_admin"), "admin": f.actor(t, "admin"),
		"ungranted": f.actor(t, "admin"), "outsider": f.actor(t, "student"),
	}
	quote, err := f.quotes.CreateQuote(f.ctx, sessions["second"], uuid.NewString(), f.request)
	if err != nil {
		t.Fatal("second purchase quote", err)
	}
	order, _, err := f.store.PrepareOrder(f.ctx, sessions["second"], uuid.NewString(), checkout.CreateRequest{QuoteID: quote.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal("second purchase order", err)
	}
	if claimed, err := f.store.ClaimDispatch(f.ctx, sessions["second"], order.Order.ID); err != nil || !claimed {
		t.Fatal("second purchase dispatch claim", claimed, err)
	}
	observation := capturedObservation(order)
	observation.Order.ID = "order_local_second"
	observation.Payment.OrderID = observation.Order.ID
	observation.Payment.ID = "pay_local_second"
	if err := f.store.Associate(f.ctx, order.Order.ID, observation.Order); err != nil {
		t.Fatal("second purchase association", err)
	}
	if err := f.store.Observe(f.ctx, order.Order.ID, observation); err != nil {
		t.Fatal("second purchase capture", err)
	}
	discussionAssign(t, f, sessions["super"], sessions["instructor"], "batch")
	scope := models.Scope{Kind: "batch", ID: f.request.BatchID}
	announcementGrant(t, f, sessions["super"], sessions["admin"], scope)
	followupGrant(t, f, sessions["super"], sessions["admin"], scope)
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	now := time.Now().UTC().Truncate(time.Microsecond)
	assignment, err := course.CreateAssignment(f.ctx, sessions["instructor"], f.request.BatchID, uuid.NewString(), coursework.AssignmentInput{
		Title: "Local practice assignment", Instructions: "Review the original facts and state your reasoning.",
		OpensAt: now.Add(-time.Hour), DueAt: now.Add(time.Hour), MaximumMarks: "10",
	})
	if err != nil {
		t.Fatal("assignment seed", err)
	}
	if _, err := course.PublishAssignment(f.ctx, sessions["instructor"], assignment.AssignmentID, uuid.NewString(), assignment.Revision); err != nil {
		t.Fatal("assignment publication", err)
	}
	notices := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if err := notices.Sync(f.ctx, 100); err != nil {
		t.Fatal("notification admission", err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	queue := &productNotificationQueue{NotificationStore: notices, cancel: cancel}
	if err := (jobs.Worker{Queue: queue, Handle: notices.Project, PollInterval: time.Millisecond}).Run(ctx); !errors.Is(err, context.Canceled) || queue.err != nil || len(queue.messages) != 2 {
		t.Fatal("purchase notification worker", err, queue.err, len(queue.messages))
	}
	b := &productBrowserFixture{financeFixture: f, sessions: sessions, tokens: map[string]string{}, assignment: assignment.AssignmentID, noticeIDs: map[string]string{}}
	for _, role := range []string{"learner", "second"} {
		page, err := notices.List(f.ctx, sessions[role], notifications.Query{Limit: 20})
		if err != nil || len(page.Items) != 1 {
			t.Fatal("original recipient projection", role, err, len(page.Items))
		}
		b.noticeIDs[role] = page.Items[0].ID
	}
	auth := productBrowserAuth{accounts: f.accounts, tokens: map[string]identity.Digest{}}
	for role, session := range sessions {
		token := uuid.NewString()
		b.tokens[role], auth.tokens[token] = token, session.AccessHash
	}
	if err := f.accounts.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
	b.account = &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: productBrowserOrigin}
	b.account.SetReady(true)
	payment := &api.PaymentOptions{Repository: f.store}
	payment.SetReady(true)
	b.handler = api.New(api.Options{
		Identity: b.account, Payments: payment, Origins: []string{productBrowserOrigin}, Ready: f.pool.Ping,
		Discussions:   &api.DiscussionOptions{Repository: db.NewDiscussionStore(f.pool, f.accounts, f.store)},
		Announcements: &api.AnnouncementOptions{Repository: db.NewAnnouncementStore(f.pool, f.accounts, f.store)},
		Coursework:    &api.CourseworkOptions{Enabled: true, Repository: course},
		Teaching:      &api.TeachingOptions{Repository: db.NewTeachingStore(f.pool, f.accounts, f.store, nil)},
		Followup:      &api.FollowupOptions{Repository: db.NewFollowupStore(f.pool, f.accounts, f.store)},
		Notifications: &api.NotificationOptions{Repository: notices},
	})
	return b
}

func (b *productBrowserFixture) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/__test/browser/") {
		b.control(w, r)
		return
	}
	if r.Method == "PUT" && r.URL.Path == "/v1/notifications/preferences" && b.preferenceLoss.CompareAndSwap(true, false) {
		captured := httptest.NewRecorder()
		b.handler.ServeHTTP(captured, r)
		if captured.Code == http.StatusOK {
			b.preferenceLost.Add(1)
			w.Header().Set("Access-Control-Allow-Origin", productBrowserOrigin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"request_id":"local-preference-response-fault","error":{"code":"resource_unavailable","message":"Local response fault after commit."}}`))
			return
		}
		for key, values := range captured.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(captured.Code)
		_, _ = w.Write(captured.Body.Bytes())
		return
	}
	b.handler.ServeHTTP(w, r)
}

func (b *productBrowserFixture) control(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if len(r.URL.Query()) != 0 || r.Header.Get("Origin") != "" && r.Header.Get("Origin") != productBrowserOrigin {
		http.Error(w, "Invalid local control", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	b.controlMu.Lock()
	defer b.controlMu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == "/__test/browser/fixture":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			BatchID                 string            `json:"batch_id"`
			AssignmentID            string            `json:"assignment_id"`
			Notices                 map[string]string `json:"notices"`
			LostPreferenceResponses int32             `json:"lost_preference_responses"`
		}{b.request.BatchID, b.assignment, b.noticeIDs, b.preferenceLost.Load()})
	case r.Method == "POST" && r.URL.Path == "/__test/browser/preference-response-fault":
		if !b.preferenceLoss.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/__test/browser/revoke/"):
		session, ok := b.sessions[strings.TrimPrefix(r.URL.Path, "/__test/browser/revoke/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if err := b.accounts.RevokeSession(ctx, session.ID, session.Generation); err != nil {
			http.Error(w, "Local revocation unavailable", 503)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == "POST" && (r.URL.Path == "/__test/browser/recovery/hold" || r.URL.Path == "/__test/browser/recovery/release"):
		if _, err := b.owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=$1 WHERE singleton", strings.HasSuffix(r.URL.Path, "/hold")); err != nil {
			http.Error(w, "Local recovery control unavailable", 503)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func TestDisposableProductBrowserAssembly(t *testing.T) {
	b := newProductBrowserFixture(t)
	request := func(actor, method, path, key string, body any, want int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(raw)).WithContext(b.ctx)
		if actor != "" {
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: b.tokens[actor]})
		}
		r.Header.Set("Origin", productBrowserOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", b.sessions[actor].CSRFToken)
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		b.serve(w, r)
		if w.Code != want {
			t.Fatalf("%s %s %s: status%d want%d: %s", actor, method, path, w.Code, want, w.Body.String())
		}
		return w.Body.Bytes()
	}
	flags := productData[map[string]bool](t, request("", "GET", "/v1/capabilities", "", nil, 200))
	for _, name := range []string{"coursework", "assignments", "instructor_roster", "followup", "notifications"} {
		if !flags[name] {
			t.Fatal("real repository missing", name)
		}
	}
	for _, name := range []string{"attachments", "checkout", "live_classes", "callbacks"} {
		if flags[name] {
			t.Fatal("unconfigured effect advertised", name)
		}
	}
	for _, actor := range []string{"learner", "second", "instructor"} {
		page := productData[coursework.BatchPage](t, request(actor, "GET", "/v1/coursework/batches", "", nil, 200))
		if len(page.Batches) != 1 || page.Batches[0].ID != b.request.BatchID {
			t.Fatal("purchased/assigned batch", actor, page)
		}
	}
	rosterPath := "/v1/teaching/batches/" + b.request.BatchID + "/roster"
	roster := productData[teaching.RosterPage](t, request("instructor", "GET", rosterPath, "", nil, 200))
	accounts := map[string]bool{}
	for _, item := range roster.Items {
		accounts[item.AccountID] = true
	}
	if len(roster.Items) != 2 || !accounts[b.sessions["learner"].Account.ID] || !accounts[b.sessions["second"].Account.ID] {
		t.Fatal("actual purchased roster", roster)
	}
	request("learner", "GET", rosterPath, "", nil, 403)
	request("instructor", "GET", "/v1/teaching/classes", "", nil, 503)
	assignmentPath := "/v1/assignments/" + b.assignment
	assignment := productData[coursework.Assignment](t, request("learner", "GET", assignmentPath, "", nil, 200))
	if !assignment.Published || assignment.ID != b.assignment {
		t.Fatal("original published assignment missing", assignment)
	}
	request("outsider", "GET", assignmentPath, "", nil, 404)
	exportScope := "/v1/staff/followup/scopes?export_scope_kind=batch&export_scope_id=" + b.request.BatchID
	scopes := productData[followup.Scopes](t, request("admin", "GET", exportScope, "", nil, 200))
	if scopes.ExportCheck == nil || !scopes.ExportCheck.Allowed || scopes.ExportCheck.Scope != (followup.Scope{Kind: "batch", ID: b.request.BatchID}) {
		t.Fatal("exact export scope missing", scopes)
	}
	for _, actor := range []string{"learner", "second"} {
		page := productData[notifications.Page](t, request(actor, "GET", "/v1/notifications", "", nil, 200))
		if len(page.Items) != 1 || page.Items[0].ID != b.noticeIDs[actor] {
			t.Fatal("projected original inbox", actor, page)
		}
	}
	request("second", "GET", "/v1/notifications/"+b.noticeIDs["learner"], "", nil, 404)
	request("", "POST", "/__test/browser/preference-response-fault", "", nil, 204)
	request("", "POST", "/__test/browser/preference-response-fault", "", nil, 409)
	key := uuid.NewString()
	body := map[string]any{"expected_revision": 1, "promotions_in_app": true}
	request("", "PUT", "/v1/notifications/preferences", key, body, 401)
	if b.preferenceLost.Load() != 0 {
		t.Fatal("denied request counted as committed")
	}
	request("", "POST", "/__test/browser/preference-response-fault", "", nil, 204)
	request("learner", "PUT", "/v1/notifications/preferences", key, body, 503)
	replayed := productData[notifications.Preferences](t, request("learner", "PUT", "/v1/notifications/preferences", key, body, 200))
	if replayed.Revision != 2 || !replayed.PromotionsInApp || replayed.PushAvailable || b.preferenceLost.Load() != 1 {
		t.Fatal("original preference result lost", replayed, b.preferenceLost.Load())
	}
	request("", "POST", "/__test/browser/recovery/hold", "", nil, 204)
	request("learner", "GET", "/v1/notifications", "", nil, 503)
	request("", "POST", "/__test/browser/recovery/release", "", nil, 204)
	request("learner", "GET", "/v1/notifications", "", nil, 200)
	request("", "POST", "/__test/browser/revoke/learner", "", nil, 204)
	request("learner", "GET", "/v1/notifications", "", nil, 401)
	request("second", "GET", "/v1/notifications", "", nil, 200)
}
