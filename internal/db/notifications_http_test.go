package db_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestDisposableNotificationsMountedHTTP(t *testing.T) {
	f := newNotificationFixture(t)
	f.captured(t)
	event := notificationPublish(t, f, "operational")
	s := db.NewNotificationStore(f.pool, f.accounts, f.store)
	notificationDrain(t, f, s)
	foreign := f.actor(t, "student")
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"own": f.session, "foreign": foreign}}
	options := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	r := chi.NewRouter()
	api.MountNotifications(r, options, &api.NotificationOptions{Repository: s})
	request := func(actor, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		req.Header.Set("Origin", options.FrontendOrigin)
		req.Header.Set("X-CSRF-Token", auth.sessions[actor].CSRFToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal(method, path, w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("private cache")
		}
		return w
	}
	body := request("own", "GET", "/v1/notifications?limit=1", "", 200)
	var page struct {
		Data notifications.Page `json:"data"`
	}
	if err := json.Unmarshal(body.Body.Bytes(), &page); err != nil || len(page.Data.Items) != 1 || page.Data.NextCursor == nil {
		t.Fatal(page, err)
	}
	request("own", "GET", "/v1/notifications?limit=1&cursor="+*page.Data.NextCursor, "", 200)
	id, _ := notifications.Identity(notifications.AnnouncementPublication, event, f.session.Account.ID)
	request("foreign", "GET", "/v1/notifications/"+id, "", 404)
	request("foreign", "POST", "/v1/notifications/"+id+"/read", "{}", 404)
	request("own", "POST", "/v1/notifications/"+id+"/read", "{}", 200)
	request("own", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":true,"expected_revision":1}`, 200)
	request("own", "PUT", "/v1/notifications/preferences", `{"promotions_in_app":false,"expected_revision":1}`, 409)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	request("own", "GET", "/v1/notifications/"+id, "", 404)
	request("own", "POST", "/v1/notifications/"+id+"/read", "{}", 404)
	body = request("own", "GET", "/v1/notifications", "", 200)
	if strings.Contains(body.Body.String(), "New announcement") || strings.Contains(body.Body.String(), "Private original body") {
		t.Fatal("hidden preview")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	request("own", "GET", "/v1/notifications", "", 503)
	request("own", "GET", "/v1/notifications/preferences", "", 503)
}
