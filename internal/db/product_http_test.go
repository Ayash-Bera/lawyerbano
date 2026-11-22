package db_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func productData[T any](t *testing.T, body []byte) T {
	t.Helper()
	var envelope struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Data
}

func TestDisposableProductCentralHTTPJourney(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, instructor, admin, outsider := f.actor(t, "super_admin"), f.actor(t, "instructor"), f.actor(t, "admin"), f.actor(t, "student")
	assignment := discussionAssign(t, f, super, instructor, "batch")
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"learner": f.session, "instructor": instructor, "super": super, "admin": admin, "outsider": outsider}}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	account.SetReady(f.accounts.CheckHistory(f.ctx) == nil)
	payment := &api.PaymentOptions{Repository: f.store}
	payment.SetReady(f.store.CheckHistory(f.ctx) == nil)
	handler := api.New(api.Options{Identity: account, Payments: payment, Origins: []string{account.FrontendOrigin},
		Discussions:   &api.DiscussionOptions{Repository: db.NewDiscussionStore(f.pool, f.accounts, f.store)},
		Announcements: &api.AnnouncementOptions{Repository: db.NewAnnouncementStore(f.pool, f.accounts, f.store)}})
	var losePublication atomic.Bool
	lostPublication := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/publish") && losePublication.CompareAndSwap(true, false) {
			captured := httptest.NewRecorder()
			handler.ServeHTTP(captured, r)
			if captured.Code == http.StatusOK {
				lostPublication <- bytes.Clone(captured.Body.Bytes())
				http.Error(w, "Local response fault after commit", http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(captured.Code)
			_, _ = w.Write(captured.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	request := func(actor, method, path, key string, body any, want int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(f.ctx, method, server.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if actor != "" {
			req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		}
		req.Header.Set("Origin", account.FrontendOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", auth.sessions[actor].CSRFToken)
		req.Header.Set("Idempotency-Key", key)
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.StatusCode, want, data)
		}
		return data
	}
	capabilities := func() map[string]bool {
		return productData[map[string]bool](t, request("", "GET", "/v1/capabilities", "", nil, 200))
	}
	flags := capabilities()
	if !flags["discussions"] || !flags["announcements"] || flags["checkout"] || flags["live_classes"] || flags["schedule_changes"] {
		t.Fatal("product readiness incorrectly coupled to provider effects", flags)
	}
	payment.SetReady(false)
	flags = capabilities()
	if flags["discussions"] || flags["announcements"] {
		t.Fatal("unverified finance advertised products")
	}
	payment.SetReady(true)
	scopesPath := "/v1/staff/announcement-scopes?kind=batch&limit=20"
	scopes := productData[discussions.Page[announcements.ScopeChoice]](t, request("super", "GET", scopesPath, "", nil, 200))
	if len(scopes.Items) != 1 || scopes.Items[0].Scope != (announcements.Scope{Kind: "batch", ID: f.request.BatchID}) || scopes.Items[0].Label == "" {
		t.Fatal("current super-admin authoring choices", scopes)
	}
	if choices := productData[discussions.Page[announcements.ScopeChoice]](t, request("admin", "GET", scopesPath, "", nil, 200)); len(choices.Items) != 0 {
		t.Fatal("ungranted admin received authoring scope", choices)
	}
	request("learner", "GET", scopesPath, "", nil, 403)
	request("instructor", "GET", scopesPath, "", nil, 403)
	request("", "GET", scopesPath, "", nil, 401)
	for _, actor := range []string{"learner", "instructor", "super"} {
		page := productData[discussions.Page[discussions.Batch]](t, request(actor, "GET", "/v1/discussion-batches", "", nil, 200))
		if len(page.Items) != 1 || page.Items[0].ID != f.request.BatchID {
			t.Fatal("current batch chooser", actor, page)
		}
	}
	page := productData[discussions.Page[discussions.Batch]](t, request("outsider", "GET", "/v1/discussion-batches", "", nil, 200))
	if len(page.Items) != 0 {
		t.Fatal("unowned batch visible")
	}
	request("admin", "GET", "/v1/discussion-batches", "", nil, 403)
	request("", "GET", "/v1/discussion-batches", "", nil, 401)
	request("learner", "GET", "/v1/uploads/"+uuid.NewString(), "", nil, 503)
	base := "/v1/batches/" + f.request.BatchID + "/questions"
	askKey := uuid.NewString()
	ask := map[string]any{"title": "Current purchased batch question", "body": "Question content"}
	question := productData[discussions.Receipt](t, request("learner", "POST", base, askKey, ask, 201))
	if replay := productData[discussions.Receipt](t, request("learner", "POST", base, askKey, ask, 201)); replay.QuestionID != question.QuestionID || replay.Revision != question.Revision {
		t.Fatal("question retry changed identity")
	}
	path := base + "/" + question.QuestionID
	request("outsider", "GET", path, "", nil, 404)
	request("admin", "GET", path, "", nil, 403)
	request("learner", "POST", path+"/replies", uuid.NewString(), map[string]any{"body": "Peer reply", "expected_revision": 1}, 403)
	request("instructor", "POST", path+"/replies", uuid.NewString(), map[string]any{"body": "Assigned instructor answer", "expected_revision": 1}, 201)
	request("super", "POST", path+"/moderation", uuid.NewString(), map[string]any{"reason": "Local moderation", "hidden": true, "expected_revision": 2}, 200)
	request("learner", "GET", path, "", nil, 404)
	request("super", "GET", path+"/history", "", nil, 200)

	draftInput := map[string]any{"scope_kind": "batch", "scope_id": f.request.BatchID, "title": "Batch announcement", "body": "Original publication"}
	request("admin", "POST", "/v1/staff/announcements", uuid.NewString(), draftInput, 403)
	draft := productData[announcements.Receipt](t, request("super", "POST", "/v1/staff/announcements", uuid.NewString(), draftInput, 201))
	publishPath := "/v1/staff/announcements/" + draft.ID + "/publish"
	publishKey := uuid.NewString()
	request("super", "POST", publishPath, publishKey, map[string]any{"scope_kind": "batch", "scope_id": f.request.BatchID, "expected_revision": 1}, 422)
	publish := map[string]any{"scope_kind": "batch", "scope_id": f.request.BatchID, "expected_revision": 1, "category": "operational"}
	request("admin", "POST", publishPath, uuid.NewString(), publish, 403)
	request("instructor", "POST", publishPath, uuid.NewString(), publish, 403)
	losePublication.Store(true)
	request("super", "POST", publishPath, publishKey, publish, 503)
	var committed []byte
	select {
	case committed = <-lostPublication:
	default:
		t.Fatal("publication response fault was not injected after a successful commit")
	}
	publication := productData[announcements.Receipt](t, request("super", "POST", publishPath, publishKey, publish, 200))
	original := productData[announcements.Receipt](t, committed)
	if publication.Publication == nil || original.Publication == nil || *publication.Publication != *original.Publication || publication.Publication.DeliveryStatus != "pending_delivery" || publication.Publication.Category != "operational" {
		t.Fatal("uncertain publication retry changed effect", publication, original)
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.announcement_outbox WHERE event_id=$1", publication.Publication.EventID).Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate publication outbox", count, err)
	}
	notice := "/v1/announcements/" + publication.Publication.EventID
	visible := productData[announcements.Notice](t, request("learner", "GET", notice, "", nil, 200))
	if visible.Category != "operational" {
		t.Fatal("reader lost original publication category", visible.Category)
	}
	request("outsider", "GET", notice, "", nil, 404)
	request("instructor", "GET", "/v1/announcements", "", nil, 200)
	request("super", "POST", publishPath, publishKey, map[string]any{"scope_kind": "platform", "scope_id": "", "expected_revision": 1, "category": "operational"}, 409)
	request("super", "POST", publishPath, publishKey, map[string]any{"scope_kind": "batch", "scope_id": f.request.BatchID, "expected_revision": 1, "category": "promotional"}, 409)
	promotion := productData[announcements.Receipt](t, request("super", "POST", "/v1/staff/announcements", uuid.NewString(), draftInput, 201))
	promoted := productData[announcements.Receipt](t, request("super", "POST", "/v1/staff/announcements/"+promotion.ID+"/publish", uuid.NewString(), map[string]any{"scope_kind": "batch", "scope_id": f.request.BatchID, "expected_revision": 1, "category": "promotional"}, 200))
	if promoted.Publication == nil || promoted.Publication.Category != "promotional" || promoted.Publication.DeliveryStatus != "pending_delivery" {
		t.Fatal("explicit promotional publication lost its category or implied delivery", promoted)
	}
	grant := announcementGrant(t, f, super, admin, models.Scope{Kind: "batch", ID: f.request.BatchID})
	scopes = productData[discussions.Page[announcements.ScopeChoice]](t, request("admin", "GET", scopesPath, "", nil, 200))
	if len(scopes.Items) != 1 || scopes.Items[0].Scope.ID != f.request.BatchID {
		t.Fatal("current publication grant absent from chooser", scopes)
	}
	if choices := productData[discussions.Page[announcements.ScopeChoice]](t, request("admin", "GET", "/v1/staff/announcement-scopes?kind=platform", "", nil, 200)); len(choices.Items) != 0 {
		t.Fatal("batch publication grant expanded to platform", choices)
	}
	adminDraft := productData[announcements.Receipt](t, request("admin", "POST", "/v1/staff/announcements", uuid.NewString(), draftInput, 201))
	adminPublishPath, adminPublishKey := "/v1/staff/announcements/"+adminDraft.ID+"/publish", uuid.NewString()
	request("admin", "POST", adminPublishPath, adminPublishKey, publish, 200)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	if choices := productData[discussions.Page[announcements.ScopeChoice]](t, request("admin", "GET", scopesPath, "", nil, 200)); len(choices.Items) != 0 {
		t.Fatal("revoked grant remained selectable", choices)
	}
	request("admin", "POST", adminPublishPath, adminPublishKey, publish, 403)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	request("admin", "GET", scopesPath, "", nil, 401)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET revoked_at=clock_timestamp() WHERE id=$1", assignment); err != nil {
		t.Fatal(err)
	}
	page = productData[discussions.Page[discussions.Batch]](t, request("instructor", "GET", "/v1/discussion-batches", "", nil, 200))
	if len(page.Items) != 0 {
		t.Fatal("revoked assignment remained in chooser")
	}
	request("instructor", "GET", base, "", nil, 403)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID); err != nil {
		t.Fatal(err)
	}
	request("learner", "GET", "/v1/discussion-batches", "", nil, 401)
	request("learner", "GET", base, "", nil, 401)
	request("learner", "GET", notice, "", nil, 401)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", super.ID); err != nil {
		t.Fatal(err)
	}
	request("super", "POST", publishPath, publishKey, publish, 401)
	request("super", "GET", scopesPath, "", nil, 401)
}
