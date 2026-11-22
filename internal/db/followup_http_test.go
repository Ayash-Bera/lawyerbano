package db_test

import (
	"encoding/json"
	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDisposableFollowupMountedHTTPJourney(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	admin := f.actor(t, "admin")
	f.order(t)
	var contactEmail string
	if err := f.pool.QueryRow(f.ctx, "SELECT email FROM app.accounts WHERE id=$1", f.session.Account.ID).Scan(&contactEmail); err != nil {
		t.Fatal(err)
	}
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"super": super, "admin": admin, "learner": f.session}}
	options := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	r := chi.NewRouter()
	api.MountFollowup(r, options, &api.FollowupOptions{Repository: db.NewFollowupStore(f.pool, f.accounts, f.store)})
	call := func(actor, method, path, key string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		req.Header.Set("Origin", options.FrontendOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", auth.sessions[actor].CSRFToken)
		req.Header.Set("Idempotency-Key", key)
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
	base := "/v1/staff/followup"
	call("learner", "GET", base+"/scope-choices?action=read&kind=batch", "", nil, 403)
	choice := call("admin", "GET", base+"/scope-choices?action=read&kind=batch&limit=1", "", nil, 200)
	if !strings.Contains(choice.Body.String(), f.request.BatchID) {
		t.Fatal("current batch choice missing")
	}
	call("admin", "GET", base+"/scope-choices?action=events&kind=batch", "", nil, 403)
	call("admin", "GET", base+"/scope-choices?action=export&kind=class", "", nil, 422)
	call("admin", "GET", base+"/scope-choices?action=read&kind=batch&limit=101", "", nil, 422)
	call("learner", "GET", base+"/leads", "", nil, 403)
	call("admin", "GET", base+"/leads", "", nil, 200)
	call("admin", "GET", base+"/purchases", "", nil, 200)
	call("admin", "GET", base+"/events", "", nil, 403)
	in := followup.ExportRequest{Query: followupQuery()}
	key := uuid.NewString()
	call("admin", "POST", base+"/contact-exports", key, in, 403)
	w := call("super", "POST", base+"/contact-exports", key, in, 201)
	var result struct {
		Data followup.Export `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Data.RowCount != 1 {
		t.Fatal("export row count", result.Data)
	}
	w = call("super", "GET", base+"/contact-exports/"+result.Data.ID+"/download", "", nil, 200)
	if w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("download header")
	}
	var downloaded struct {
		Data followup.Download `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &downloaded); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(downloaded.Data.Content, "source_id,name,phone,email,contact_purpose\n") || strings.Contains(downloaded.Data.Content, "purchase_state") {
		t.Fatal("contact minimization")
	}
	call("super", "GET", base+"/leads?scope_kind=platform&scope_kind=batch", "", nil, 422)
	w = call("super", "GET", base+"/events", "", nil, 200)
	var page struct {
		Data followup.EventPage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Data.Events) == 0 {
		t.Fatal("event page", err)
	}
	event := page.Data.Events[0]
	if strings.Contains(w.Body.String(), contactEmail) || strings.Contains(w.Body.String(), "test-only") || strings.Contains(w.Body.String(), "snapshot_hash") {
		t.Fatal("private event payload leak")
	}
	mark := followup.ReadRequest{Query: followupQuery(), EventID: event.ID, Version: event.Version, Read: true}
	call("super", "POST", base+"/events/read", uuid.NewString(), mark, 200)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", super.ID); err != nil {
		t.Fatal(err)
	}
	call("super", "GET", base+"/contact-exports/"+result.Data.ID+"/download", "", nil, 401)
}
