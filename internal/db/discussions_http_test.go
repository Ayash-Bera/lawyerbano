package db_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type discussionHTTPIdentity struct {
	api.AuthService
	sessions map[string]identity.Session
}

func (a discussionHTTPIdentity) Authenticate(_ context.Context, token string) (identity.Authentication, error) {
	s, ok := a.sessions[token]
	if !ok {
		return identity.Authentication{}, identity.ErrUnauthenticated
	}
	return identity.Authentication{Session: s}, nil
}

func TestDisposableDiscussionsMountedHTTPJourney(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	instructor := f.actor(t, "instructor")
	admin := f.actor(t, "admin")
	discussionAssign(t, f, super, instructor, "batch")
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"learner": f.session, "instructor": instructor, "super": super, "admin": admin}}
	options := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	r := chi.NewRouter()
	api.MountDiscussions(r, options, &api.DiscussionOptions{Repository: db.NewDiscussionStore(f.pool, f.accounts, f.store)})
	api.MountAnnouncements(r, options, &api.AnnouncementOptions{Repository: db.NewAnnouncementStore(f.pool, f.accounts, f.store)})
	request := func(actor, method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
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
			t.Fatal("private response cacheable")
		}
		return w
	}
	base := "/v1/batches/" + f.request.BatchID + "/questions"
	posted := request("learner", "POST", base, map[string]any{"title": "Question title", "body": "Private question body"}, 201)
	var q struct {
		Data discussions.Receipt `json:"data"`
	}
	if err := json.Unmarshal(posted.Body.Bytes(), &q); err != nil {
		t.Fatal(err)
	}
	path := base + "/" + q.Data.QuestionID
	request("learner", "GET", path, nil, 200)
	request("admin", "GET", path, nil, 403)
	request("learner", "POST", path+"/replies", map[string]any{"body": "Peer reply", "expected_revision": 1}, 403)
	request("instructor", "POST", path+"/replies", map[string]any{"body": "Instructor answer", "expected_revision": 1}, 201)
	request("learner", "PATCH", path, map[string]any{"title": "Changed", "body": "Stale edit", "expected_revision": 1}, 409)
	request("admin", "POST", path+"/moderation", map[string]any{"reason": "Cannot delegate", "hidden": true, "expected_revision": 2}, 403)
	request("super", "POST", path+"/moderation", map[string]any{"reason": "Audit reason", "hidden": true, "expected_revision": 2}, 200)
	for _, endpoint := range []string{path, path + "/replies"} {
		w := request("learner", "GET", endpoint, nil, 404)
		if strings.Contains(w.Body.String(), "Private question body") || strings.Contains(w.Body.String(), "Instructor answer") {
			t.Fatal("hidden direct content leak")
		}
	}
	w := request("learner", "GET", base, nil, 200)
	if strings.Contains(w.Body.String(), "Question title") {
		t.Fatal("hidden list content leak")
	}
	request("super", "GET", path+"/history", nil, 200)
	choices := request("super", "GET", "/v1/staff/announcement-scopes?kind=batch", nil, 200)
	if !strings.Contains(choices.Body.String(), f.request.BatchID) {
		t.Fatal("mounted chooser missing current batch")
	}
	request("learner", "GET", "/v1/staff/announcement-scopes?kind=batch", nil, 403)
	d := request("super", "POST", "/v1/staff/announcements", map[string]any{"scope_kind": "batch", "scope_id": f.request.BatchID, "title": "Announcement", "body": "Private announcement"}, 201)
	var draft struct {
		Data announcements.Receipt `json:"data"`
	}
	if err := json.Unmarshal(d.Body.Bytes(), &draft); err != nil {
		t.Fatal(err)
	}
	p := request("super", "POST", "/v1/staff/announcements/"+draft.Data.ID+"/publish", map[string]any{"category": "operational", "scope_kind": "batch", "scope_id": f.request.BatchID, "expected_revision": 1}, 200)
	var pub struct {
		Data announcements.Receipt `json:"data"`
	}
	if err := json.Unmarshal(p.Body.Bytes(), &pub); err != nil {
		t.Fatal(err)
	}
	if pub.Data.Publication == nil || pub.Data.Publication.DeliveryStatus != "pending_delivery" {
		t.Fatal("delivery falsely reported", p.Body.String())
	}
	request("learner", "GET", "/v1/announcements/"+pub.Data.Publication.EventID, nil, 200)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	request("learner", "GET", "/v1/announcements/"+pub.Data.Publication.EventID, nil, 404)
}
