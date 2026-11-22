package db_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
)

type productNotificationQueue struct {
	*db.NotificationStore
	cancel   context.CancelFunc
	messages []jobs.Message
	err      error
}

func (q *productNotificationQueue) Archive(ctx context.Context, msg jobs.Message) error {
	q.err = q.NotificationStore.Archive(ctx, msg)
	if q.err == nil {
		q.messages = append(q.messages, msg)
	}
	if q.err != nil || len(q.messages) == 2 {
		q.cancel()
	}
	return q.err
}

func TestDisposableProductNotifications(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	event := notificationPublish(t, f, "operational")
	store := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if err := store.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	queue := &productNotificationQueue{NotificationStore: store, cancel: cancel}
	if err := (jobs.Worker{Queue: queue, Handle: store.Project, PollInterval: time.Millisecond}).Run(ctx); !errors.Is(err, context.Canceled) || queue.err != nil || len(queue.messages) != 2 {
		t.Fatal("dedicated worker failed", err, queue.err, len(queue.messages))
	}
	if queue.messages[0].ID == queue.messages[1].ID {
		t.Fatal("distinct source work reused a delivery")
	}
	for _, msg := range queue.messages {
		if msg.Kind != "notification_project" || msg.ReadCount != 1 || msg.OperationKey == "" {
			t.Fatal("delivery identity lost", msg)
		}
	}
	if err := store.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	if next, err := store.Next(f.ctx); err != nil || next != nil {
		t.Fatal("original source projected twice", next, err)
	}
	foreign := f.actor(t, "student")
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"own": f.session, "foreign": foreign}}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	account.SetReady(f.accounts.CheckHistory(f.ctx) == nil)
	payment := &api.PaymentOptions{Repository: f.store}
	payment.SetReady(f.store.CheckHistory(f.ctx) == nil)
	handler := api.New(api.Options{Identity: account, Payments: payment, Notifications: &api.NotificationOptions{Repository: store}, Origins: []string{account.FrontendOrigin}})
	server := httptest.NewServer(handler)
	defer server.Close()
	request := func(actor, method, path, key string, body any, want int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.NewRequestWithContext(f.ctx, method, server.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if actor != "" {
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		}
		r.Header.Set("Origin", account.FrontendOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", auth.sessions[actor].CSRFToken)
		r.Header.Set("Idempotency-Key", key)
		response, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != want {
			t.Fatalf("%s %s status=%d want=%d error=%v body=%s", method, path, response.StatusCode, want, err, data)
		}
		if strings.HasPrefix(path, "/v1/notifications") && response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("private inbox cache policy missing")
		}
		return data
	}
	flags := productData[map[string]bool](t, request("", "GET", "/v1/capabilities", "", nil, 200))
	if !flags["notifications"] || flags["checkout"] || flags["live_classes"] {
		t.Fatal("inbox coupled to provider effects", flags)
	}
	page := productData[notifications.Page](t, request("own", "GET", "/v1/notifications", "", nil, 200))
	if len(page.Items) != 2 {
		t.Fatal("original purchase and announcement not visible", page)
	}
	id, _ := notifications.Identity(notifications.AnnouncementPublication, event, f.session.Account.ID)
	path := "/v1/notifications/" + id
	request("foreign", "GET", path, "", nil, 404)
	request("foreign", "POST", path+"/read", uuid.NewString(), struct{}{}, 404)
	request("", "GET", "/v1/notifications", "", nil, 401)
	key := uuid.NewString()
	read := productData[notifications.Item](t, request("own", "POST", path+"/read", key, struct{}{}, 200))
	replayed := productData[notifications.Item](t, request("own", "POST", path+"/read", key, struct{}{}, 200))
	if read.ReadAt == nil || replayed.ReadAt == nil || !read.ReadAt.Equal(*replayed.ReadAt) {
		t.Fatal("read retry changed original marker")
	}
	prefs := productData[notifications.Preferences](t, request("own", "GET", "/v1/notifications/preferences", "", nil, 200))
	if prefs.PromotionsInApp || prefs.PushAvailable || prefs.Revision != 1 {
		t.Fatal("unrequested channel enabled", prefs)
	}
	request("own", "PUT", "/v1/notifications/preferences", uuid.NewString(), map[string]any{"promotions_in_app": true, "expected_revision": 1}, 200)
	request("own", "PUT", "/v1/notifications/preferences", uuid.NewString(), map[string]any{"promotions_in_app": false, "expected_revision": 1}, 409)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	request("own", "GET", path, "", nil, 404)
	if strings.Contains(string(request("own", "GET", "/v1/notifications", "", nil, 200)), "Private original body") {
		t.Fatal("revoked announcement preview retained")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	request("own", "GET", "/v1/notifications", "", nil, 503)
	request("own", "GET", "/v1/notifications/preferences", "", nil, 503)
}

func TestDisposableProductNotificationStoredTerminalWorker(t *testing.T) {
	f := newNotificationFixture(t)
	store, original := notificationStoredAnnouncement(t, f)
	snapshot := func() string {
		t.Helper()
		var value string
		if err := f.owner.QueryRow(f.ctx, "SELECT jsonb_build_object('work',to_jsonb(w),'inbox',to_jsonb(i))::text FROM app.notification_work w JOIN app.notification_inbox i ON i.id=w.id WHERE w.id=$1", original.OperationKey).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := snapshot()
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_notifications SET read_ct=5,vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", original.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	queue := &terminalWorkerQueue{NotificationStore: store, cancel: cancel}
	calls := 0
	worker := jobs.Worker{Queue: queue, PollInterval: time.Millisecond, Handle: func(ctx context.Context, msg jobs.Message) error {
		calls++
		return store.Project(ctx, msg)
	}}
	if err := worker.Run(ctx); !errors.Is(err, context.Canceled) || queue.err != nil || calls != 0 {
		t.Fatal("stored terminal worker", err, queue.err, calls)
	}
	if queue.message.ID != original.ID || queue.message.OperationKey != original.OperationKey || queue.message.Kind != original.Kind || queue.message.ReadCount != 6 {
		t.Fatal("original terminal delivery changed", queue.message)
	}
	if after := snapshot(); after != before {
		t.Fatal("terminal acknowledgment changed stored effect")
	}
	if _, err := store.Get(f.ctx, f.session, original.OperationKey); !errors.Is(err, notifications.ErrNotFound) {
		t.Fatal("revoked stored item visible", err)
	}
	if err := store.Sync(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	if next, err := store.Next(f.ctx); err != nil || next != nil {
		t.Fatal("completed original work redelivered", next, err)
	}
}
