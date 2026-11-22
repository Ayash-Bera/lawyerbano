package db_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func TestDisposableProductFollowupHTTPJourney(t *testing.T) {
	f := newFinanceFixture(t)
	order := f.order(t)
	super, admin, instructor := f.actor(t, "super_admin"), f.actor(t, "admin"), f.actor(t, "instructor")
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"learner": f.session, "admin": admin, "super": super, "instructor": instructor}}
	account := &api.IdentityOptions{Service: auth, Accounts: f.accounts, FrontendOrigin: "http://127.0.0.1:3104"}
	account.SetReady(f.accounts.CheckHistory(f.ctx) == nil)
	payment := &api.PaymentOptions{Repository: f.store}
	payment.SetReady(f.store.CheckHistory(f.ctx) == nil)
	server := httptest.NewServer(api.New(api.Options{Identity: account, Payments: payment, Origins: []string{account.FrontendOrigin}, Followup: &api.FollowupOptions{Repository: db.NewFollowupStore(f.pool, f.accounts, f.store)}}))
	t.Cleanup(server.Close)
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
			t.Fatalf("%s %s: status%d want%d: %s", method, path, response.StatusCode, want, data)
		}
		if strings.HasPrefix(path, "/v1/staff/") && response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("staff response cacheable")
		}
		return data
	}
	flags := productData[map[string]bool](t, request("", "GET", "/v1/capabilities", "", nil, 200))
	if !flags["followup"] || flags["live_classes"] || flags["checkout"] {
		t.Fatal("followup metadata coupled to provider effects", flags)
	}
	const base = "/v1/staff/followup"
	request("", "GET", base+"/scopes", "", nil, 401)
	request("learner", "GET", base+"/scopes", "", nil, 403)
	request("instructor", "GET", base+"/purchases", "", nil, 403)
	request("admin", "GET", base+"/events", "", nil, 403)
	views := productData[followup.Scopes](t, request("admin", "GET", base+"/scopes", "", nil, 200))
	if len(views.Read) != 1 || len(views.Export) != 0 || views.Events || views.ExportCheck != nil {
		t.Fatal("read scope granted export or event authority", views)
	}
	purchases := productData[followup.PurchasePage](t, request("admin", "GET", base+"/purchases", "", nil, 200))
	if len(purchases.Purchases) != 1 || purchases.Purchases[0].ID != order.Order.ID {
		t.Fatal("current purchase projection missing original order", purchases)
	}
	scope := followup.Scope{Kind: "batch", ID: f.request.BatchID}
	checkPath := base + "/scopes?export_scope_kind=batch&export_scope_id=" + scope.ID
	check := func(allowed bool) {
		t.Helper()
		v := productData[followup.Scopes](t, request("admin", "GET", checkPath, "", nil, 200))
		if v.ExportCheck == nil || v.ExportCheck.Scope != scope || v.ExportCheck.Allowed != allowed {
			t.Fatal("exact export scope association lost", v)
		}
	}
	check(false)
	input := followup.ExportRequest{Query: followup.Query{Scope: scope, Limit: 20}}
	key := uuid.NewString()
	request("admin", "POST", base+"/contact-exports", key, input, 403)
	grant := followupGrant(t, f, super, admin, models.Scope{Kind: "batch", ID: scope.ID})
	check(true)
	exported := productData[followup.Export](t, request("admin", "POST", base+"/contact-exports", key, input, 201))
	replayed := productData[followup.Export](t, request("admin", "POST", base+"/contact-exports", key, input, 201))
	if exported.ID != key || exported.Revision != 1 || exported.RowCount != 1 || exported.SHA256 == "" || exported.SHA256 != replayed.SHA256 || replayed.ID != exported.ID {
		t.Fatal("original export result lost", exported, replayed)
	}
	exportPath := base + "/contact-exports/" + exported.ID
	retained := productData[followup.Export](t, request("admin", "GET", exportPath, "", nil, 200))
	if retained.SHA256 != exported.SHA256 {
		t.Fatal("export recovery changed original bytes")
	}
	download := productData[followup.Download](t, request("admin", "GET", exportPath+"/download", "", nil, 200))
	if download.Content == "" || download.Filename != "contacts-"+exported.ID+".csv" {
		t.Fatal("bounded contact export missing", download.Filename)
	}
	request("super", "GET", exportPath+"/download", "", nil, 404)
	request("admin", "GET", checkPath+"&export_scope_id="+scope.ID, "", nil, 422)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	request("admin", "GET", checkPath, "", nil, 503)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	check(false)
	request("admin", "GET", exportPath+"/download", "", nil, 403)
	request("admin", "POST", base+"/contact-exports", key, input, 403)
	payment.SetReady(false)
	if flags := productData[map[string]bool](t, request("", "GET", "/v1/capabilities", "", nil, 200)); flags["followup"] {
		t.Fatal("unready finance advertised followup")
	}
	payment.SetReady(true)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", admin.ID); err != nil {
		t.Fatal(err)
	}
	request("admin", "GET", base+"/purchases", "", nil, 401)
}
